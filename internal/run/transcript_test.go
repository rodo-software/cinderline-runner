package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-278: each run leaves one transcript file per step, with its start and
// end lines (decision 2026-11-26-local-web-page, section Transcripts).

// withTranscripts gives f's project a transcript store in a temporary folder.
func withTranscripts(t *testing.T, f *fixture) *transcript.Store {
	s := &transcript.Store{Dir: t.TempDir(), Log: discard()}
	f.p.Transcripts = s
	return s
}

// runInfos returns the runs s keeps, each opened.
func runInfos(s *transcript.Store) []transcript.RunInfo {
	var out []transcript.RunInfo
	for _, r := range s.List() {
		ri, _, _ := s.Info(r.Project, r.Issue, r.Run)
		out = append(out, ri)
	}
	return out
}

// transcriptSteps returns the one run's step file names and, per step, its
// lines without their time, after its prepare (CLR-445), which it checks ended ok.
func transcriptSteps(t *testing.T, s *transcript.Store) ([]string, [][]map[string]any) {
	t.Helper()
	runs := s.List()
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	r := runs[0]
	var names []string
	var lines [][]map[string]any
	for _, st := range s.Steps(r.Project, r.Issue, r.Run) {
		rc, err := s.Open(r.Project, r.Issue, r.Run, st.N)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		var ls []map[string]any
		for l := range strings.Lines(string(b)) {
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("line %q: %v", l, err)
			}
			delete(m, "t")
			delete(m, "time") // an end line's, of the real clock; TestStepsReportTheirTimes has it
			ls = append(ls, m)
		}
		names, lines = append(names, fmt.Sprintf("%02d-%s.ndjson", st.N, st.Kind)), append(lines, ls)
	}
	if len(names) == 0 || names[0] != "01-prepare.ndjson" || lines[0][len(lines[0])-1]["outcome"] != "ok" {
		t.Fatalf("steps %v, first %v; want a prepare that ended ok first", names, lines[:min(len(lines), 1)])
	}
	return names[1:], lines[1:]
}

func jsonOf(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }

func TestARunLeavesOneTranscriptFilePerStep(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.p.Config.LocalID = "acme-CSR" // the folder's name, as two workspaces can have a CSR (CLR-617)
	f.cl.Runs = fill(1, ok("sess-1", "Done."))
	f.env.Runs = []environment.RunReply{{Output: "ok"}}
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, `{"kind":"publish"}`, `{"kind":"stop"}`)}
	jb := soloJob()
	jb.Team.Agents[0].Model = ptr("opus")

	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if r := runInfos(s); r[0].Project != "acme-CSR" || r[0].Issue != "CSR-1" || !r[0].Ended {
		t.Errorf("run = %+v", r)
	}
	names, lines := transcriptSteps(t, s)
	if want := []string{"02-run.ndjson", "03-check.ndjson", "04-publish.ndjson", "05-stop.ndjson"}; strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("files = %v, want %v", names, want)
	}
	starts := []string{
		`{"agent":"Coder","client":"claude","host_policy":"consent (default)","kind":"run","model":"opus","type":"start"}`,
		`{"host_policy":"consent (default)","kind":"check","type":"start"}`,
		`{"kind":"publish","type":"start"}`,
		`{"kind":"stop","type":"start"}`,
	}
	sizes := []int{3, 3, 2, 2} // the run step holds its prompt between them too (CLR-279), the check its output (CLR-281)
	for i, ls := range lines {
		if len(ls) != sizes[i] || jsonOf(ls[0]) != starts[i] || jsonOf(ls[len(ls)-1]) != `{"error":"","outcome":"ok","type":"end"}` {
			t.Errorf("%s = %v", names[i], ls)
		}
	}
}

// The model the turn's output named goes with its usage as served_model,
// beside the model asked for, and on the step's end line (CLR-417, decision
// 2026-12-10-served-model); TestARunFollowsNextToDone and the test above
// have a turn that named none.
func TestTheServedModelGoesWithTheUsageAndTheTranscript(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	reply := ok("sess-1", "Done.")
	reply.Result.ServedModel = "claude-opus-4-5-20251101"
	f.cl.Runs = []client.RunReply{reply}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`)}
	jb := soloJob()
	jb.Team.Agents[0].Model = ptr("opus")

	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	if u := app.requests()[1].Last.Usage; u == nil || deref(u.Model) != "opus" || deref(u.ServedModel) != "claude-opus-4-5-20251101" {
		t.Errorf("usage = %+v, want model opus served by claude-opus-4-5-20251101", u)
	}
	_, lines := transcriptSteps(t, s)
	if end := lines[0][len(lines[0])-1]; end["type"] != "end" || end["served_model"] != "claude-opus-4-5-20251101" {
		t.Errorf("end line = %v", end)
	}
	if st := s.Steps(s.List()[0].Project, s.List()[0].Issue, s.List()[0].Run); st[1].Model != "opus" || st[1].ServedModel != "claude-opus-4-5-20251101" {
		t.Errorf("step = %+v", st[1])
	}
}

func TestAFailingStepEndsAsFailedWithItsError(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	resume := strings.Replace(runNew, `"session":"new"`, `"session":"resume"`, 1)
	app := &fakeApp{onNext: stepsOf(resume)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	end := lines[0][len(lines[0])-1]
	if len(lines) != 1 || end["outcome"] != "failed" || !strings.Contains(end["error"].(string), "resumes a session the runner does not hold") {
		t.Errorf("lines = %v", lines)
	}
}

func TestAPanickingStepEndsAsFailed(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.p.Clients["claude"] = panicky{}
	if _, err := f.run(t, &fakeApp{onNext: stepsOf(runNew)}); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	if end := lines[0][len(lines[0])-1]; end["type"] != "end" || end["outcome"] != "failed" || end["error"] != "panic: bad" {
		t.Errorf("lines = %v", lines)
	}
}

// A turn the poll's stop ended is stopped, though the step has no error.
func TestAStoppedStepEndsAsStopped(t *testing.T) {
	end := func(last *cinderline.LastStep, err error) string {
		o, _ := stepEnd(context.Background(), last, err)
		return o
	}
	if o := end(&cinderline.LastStep{Outcome: "stopped"}, nil); o != "stopped" {
		t.Errorf("stopped turn: %s", o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if o, e := stepEnd(ctx, nil, ctx.Err()); o != "stopped" || e != "" {
		t.Errorf("ended run: %s, %q", o, e)
	}
}

func TestAManagerRunsTranscriptIsMarked(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	f.cl.Runs = fill(1, ok("s-1", "Planned."))
	app := &fakeApp{onNext: stepsOf(managerRun)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, managerJob(), managerSlot); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	if want := `{"agent":"Project Manager","client":"claude","host_policy":"consent (default)","kind":"run","manager":true,"type":"start"}`; jsonOf(lines[0][0]) != want {
		t.Errorf("start = %s, want %s", jsonOf(lines[0][0]), want)
	}
	if r := runInfos(s); !r[0].Manager {
		t.Errorf("run = %+v, want it marked a manager's from its prepare", r[0])
	}
}

func TestWithoutTranscriptsNothingIsWritten(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = fill(1, ok("sess-1", "Done."))
	if started, err := f.run(t, &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`)}); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if _, err := os.Stat(filepath.Join(f.p.State, "transcripts")); !os.IsNotExist(err) {
		t.Errorf("transcripts folder: %v", err)
	}
}

// CLR-279: a turn's step holds the prompt the agent got and each line its
// container printed, in order, between start and end.
func TestATurnsStepHoldsItsPromptAndOutput(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.env.Runs = []environment.RunReply{{Output: "working\ndone"}}
	f.p.Clients["claude"] = &client.CLI{Name: "claude", Project: "CSR", Env: f.env,
		Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	if _, err := f.run(t, &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`)}); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	var got []string
	for _, l := range lines[0][1 : len(lines[0])-1] {
		got = append(got, jsonOf(l))
	}
	want := []string{`{"text":"Do it.","type":"prompt"}`, `{"line":"working","type":"out"}`, `{"line":"done","type":"out"}`}
	if lines[0][0]["type"] != "start" || lines[0][len(lines[0])-1]["type"] != "end" || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines = %v", lines[0])
	}
}

// CLR-281: a check step holds each line its check command printed.
func TestACheckStepHoldsItsOutput(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.env.Runs = []environment.RunReply{{Output: "ok  pkg/a\nFAIL pkg/b", Err: exitError(1)}}
	if _, err := f.run(t, &fakeApp{onNext: stepsOf(checkStep, `{"kind":"stop"}`)}); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	var got []string
	for _, l := range lines[0][1 : len(lines[0])-1] {
		got = append(got, jsonOf(l))
	}
	want := []string{`{"line":"ok  pkg/a","type":"out"}`, `{"line":"FAIL pkg/b","type":"out"}`}
	if lines[0][0]["kind"] != "check" || lines[0][len(lines[0])-1]["type"] != "end" || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines = %v", lines[0])
	}
}

// CLR-281: a step writes each host the proxy refused during it, as it
// reports them to the app, just before its end; a step without any writes
// none. CLR-341: so does each host log mode opened, once, after them.
func TestAStepHoldsItsRefusedHostsBeforeItsEnd(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.cl.Runs = []client.RunReply{ok("s", "Done."), ok("s", "Done.")}
	f.p.AddOpened("CSR-1", "before.example", "443") // not the step's own
	first := true
	f.p.Clients["claude"] = refusingClient{f.cl, func() {
		if first {
			f.p.AddRefused("CSR-1", environment.Refusal{Host: "pypi.org:443", Reason: cinderline.RefusedNotAllowed, Method: "GET", URL: "https://pypi.org/simple/"})
			f.p.AddRefused("CSR-1", environment.Refusal{Host: "localhost:8080", Reason: cinderline.RefusedRunnerMachine})
			for _, hp := range [][2]string{{"Any.Example", "443"}, {"any.example", "443"}, {"garbage", ""}} {
				f.p.AddOpened("CSR-1", hp[0], hp[1])
			}
		}
		first = false
	}}
	resume := strings.Replace(runNew, `"session":"new"`, `"session":"resume"`, 1)
	app := &fakeApp{onNext: stepsOf(runNew, resume)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	_, lines := transcriptSteps(t, s)
	var got []string
	for _, l := range lines[0] {
		if l["type"] != "start" && l["type"] != "prompt" {
			got = append(got, jsonOf(l))
		}
	}
	want := []string{
		`{"host":"pypi.org:443","method":"GET","reason":"not_allowed","type":"refused","url":"https://pypi.org/simple/"}`,
		`{"host":"localhost:8080","method":"","reason":"runner_machine","type":"refused","url":""}`,
		`{"host":"any.example:443","type":"opened"}`,
		`{"error":"","outcome":"ok","type":"end"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("first step = %v, want %v", got, want)
	}
	for _, l := range lines[1] {
		if l["type"] == "refused" || l["type"] == "opened" {
			t.Errorf("second step = %v, want no refused or opened line", lines[1])
		}
	}
}

// CLR-283: a project that keeps transcripts 0 days loses the run's once the
// run ended; it was written while the run ran.
func TestDaysZeroDiscardsTheTranscriptWhenTheRunEnds(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.p.DiscardTranscripts = true
	f.cl.Runs = fill(1, ok("sess-1", "Done."))
	if _, err := f.run(t, &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`)}); err != nil {
		t.Fatal(err)
	}
	if runs := s.List(); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none", runs)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "CSR", "CSR-1")); err != nil {
		t.Errorf("the run's issue folder, which its steps made: %v", err)
	}
}

// prepareStep returns the one run's first step, its kind and lines without
// their time.
func prepareStep(t *testing.T, s *transcript.Store) (kind string, lines []string) {
	t.Helper()
	runs := s.List()
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	r := runs[0]
	st := s.Steps(r.Project, r.Issue, r.Run)
	if len(st) == 0 {
		t.Fatal("no steps")
	}
	rc, err := s.Open(r.Project, r.Issue, r.Run, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	for l := range strings.Lines(string(b)) {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		delete(m, "t")
		lines = append(lines, jsonOf(m))
	}
	return st[0].Kind, lines
}

// CLR-445: the transcript begins when the job is taken, so the run is on the
// Runs page while it prepares, its first step the prepare with a line for
// each thing it does and the environment's own output. The job is claimed
// in Cinderline before it prepares (CL-805).
func TestThePrepareIsTheRunsFirstStep(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.cl.Runs = fill(1, ok("sess-1", "Done."))
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`)}
	f.p.prepare = func(_ context.Context, _ *environment.Compose, onLine func(string)) (int64, tools.Mount, error) {
		if r := runInfos(s); len(r) != 1 || r[0].Ended || r[0].Steps != 1 {
			t.Errorf("runs while preparing = %+v, want one in flight", r)
		}
		app.mu.Lock()
		if len(app.claims) != 1 || len(app.nexts) != 0 {
			t.Errorf("claims %d, requests %d while preparing; want the claim only", len(app.claims), len(app.nexts))
		}
		app.mu.Unlock()
		onLine("#5 [2/4] RUN apt-get install -y git")
		return 0, tools.Mount{}, nil
	}
	if started, err := f.run(t, app); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	kind, lines := prepareStep(t, s)
	want := []string{
		`{"kind":"prepare","type":"start"}`,
		`{"line":"preparing the environment","type":"out"}`,
		`{"line":"#5 [2/4] RUN apt-get install -y git","type":"out"}`,
		`{"line":"preparing the clone of cinderline/CSR-1 from main","type":"out"}`,
		`{"line":"cinderline/CSR-1 continues the forge's branch","type":"out"}`,
		`{"line":"merging main into cinderline/CSR-1","type":"out"}`,
		`{"error":"","outcome":"ok","type":"end"}`,
	}
	if kind != "prepare" || strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("first step %s =\n%s\nwant\n%s", kind, strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// A prepare that gives the job back ends the run as not started with the
// reason and reports it (CL-805); an error ends it as failed; a claim the
// app refuses with a 409 or a 423 is a run that did not start, another
// refusal one that failed, and nothing is prepared.
func TestAPrepareThatDoesNotStartTheRunEndsIt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		set      func(*fixture)
		claim    int    // the claim's status; 0: answered
		reported string // the prepare's outcome reported; "": none
		outcome  string
		errText  string
	}{
		{"not enough memory", func(f *fixture) {
			f.p.Budget = budgetOf(6 << 30)
			if ok, _ := f.p.Budget.reserve(context.Background(), "other", 2<<30); !ok {
				t.Fatal("other not reserved")
			}
			f.p.prepare = func(context.Context, *environment.Compose, func(string)) (int64, tools.Mount, error) {
				return 5 << 30, tools.Mount{}, nil
			}
		}, 0, "no_memory", "not_started", "not enough memory"},
		{"a diverged branch without a choice", func(f *fixture) {
			f.ws.Clones = []string{clone1.Dir}
			f.ws.Strandeds = fill(2, workspace.StrandedReply{Clones: []workspace.Clone{clone1}})
			f.ws.Pushes = []error{divergedAt(forgeHead)}
			f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
		}, 0, "diverged", "not_started", "diverged from the forge's"},
		{"an error", func(f *fixture) {
			f.p.prepare = func(context.Context, *environment.Compose, func(string)) (int64, tools.Mount, error) {
				return 0, tools.Mount{}, errors.New("compose build failed")
			}
		}, 0, "failed", "failed", "could not be prepared: compose build failed"},
		{"taken back", func(*fixture) {}, 409, "", "not_started", "no"},
		{"another instance", func(*fixture) {}, 423, "", "not_started", "no"},
		{"refused", func(*fixture) {}, 422, "", "failed", "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			s := withTranscripts(t, f)
			tc.set(f)
			app := &fakeApp{onNext: stepsOf()}
			if tc.claim != 0 {
				app.onClaim = func(string, cinderline.NextRequest) reply { return reply{tc.claim, `{"message":"no"}`} }
			}
			_, _ = f.run(t, app)
			if l := app.lasts(); tc.reported != "" && (len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != tc.reported) || tc.reported == "" && len(app.requests()) != 0 {
				t.Errorf("lasts %+v, want the prepare %q reported", l, tc.reported)
			}
			r := runInfos(s)
			if len(r) != 1 || !r[0].Ended || r[0].Steps != 1 || r[0].Outcome != tc.outcome {
				t.Fatalf("runs = %+v, want one ended %s after its prepare", r, tc.outcome)
			}
			if st := s.Steps(r[0].Project, r[0].Issue, r[0].Run); st[0].Kind != "prepare" || !strings.Contains(st[0].Error, tc.errText) {
				t.Errorf("step = %+v, want the prepare with %q", st[0], tc.errText)
			}
		})
	}
}

// A project that keeps no transcripts removes one whose prepare failed too.
func TestADroppedRunsTranscriptIsDiscarded(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.p.DiscardTranscripts = true
	f.p.prepare = func(context.Context, *environment.Compose, func(string)) (int64, tools.Mount, error) {
		return 0, tools.Mount{}, errors.New("no")
	}
	if _, err := f.run(t, &fakeApp{onNext: stepsOf()}); err != nil {
		t.Fatal(err)
	}
	if r := s.List(); len(r) != 0 {
		t.Errorf("runs = %+v, want none kept", r)
	}
}
