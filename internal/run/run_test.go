package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

const runNew = `{"kind":"run","issue":{"ref":"CSR-1","title":"Fix it"},"agent":"Coder","session":"new","token":"agent-token-1234567890","prompt":"Do it."}`

func (f *fixture) run(t *testing.T, app *fakeApp) (bool, error) {
	t.Helper()
	return f.p.run(context.Background(), app.client(t), proj, soloJob(), 0)
}

// A solo run: the claim carries the branch and base and that it is not
// prepared (CL-805); the first request after it the claim's state, the
// run's facts and the prepare; each later one the state echoed, a new id
// and the step just done; the run ends with the lead's session kept as the
// done step says.
func TestARunFollowsNextToDone(t *testing.T) {
	f := newFixture(t)
	reply := ok("sess-1", "Done.")
	reply.Result.Tools = map[string]int{"Edit": 1, "Bash": 2}
	f.cl.Runs = []client.RunReply{reply}
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{Number: 4, URL: "https://git.example/o/r/pulls/4"}}}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"publish"}`)}

	if started, err := f.run(t, app); !started || err != nil {
		t.Fatalf("run = %v, %v; want started", started, err)
	}
	reqs := app.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d next requests, want 3", len(reqs))
	}
	if len(app.claims) != 1 {
		t.Fatalf("claims = %+v, want one", app.claims)
	}
	claim := app.claims[0].req
	if claim.State != nil || claim.Last != nil || claim.Sessions == nil || len(claim.Sessions) != 0 || claim.Workspace.Branch != "cinderline/CSR-1" || claim.Workspace.Base != "main" ||
		claim.Workspace.SetupSeconds != nil || claim.ID == "" {
		t.Errorf("claim = %+v", claim)
	}
	first := reqs[0]
	if deref(first.State) != "claimed" || first.Last == nil || first.Last.Step != "prepare" || first.Last.Issue != "CSR-1" || first.Last.Outcome != "prepared" || first.Last.Error != nil ||
		len(first.Sessions) != 0 || first.Workspace.Branch != "cinderline/CSR-1" || first.Workspace.Base != "main" || first.Workspace.SetupSeconds == nil ||
		first.Workspace.Prepared != nil || first.ID == "" || first.ID == claim.ID {
		t.Errorf("first request = %+v", first)
	}
	if reqs[1].ID == first.ID || deref(reqs[1].State) != "s1" || deref(reqs[2].State) != "s2" {
		t.Errorf("ids %q %q, states %v %v", first.ID, reqs[1].ID, reqs[1].State, reqs[2].State)
	}
	run := reqs[1].Last
	if run.Step != "run" || run.Outcome != "finished" || deref(run.Report) != "Done." || run.Usage == nil || run.Usage.InputTokens != 3 || run.Usage.Issue != "CSR-1" {
		t.Errorf("run facts = %+v", run)
	}
	if run.Usage != nil && run.Usage.ServedModel != nil {
		t.Errorf("served model = %q, want none: the turn's output named none", *run.Usage.ServedModel)
	}
	// The turn's tool calls go with its usage, by name (decision 2026-11-24-tool-use-counts).
	if run.Usage != nil && !slices.Equal(run.Usage.Tools, []cinderline.ToolCalls{{Name: "Bash", Calls: 2}, {Name: "Edit", Calls: 1}}) {
		t.Errorf("usage tools = %+v", run.Usage.Tools)
	}
	if s := reqs[2].Sessions; len(s) != 1 || s[0] != (cinderline.Session{Issue: "CSR-1", Agent: "Coder", Origin: "turn"}) {
		t.Errorf("sessions after the turn = %+v", s)
	}
	pub := reqs[2].Last
	if pub.Step != "publish" || pub.Outcome != "published" || deref(pub.PullRequest) != "https://git.example/o/r/pulls/4" || deref(pub.Commit) != "abc123" || pub.Merge != nil {
		t.Errorf("publish facts = %+v", pub)
	}
	turn := turns(f.cl)[0]
	if turn.Token != "agent-token-1234567890" || turn.Prompt != "Do it." || turn.Author != "Dev / Coder" || turn.MaxTurns != 50 || turn.Idle.Minutes() != 20 {
		t.Errorf("turn = %+v", turn)
	}
	n, okNote := f.p.readNote("CSR-1")
	if !okNote || n.Origin != "kept" || n.Session != "sess-1" || n.Dir != "/runs/CSR-1" || n.Client != "claude" {
		t.Errorf("note = %+v, %v; want the kept session", n, okNote)
	}
}

// Each step kind reports its facts.
func TestStepFacts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		step  string
		setup func(*fixture)
		want  cinderline.LastStep
	}{
		{"check passed", `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`,
			func(f *fixture) { f.env.Runs = []environment.RunReply{{Output: "ok"}} },
			cinderline.LastStep{Step: "check", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "passed"}},
		{"check failed", `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`,
			func(f *fixture) { f.env.Runs = []environment.RunReply{{Output: "boom", Err: exitError(1)}} },
			cinderline.LastStep{Step: "check", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "failed", Tail: ptr("boom")}},
		// CLR-217: a check killed at its memory limit, with the limit.
		{"check out of memory", `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`,
			func(f *fixture) {
				f.env.Runs = []environment.RunReply{{Output: "Killed", Err: &environment.OutOfMemoryError{Limit: 2 << 30}}}
			},
			cinderline.LastStep{Step: "check", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "out_of_memory", Tail: ptr("Killed"), MemoryLimit: new(int64(2 << 30))}},
		{"stop", `{"kind":"stop"}`, func(*fixture) {},
			cinderline.LastStep{Step: "stop", Issue: "CSR-1", Outcome: "pushed", Commit: ptr("abc123")}},
		{"stop not pushed", `{"kind":"stop"}`, func(f *fixture) { f.ws.Pushes = []error{errors.New("denied")} },
			cinderline.LastStep{Step: "stop", Issue: "CSR-1", Outcome: "not_pushed", Commit: ptr("abc123"), Error: ptr("denied")}},
		// Decision 2026-11-17-open-questions-answered, point 2: a known secret
		// stops the push, at once and without retries; a shape only warns.
		{"stop secret", `{"kind":"stop"}`, func(f *fixture) {
			f.ws.Pushes = []error{errSecret}
			f.ws.Found = [][]workspace.Secret{{knownSecret, shapeSecret}}
		}, cinderline.LastStep{Step: "stop", Issue: "CSR-1", Outcome: "secret", Commit: ptr("abc123"), Error: ptr(errSecret.Error()), Secrets: stepSecrets([]workspace.Secret{knownSecret, shapeSecret})}},
		{"publish secret", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.ws.Pushes = []error{errSecret}
			f.ws.Found = [][]workspace.Secret{{knownSecret}}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "secret", Commit: ptr("abc123"), Error: ptr(errSecret.Error()), Secrets: stepSecrets([]workspace.Secret{knownSecret})}},
		// App decision 2026-11-29-ci-files-push-guard: CI files no person
		// allowed stop the push, at once and without retries, with the head
		// the guard did not push.
		{"stop ci_files", `{"kind":"stop"}`, func(f *fixture) {
			f.ws.Pushes = []error{errCIFiles}
			f.ws.Found = [][]workspace.Secret{{shapeSecret}}
		}, cinderline.LastStep{Step: "stop", Issue: "CSR-1", Outcome: "ci_files", Commit: ptr("def456"), Error: ptr(errCIFiles.Error()), CIFiles: errCIFiles.Paths, Secrets: stepSecrets([]workspace.Secret{shapeSecret})}},
		{"publish ci_files", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.ws.Pushes = []error{errCIFiles}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "ci_files", Commit: ptr("def456"), Error: ptr(errCIFiles.Error()), CIFiles: errCIFiles.Paths}},
		{"publish warns", `{"kind":"publish"}`, func(f *fixture) {
			f.ws.Found = [][]workspace.Secret{{shapeSecret}}
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Commit: ptr("abc123"), Secrets: stepSecrets([]workspace.Secret{shapeSecret})}},
		{"publish unchanged", `{"kind":"publish"}`, func(f *fixture) {
			f.ws.Trees = []workspace.BoolReply{{Yes: true}}
			f.ws.Resets = []error{nil}
		},
			cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "unchanged", Commit: ptr("abc123")}},
		{"publish merged", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
			f.fg.Merges = []error{nil}
			f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending}, {State: forge.MergeMerged}}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Merge: ptr("merged"), Commit: ptr("abc123")}},
		{"publish merge with conflicts", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Merge: ptr("failed"), Commit: ptr("abc123"), Conflicts: []string{"a.go"},
			Reason: ptr("Merging the base branch main into the branch conflicts in: a.go"), ReasonCode: "base_conflicts", ReasonValues: map[string]any{"base": "main", "files": "a.go"}}},
		// CLR-201: a failure on an earlier push's head does not end the wait;
		// one on the pushed head ends it once no check runs, with every
		// failed check; a log that cannot be read twice is the forge's text
		// and the error (CLR-244).
		{"publish CI failed", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
			f.fg.Merges = []error{nil}
			test, lint := forge.Check{Name: "test", Description: "exit 1", URL: "t"}, forge.Check{Name: "lint"}
			f.fg.MergeStates = []forge.MergeStateReply{
				{State: forge.MergeFailed, Head: "old", Failed: []forge.Check{test}},
				{State: forge.MergeFailed, Head: "abc123", Running: true, Failed: []forge.Check{test}},
				{State: forge.MergeFailed, Head: "abc123", Failed: []forge.Check{test, lint}},
			}
			f.fg.CheckLogs = []forge.CheckLogReply{{Log: "--- FAIL: TestX"}, {Err: errors.New("403")}, {Err: errors.New("403")}}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Merge: ptr("failed"), Commit: ptr("abc123"),
			Checks: []cinderline.FailedCheck{{Name: "test", Description: "exit 1", URL: "t", Log: "--- FAIL: TestX"},
				{Name: "lint", Log: "Reading this check's log failed: 403\n\nThe forge says only that this check failed.",
					LogCode: "log_failed_failed_only", LogValues: map[string]any{"error": "403"}}}}},
		// CLR-201: a merge the forge refused has no checks.
		{"publish merge refused", `{"kind":"publish","merge":true}`, func(f *fixture) {
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
			f.fg.Merges = []error{errors.New("405 not allowed")}
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Merge: ptr("failed"), Commit: ptr("abc123"),
			Error: ptr("asking the forge to merge u failed: 405 not allowed"), ErrorCode: "merge_request_failed", ErrorValues: map[string]any{"error": "405 not allowed"}}},
		{"publish failed", `{"kind":"publish"}`, func(f *fixture) {
			f.ws.Pushes = fill(5, errors.New("denied"))
		}, cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "failed", Error: ptr("denied"), Commit: ptr("abc123")}},
		{"turn failed", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Result: client.Result{Tail: "oops"}, Err: errors.New("exit 1")}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "failed", Error: ptr("exit 1"), Tail: ptr("oops")}},
		{"turn idle", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Err: environment.ErrIdle}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "idle", Error: ptr(environment.ErrIdle.Error())}},
		// CLR-217: a turn killed at its memory limit, with the limit.
		{"turn out of memory", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Result: client.Result{Tail: "Killed"}, Err: &environment.OutOfMemoryError{Limit: 4 << 30}}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "out_of_memory", Error: ptr("killed at the memory limit of 4294967296 bytes"), Tail: ptr("Killed"), MemoryLimit: new(int64(4 << 30))}},
		{"turn limit", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Result: client.Result{HitTurnLimit: true}, Err: errors.New("max turns")}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "turn_limit", Error: ptr("max turns")}},
		// CLR-424 / app decision 2026-12-11-signed-out-outcome: a turn whose
		// sign-in or key was refused is its own outcome, with the client and
		// where its credential came from, and no output tail; the app ends
		// the run without a retry.
		{"turn signed out", runNew, func(f *fixture) {
			f.p.credKinds = map[string]string{"claude": cinderline.CredentialRunnerSignin}
			f.cl.Runs = []client.RunReply{{Result: client.Result{SignedOut: true, Tail: "boom"}, Err: errors.New("exit status 1")}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "signed_out", Error: ptr("exit status 1"), Client: ptr("claude"), Credential: ptr(cinderline.CredentialRunnerSignin)}},
		// A client whose credential the runner never found has no place to
		// name in the outcome, so it stays a failed turn with its tail.
		{"turn signed out without a credential", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Result: client.Result{SignedOut: true, Tail: "boom"}, Err: errors.New("exit status 1")}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "failed", Error: ptr("exit status 1"), Tail: ptr("boom")}},
		// Decision 2026-11-17-local-model-providers: a turn whose provider the
		// project lacks is not started, with the client's reason.
		{"provider missing", runNew, func(f *fixture) {
			f.cl.Runs = []client.RunReply{{Err: fmt.Errorf("%w: model provider \"x\" is not configured", client.ErrNotStarted)}}
		}, cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Coder"), Outcome: "not_started", Error: ptr(`turn not started: model provider "x" is not configured`)}},
		{"agent not on the team", strings.Replace(runNew, `"Coder"`, `"Ghost"`, 1), func(*fixture) {},
			cinderline.LastStep{Step: "run", Issue: "CSR-1", Agent: ptr("Ghost"), Outcome: "not_started", Error: ptr("agent Ghost is not in workflow Dev"),
				ErrorCode: "not_on_team", ErrorValues: map[string]any{"agent": "Ghost", "team": "Dev"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			app := &fakeApp{onNext: stepsOf(tc.step)}
			if _, err := f.run(t, app); err != nil {
				t.Fatal(err)
			}
			lasts := app.lasts()
			if len(lasts) != 1 {
				t.Fatalf("lasts = %+v", lasts)
			}
			got := lasts[0]
			got.Usage, got.Report = nil, nil
			if !sameLast(got, tc.want) {
				t.Errorf("last = %s\nwant   %s", show(got), show(tc.want))
			}
		})
	}
}

var (
	errSecret   = fmt.Errorf("push cinderline/CSR-1: %w: git token in c1 a.go", workspace.ErrSecret)
	knownSecret = workspace.Secret{Kind: "git token", Commit: "c1", Path: "a.go", Known: true}
	shapeSecret = workspace.Secret{Kind: "private key block", Commit: "c1"}
	errCIFiles  = &workspace.CIFilesError{Branch: "cinderline/CSR-1", Commit: "def456", Paths: []string{".github/workflows/ci.yml", ".gitlab-ci.yml"}}
)

type exitError int

func (e exitError) Error() string { return "exit status 1" }
func (e exitError) ExitCode() int { return int(e) }

func sameLast(a, b cinderline.LastStep) bool { return show(a) == show(b) }

func show(l cinderline.LastStep) string {
	s := func(p *string) string { return deref(p) }
	var found []string
	for _, f := range l.Secrets {
		found = append(found, fmt.Sprint(f.Kind, "@", f.Commit, ":", s(f.Path), "/", f.Known))
	}
	limit := ""
	if l.MemoryLimit != nil {
		limit = fmt.Sprint(*l.MemoryLimit)
	}
	return strings.Join([]string{l.Step, l.Issue, s(l.Agent), l.Outcome, s(l.Error), s(l.Tail), s(l.PullRequest), s(l.Merge), s(l.Commit), strings.Join(l.Conflicts, ","), strings.Join(found, ","), fmt.Sprintf("%+v", l.Checks), limit, s(l.Reason), strings.Join(l.CIFiles, ","),
		l.ErrorCode, fmt.Sprint(l.ErrorValues), l.ReasonCode, fmt.Sprint(l.ReasonValues), s(l.Client), s(l.Credential)}, "|")
}

// A step the runner cannot do, and a failure in its own code, end the run
// with an unasked stop whose error names the runner's version; the work is
// pushed first.
func TestAnUnknownOrMalformedStepIsAnUnaskedStop(t *testing.T) {
	for _, step := range []string{
		`{"kind":"dance"}`,
		`{"kind":"done","session":"forever"}`,
		strings.Replace(runNew, `"new"`, `"sideways"`, 1),
		strings.Replace(runNew, `"ref":"CSR-1"`, `"ref":"CSR-10"`, 1),
		`{"kind":"resolve","agent":"Coder","session":"new","prompt":"x"}`,
	} {
		f := newFixture(t)
		// The app answers a stop with stop again while it waits for that report: done again.
		app := &fakeApp{onNext: stepsOf(step, `{"kind":"stop","reason":"x"}`, `{"kind":"done","session":"paused"}`)}
		if started, err := f.run(t, app); !started || err != nil {
			t.Fatalf("%s: run = %v, %v", step, started, err)
		}
		lasts := app.lasts()
		if len(lasts) != 2 || lasts[1].Step != "stop" || lasts[0].Step != "stop" || lasts[0].Outcome != "pushed" || !strings.Contains(deref(lasts[0].Error), "runner 0.0.0-test") {
			t.Errorf("%s: lasts = %+v", step, lasts)
		}
	}
}

// panicky is a client whose turn panics.
type panicky struct{}

func (panicky) Run(context.Context, client.Turn) (client.Result, error) { panic("bad") }

func TestAPanicIsAnUnaskedStop(t *testing.T) {
	f := newFixture(t)
	f.p.Clients["claude"] = panicky{}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"run"}`)} // anything but done ends the run after the stop
	if started, err := f.run(t, app); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	lasts := app.lasts()
	if len(lasts) != 1 || lasts[0].Step != "stop" || !strings.Contains(deref(lasts[0].Error), "panic: bad") {
		t.Errorf("lasts = %+v", lasts)
	}
	if n, _ := f.p.readNote("CSR-1"); n.Origin != "" {
		t.Errorf("note = %+v; want none, as no session was made", n)
	}
}

// When next stays unavailable the work is pushed, the session kept as
// paused and the request queued with its id; a replay delivers it. A 200 with a
// body cut off or a proxy's page is no answer either (CLR-599).
func TestAnUnreachableNextPausesAndQueues(t *testing.T) {
	for name, unanswered := range map[string]reply{
		"503":  {503, `{"message":"deploying"}`},
		"cut":  {200, `{"state":`},
		"html": {200, "<html>Down for maintenance</html>"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
			down := true
			app := &fakeApp{}
			app.onNext = func(n int, ref string, req cinderline.NextRequest) reply {
				if n > 0 && down {
					return unanswered
				}
				return stepsOf(runNew)(n, ref, req)
			}
			c := app.client(t)
			c.Outbox = filepath.Join(t.TempDir(), "outbox.json")
			if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
				t.Fatalf("run = %v, %v", started, err)
			}
			reqs := app.requests()
			if len(reqs) != 4 || reqs[1].ID != reqs[3].ID {
				t.Fatalf("%d requests; want the first and three tries of the second with one id", len(reqs))
			}
			if n, _ := f.p.readNote("CSR-1"); n.Origin != "paused" || n.Session != "sess-1" {
				t.Errorf("note = %+v; want the paused session", n)
			}
			if !slices.Contains(methods(f.ws), "Push") {
				t.Errorf("workspace calls %v; want a push", methods(f.ws))
			}
			if q := c.Queued(); !slices.Equal(q, []string{"CSR-1"}) {
				t.Fatalf("queued = %v", q)
			}
			if _, err := os.Stat(c.Outbox); err != nil {
				t.Errorf("outbox file: %v", err)
			}
			app.mu.Lock()
			down = false
			app.mu.Unlock()
			c.Replay(context.Background())
			if reqs := app.requests(); reqs[len(reqs)-1].ID != reqs[1].ID || len(c.Queued()) != 0 {
				t.Errorf("replay sent %+v, queued %v", reqs[len(reqs)-1], c.Queued())
			}
		})
	}
}

// CLR-603: a run that pauses after its publish reported the merge does not push
// the branch the forge deleted again, whether next stays unavailable or is
// refused. Work committed after the merge, and a merge state that cannot be
// read, are pushed as always.
func TestAPauseAfterTheMergeDoesNotPushTheBranchAgain(t *testing.T) {
	merged := forge.MergeStateReply{State: forge.MergeMerged, Head: "abc123", URL: "u"}
	for name, tc := range map[string]struct {
		status int
		state  forge.MergeStateReply // the pause's own look
		head   string                // the clone's after the pause's commit
		inBase bool
		push   bool
	}{
		"unavailable":          {status: 503, state: merged, head: "abc123", inBase: true},
		"refused":              {status: 422, state: merged, head: "abc123", inBase: true},
		"new work":             {status: 503, state: merged, head: "def456", push: true},
		"new work on its head": {status: 503, state: merged, head: "abc123", push: true},
		"state not read":       {status: 503, state: forge.MergeStateReply{Err: errors.New("forge down")}, head: "abc123", inBase: true, push: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
			f.fg.Merges = []error{nil}
			f.fg.MergeStates = []forge.MergeStateReply{noPull, merged, tc.state}
			var before int // the workspace calls up to the publish's report
			app := &fakeApp{}
			app.onNext = func(n int, ref string, req cinderline.NextRequest) reply {
				if req.Last == nil || req.Last.Step != "publish" {
					return stepsOf(runNew, `{"kind":"publish","merge":true}`)(n, ref, req)
				}
				if before == 0 {
					if deref(req.Last.Merge) != "merged" {
						t.Errorf("last = %s; want the publish merged", show(*req.Last))
					}
					before = len(f.ws.Calls())
					f.ws.Heads = fill(5, workspace.HeadReply{Commit: tc.head})
					f.ws.InBases = []workspace.BoolReply{{Yes: tc.inBase}}
				}
				return reply{tc.status, `{"message":"no"}`}
			}
			if started, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); !started || err != nil {
				t.Fatalf("run = %v, %v", started, err)
			}
			got := methods(f.ws)[before:]
			if before == 0 || len(got) == 0 || got[0] != "Commit" || slices.Contains(got, "Push") != tc.push {
				t.Errorf("workspace calls after the publish %q; want a commit first, and a push: %v", got, tc.push)
			}
			if n, _ := f.p.readNote("CSR-1"); n.Origin != "paused" || n.Session != "sess-1" {
				t.Errorf("note = %+v; want the paused session", n)
			}
		})
	}
}

// CLR-584: a report answered 426, the app asking for a newer runner, is
// queued without a retry, whichever step it reports; the replay after the
// update delivers it unchanged.
func TestAReportRefusedForAnUpgradeIsQueued(t *testing.T) {
	for _, tc := range []struct {
		step, outcome string
		prepareErr    error
	}{
		{step: "publish", outcome: "published"},
		{step: "prepare", outcome: "prepared"},
		{step: "prepare", outcome: "failed", prepareErr: errors.New("disk full")},
	} {
		t.Run(tc.step+" "+tc.outcome, func(t *testing.T) {
			f := newFixture(t)
			f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{Number: 4, URL: "https://git.example/o/r/pulls/4"}}}
			if tc.prepareErr != nil {
				f.ws.Prepares = []workspace.PrepareReply{{Err: tc.prepareErr}}
			}
			old := true // the runner is below the app's minimum version from the case's report on
			app := &fakeApp{}
			app.onNext = func(n int, ref string, req cinderline.NextRequest) reply {
				if old && req.Last != nil && req.Last.Step == tc.step {
					return reply{426, `{"message":"too old","minimum_runner_version":"9.9.9"}`}
				}
				return stepsOf(runNew, `{"kind":"publish"}`)(n, ref, req)
			}
			c := app.client(t)
			if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
				t.Fatalf("run = %v, %v", started, err)
			}
			reqs := app.requests()
			last := reqs[len(reqs)-1]
			if last.Last == nil || last.Last.Step != tc.step || last.Last.Outcome != tc.outcome {
				t.Fatalf("last report = %+v; want %s %s", last.Last, tc.step, tc.outcome)
			}
			if q := c.Queued(); !slices.Equal(q, []string{"CSR-1"}) {
				t.Fatalf("queued = %v; want the report", q)
			}
			app.mu.Lock()
			old = false
			app.mu.Unlock()
			c.Replay(context.Background())
			after := app.requests()
			if len(after) != len(reqs)+1 || !reflect.DeepEqual(after[len(after)-1], last) || len(c.Queued()) != 0 {
				t.Errorf("replay sent %+v, queued %v; want %+v once", after[len(reqs):], c.Queued(), last)
			}
		})
	}
}

// A 409 on the claim drops the job quietly, and so does a 423 (decision
// 2026-12-05-one-active-runner); another refusal is a run that did not
// start. Either way nothing is prepared and a resumed note stays.
func TestAClaimThatIsRefused(t *testing.T) {
	for _, tc := range []struct {
		status  int
		wantErr bool
	}{{409, false}, {423, false}, {422, true}} {
		f := newFixture(t)
		f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s0", Client: "claude", Origin: "paused"})
		app := &fakeApp{onClaim: func(string, cinderline.NextRequest) reply {
			return reply{tc.status, `{"message":"no","status":"done"}`}
		}}
		started, err := f.run(t, app)
		if started || (err != nil) != tc.wantErr {
			t.Errorf("%d: run = %v, %v", tc.status, started, err)
		}
		if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "s0" || n.Origin != "paused" {
			t.Errorf("%d: note = %+v, %v; want it kept", tc.status, n, ok)
		}
		if got := methods(f.ws); !slices.Equal(got, []string(nil)) || len(app.requests()) != 0 {
			t.Errorf("%d: workspace calls %v, %d requests; want nothing after the claim", tc.status, got, len(app.requests()))
		}
	}
}

// The request after the prepare is refused, or the app answers it done:
// no turn ran, so the run ends with the resumed note as it was, nothing
// pushed, and a report the app did not get queued (CL-805).
func TestTheFirstRequestAfterThePrepareEndsTheRun(t *testing.T) {
	for _, tc := range []struct {
		reply  reply
		queued bool
	}{{reply{409, `{"message":"no"}`}, false}, {reply{423, `{"message":"another runner"}`}, true}, {reply{200, `{"state":"s1","step":{"kind":"done","session":"kept","reason":"moved"}}`}, false}} {
		f := newFixture(t)
		f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s0", Client: "claude", Origin: "paused"})
		app := &fakeApp{onNext: func(int, string, cinderline.NextRequest) reply { return tc.reply }}
		c := app.client(t)
		if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
			t.Errorf("%d: run = %v, %v", tc.reply.status, started, err)
		}
		if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "s0" || n.Origin != "paused" {
			t.Errorf("%d: note = %+v, %v; want it as it was", tc.reply.status, n, ok)
		}
		if slices.Contains(methods(f.ws), "Push") {
			t.Errorf("%d: workspace calls %v; want no push", tc.reply.status, methods(f.ws))
		}
		if q := c.Queued(); (len(q) == 1) != tc.queued {
			t.Errorf("%d: queued %v", tc.reply.status, q)
		}
	}
}

// Decision 2026-12-05-one-active-runner: a later next refused with a 423
// ends the run as one the app does not answer: pushed, the session paused
// and the report queued, without the retries.
func TestALaterNextRefusedWithA423Pauses(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
	app := &fakeApp{}
	app.onNext = func(n int, ref string, req cinderline.NextRequest) reply {
		if n > 0 {
			return reply{423, `{"message":"another runner"}`}
		}
		return stepsOf(runNew)(n, ref, req)
	}
	c := app.client(t)
	c.Instance = "instance-1"
	if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if reqs := app.requests(); len(reqs) != 2 {
		t.Errorf("%d requests; want the first and one try of the second", len(reqs))
	}
	if n, _ := f.p.readNote("CSR-1"); n.Origin != "paused" || n.Session != "sess-1" {
		t.Errorf("note = %+v; want the paused session", n)
	}
	if !slices.Contains(methods(f.ws), "Push") {
		t.Errorf("workspace calls %v; want a push", methods(f.ws))
	}
	if q := c.Queued(); !slices.Equal(q, []string{"CSR-1"}) {
		t.Errorf("queued = %v", q)
	}
	if !slices.Equal(app.instances, []string{"instance-1", "instance-1", "instance-1"}) { // the claim too
		t.Errorf("instances %v", app.instances)
	}
}

// blocking is a client whose turn runs until its context ends.
type blocking struct {
	started chan struct{}
}

func (b *blocking) Run(ctx context.Context, _ client.Turn) (client.Result, error) {
	close(b.started)
	<-ctx.Done()
	return client.Result{Report: "half"}, errors.New("killed")
}

// The poll's stop ends the turn in flight; the step reports stopped.
func TestAStopEndsTheTurnAsStopped(t *testing.T) {
	f := newFixture(t)
	b := &blocking{started: make(chan struct{})}
	f.p.Clients["claude"] = b
	app := &fakeApp{onNext: stepsOf(runNew)}
	c := app.client(t)
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = f.p.run(context.Background(), c, proj, soloJob(), 0) })
	<-b.started
	f.p.stopTurn("CSR-2") // another run's: nothing
	f.p.stopTurn("CSR-1")
	wg.Wait()
	if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "stopped" || deref(lasts[0].Report) != "half" {
		t.Errorf("lasts = %+v", lasts)
	}
}

// A sub-issue's work is committed as "<ref>: <title>" and pushed after its turn.
func TestASubIssueTurnIsCommittedAndPushed(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("w1", "Sub done.")}
	app := &fakeApp{onNext: stepsOf(`{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	var commit workspace.Call
	for _, c := range f.ws.Calls() {
		if c.Method == "Commit" {
			commit = c
		}
	}
	if commit.Args[2] != "CSR-1.2: Part" {
		t.Errorf("last commit = %v", commit.Args)
	}
	if got := methods(f.ws); got[len(got)-1] != "Push" {
		t.Errorf("workspace calls %v; want a push last", got)
	}
	if turns(f.cl)[0].Token != "" {
		t.Error("a null token gave the turn one")
	}
}

// A run step's repository_instructions reaches the turn, also without a token;
// left out or false, the turn has none (decision 2026-12-22-bare-entries).
func TestRepositoryInstructionsReachTheTurn(t *testing.T) {
	for field, want := range map[string]bool{"": false, `,"repository_instructions":false`: false, `,"repository_instructions":true`: true} {
		f := newFixture(t)
		f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
		app := &fakeApp{onNext: stepsOf(`{"kind":"run","issue":{"ref":"CSR-1","title":"Bare"},"agent":"Coder","session":"new","token":null,"prompt":"Bare."` + field + `}`)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		if turn := turns(f.cl)[0]; turn.RepositoryInstructions != want || turn.Token != "" || turn.Prompt != "Bare." {
			t.Errorf("step with %q: turn = %+v, want RepositoryInstructions %v, no token and the prompt unchanged", field, turn, want)
		}
	}
}

// A failed commit after a sub-issue's turn only logs: the turn's facts still
// reach the app, and the next step's commit takes the work along (CLR-531).
func TestAFailedSubIssueCommitKeepsTheTurnsFacts(t *testing.T) {
	f := newFixture(t)
	// The prepare's, the sub-issue's, which fails, and the stop's.
	f.ws.Commits = []workspace.CommitReply{{Committed: true}, {Err: errors.New("index.lock exists")}, {Committed: true}}
	f.ws.Changes = []workspace.BoolReply{{Yes: true}}
	f.cl.Runs = []client.RunReply{ok("w1", "Sub done.")}
	app := &fakeApp{onNext: stepsOf(`{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`, `{"kind":"stop"}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[1].Step != "stop" || lasts[1].Outcome != "pushed" {
		t.Fatalf("lasts = %+v; want the turn's, then the app's stop pushed", lasts)
	}
	if l := lasts[0]; l.Step != "run" || l.Issue != "CSR-1.2" || l.Outcome != "finished" || l.Usage == nil || deref(l.Report) != "Sub done." || l.Changed == nil || !*l.Changed {
		t.Errorf("last = %+v; want the finished turn with its usage, report and changed", l)
	}
	if n := len(calls(f.ws, "Push")); n != 1 {
		t.Errorf("%d pushes; want the stop's only", n)
	}
}

// CLR-475: a run step's turn reports changed, from the head before it and
// the clone after it, decided before a sub-issue's commit so that commit
// never counts. A git error leaves it out (the app counts that as changed),
// and a turn that did not start reports nothing.
func TestARunStepReportsWhetherTheTurnChangedTheClone(t *testing.T) {
	for _, tc := range []struct {
		name, issue, agent string
		changes            []workspace.BoolReply // nil: Changed is not scripted, so it errors
		want               *bool
	}{
		{"own issue unchanged", "CSR-1", "Coder", []workspace.BoolReply{{}}, ptr(false)},
		{"own issue changed", "CSR-1", "Coder", []workspace.BoolReply{{Yes: true}}, ptr(true)},
		{"sub-issue unchanged", "CSR-1.2", "Coder", []workspace.BoolReply{{}}, ptr(false)},
		{"sub-issue changed", "CSR-1.2", "Coder", []workspace.BoolReply{{Yes: true}}, ptr(true)},
		{"not known", "CSR-1", "Coder", nil, nil},
		{"not started", "CSR-1", "Nobody", []workspace.BoolReply{{Yes: true}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Heads = append([]workspace.HeadReply{{Commit: "before"}}, f.ws.Heads...)
			f.ws.Changes = tc.changes
			f.cl.Runs = []client.RunReply{ok("w1", "Done.")}
			app := &fakeApp{onNext: stepsOf(`{"kind":"run","issue":{"ref":"` + tc.issue + `","title":"Part"},"agent":"` + tc.agent + `","session":"new","token":null,"prompt":"Do."}`)}
			if _, err := f.run(t, app); err != nil {
				t.Fatal(err)
			}
			lasts := app.lasts()
			if len(lasts) != 1 || (lasts[0].Changed == nil) != (tc.want == nil) || (tc.want != nil && *lasts[0].Changed != *tc.want) {
				t.Fatalf("lasts = %+v; want changed %v", lasts, tc.want)
			}
			ch := calls(f.ws, "Changed")
			if tc.agent == "Nobody" {
				if len(ch) != 0 {
					t.Errorf("Changed calls = %+v on a turn that did not start", ch)
				}
				return
			}
			if len(ch) != 1 || !slices.Equal(ch[0].Args, []any{"/runs/CSR-1", "before"}) {
				t.Errorf("Changed calls = %+v; want one with the head before the turn", ch)
			}
			if tc.issue != "CSR-1" {
				if m := methods(f.ws); !slices.Equal(m[max(len(m)-4, 0):], []string{"Head", "Changed", "Commit", "Push"}) {
					t.Errorf("workspace calls %v; want Changed before the sub-issue's Commit", m)
				}
			}
		})
	}
}

// Every push of a run is guarded against its base with the job's
// ci_files_allowed: after a sub-issue, before a check, at publish and at
// stop (app decision 2026-11-29-ci-files-push-guard). The guard's hit
// after a sub-issue only logs, and the run goes on.
func TestEveryPushOfARunCarriesTheJobsAllowedCommit(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("w1", "Sub done.")}
	f.env.Runs = []environment.RunReply{{Output: "ok"}}
	f.ws.Pushes = append([]error{errCIFiles}, f.ws.Pushes...)
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	app := &fakeApp{onNext: stepsOf(`{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`,
		`{"kind":"check","issue":{"ref":"CSR-1.2","title":"Part"}}`, `{"kind":"publish"}`, `{"kind":"stop"}`)}
	jb := soloJob()
	jb.CIFilesAllowed = "abc1234"
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	var pushes int
	for _, c := range f.ws.Calls() {
		if c.Method == "Push" {
			pushes++
			if !slices.Equal(c.Args, []any{"/runs/CSR-1", "cinderline/CSR-1", "main", "abc1234"}) {
				t.Errorf("push %v; want the job's base and allowed commit", c.Args)
			}
		}
	}
	if lasts := app.lasts(); pushes != 4 || len(lasts) != 4 || lasts[2].Outcome != "published" || lasts[3].Outcome != "pushed" {
		t.Errorf("%d pushes, lasts %+v; want 4, the run going on past the hit", pushes, lasts)
	}
}

// A conflicting base merge at publish goes to next as a merge step; the
// resolve that follows is verified, and undone when it does not hold.
func TestAPublishConflictIsResolvedAndVerified(t *testing.T) {
	for _, verified := range []bool{true, false} {
		f := newFixture(t)
		f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
		f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
		f.ws.Cleans = []workspace.BoolReply{{Yes: verified}}
		f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: true}, {Yes: true}}
		f.ws.Markers = []workspace.BoolReply{{}}
		f.ws.Resets = []error{nil}
		f.cl.Runs = []client.RunReply{ok("r1", "Merged.")}
		f.p.Clients["claude"] = refusingClient{f.cl, func() { f.p.AddRefused("CSR-1", notAllowed("proxy.golang.org:80")) }}
		app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve.","allow_hosts":["pypi.org:443"]}`)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		lasts := app.lasts()
		if len(lasts) != 2 || lasts[0].Step != "merge" || lasts[0].Outcome != "conflict" || !slices.Equal(lasts[0].Conflicts, []string{"a.go"}) || deref(lasts[0].Commits) != "abc fix" || lasts[0].Merged != nil {
			t.Fatalf("lasts = %+v", lasts)
		}
		want := map[bool]string{true: "finished", false: "not_verified"}[verified]
		if lasts[1].Step != "resolve" || lasts[1].Outcome != want {
			t.Errorf("verified %v: resolve = %+v", verified, lasts[1])
		}
		// CLR-193: a resolve step opens its allowed hosts and reports its refused ones.
		if !slices.Equal(hostsOf(lasts[1].Refused), []string{"proxy.golang.org:80"}) || !slices.Equal(turns(f.cl)[0].Allow, []string{"pypi.org:443"}) {
			t.Errorf("resolve refused %q, turn allowed %q", hostsOf(lasts[1].Refused), turns(f.cl)[0].Allow)
		}
		if undone := slices.Contains(methods(f.ws), "Reset"); undone == verified {
			t.Errorf("verified %v: reset %v", verified, undone)
		}
	}
}

// CLR-346: only the runner's own check decides a resolve; the agent's final
// message is never read. An aborted or half-done merge is undone whatever it
// says, and a verified one is kept even under a "Blocked:" line.
func TestAResolveIsJudgedByItsMergeNotItsMessage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		clean     bool
		ancestors []workspace.IsAncestorReply
		markers   []workspace.BoolReply
		want      string
	}{
		{"aborted", true, []workspace.IsAncestorReply{{Yes: false}}, nil, "not_verified"},
		{"half done", false, nil, nil, "not_verified"},
		{"markers", true, []workspace.IsAncestorReply{{Yes: true}, {Yes: true}}, []workspace.BoolReply{{Yes: true}}, "not_verified"},
		{"complete", true, []workspace.IsAncestorReply{{Yes: true}, {Yes: true}}, []workspace.BoolReply{{}}, "finished"},
	} {
		f := newFixture(t)
		f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
		f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
		f.ws.Cleans = []workspace.BoolReply{{Yes: tc.clean}}
		f.ws.Ancestors, f.ws.Markers = tc.ancestors, tc.markers
		f.ws.Resets = []error{nil}
		msg := "Merged both sides."
		if tc.want == "finished" {
			msg = "**Blocked:** I could not resolve parse()."
		}
		f.cl.Runs = []client.RunReply{ok("r1", msg)}
		app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		lasts := app.lasts()
		if len(lasts) != 2 || lasts[1].Step != "resolve" || lasts[1].Outcome != tc.want || deref(lasts[1].Report) != msg {
			t.Errorf("%s: lasts = %+v; want resolve %s with the report", tc.name, lasts, tc.want)
		}
		if undone := slices.Contains(methods(f.ws), "Reset"); undone != (tc.want == "not_verified") {
			t.Errorf("%s: reset %v", tc.name, undone)
		}
	}
}

// CLR-560: after a resolve that failed or did not start, the app sends one
// for the agent's next lineup entry (CL-766): it gets the same conflict, on a
// clone without the first turn's work.
func TestAResolveAfterAFailedOneGetsTheSameConflict(t *testing.T) {
	const resolve = `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`
	for _, tc := range []struct {
		first, step string
		runs        []client.RunReply
		resets      []error
	}{
		{"failed", resolve, []client.RunReply{{Err: errors.New("exit status 1")}, ok("r2", "Merged.")}, []error{nil}},
		// No turn ran, so there is nothing to undo.
		{"not_started", strings.Replace(resolve, `"agent":"Coder"`, `"agent":"Coder","client":"gemini","model":"g-1","effort":null`, 1), []client.RunReply{ok("r2", "Merged.")}, nil},
	} {
		t.Run(tc.first, func(t *testing.T) {
			f := newFixture(t)
			f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
			f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
			f.ws.Cleans = []workspace.BoolReply{{Yes: true}}
			f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: true}, {Yes: true}}
			f.ws.Markers = []workspace.BoolReply{{}}
			f.ws.Resets = tc.resets
			f.cl.Runs = tc.runs
			app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, tc.step, resolve)}
			if _, err := f.run(t, app); err != nil {
				t.Fatal(err)
			}
			lasts := app.lasts()
			if len(lasts) != 3 || lasts[1].Step != "resolve" || lasts[1].Outcome != tc.first || lasts[2].Step != "resolve" || lasts[2].Outcome != "finished" {
				t.Fatalf("lasts = %+v; want a resolve %s, then one finished", lasts, tc.first)
			}
			var resets int
			for _, c := range f.ws.Calls() {
				if c.Method == "Reset" {
					resets++
				}
				if c.Method == "ConflictMarkers" && !slices.Equal(c.Args[1].([]string), []string{"a.go"}) {
					t.Errorf("verified %v, want the reported conflict's files", c.Args)
				}
			}
			if resets != len(tc.resets) {
				t.Errorf("%d resets, want %d", resets, len(tc.resets))
			}
		})
	}
}

// A resolve does not take out_of_memory (app decision
// 2026-11-24-out-of-memory-outcome): a resolve killed at the limit failed,
// and its merge is undone.
func TestAResolveOutOfMemoryFailed(t *testing.T) {
	f := newFixture(t)
	f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
	f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
	f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: true}}
	f.ws.Resets = []error{nil}
	f.cl.Runs = []client.RunReply{{Err: &environment.OutOfMemoryError{Limit: 4 << 30}}}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[1].Step != "resolve" || lasts[1].Outcome != "failed" || lasts[1].MemoryLimit != nil {
		t.Fatalf("lasts = %+v", lasts)
	}
	if !slices.Contains(methods(f.ws), "Reset") {
		t.Error("the failed resolve's merge was not undone")
	}
}

// A resolve does not take signed_out (app decision
// 2026-12-11-signed-out-outcome): a resolve turn whose sign-in was refused
// failed like any other turn, and its merge is undone.
func TestAResolveSignedOutFailed(t *testing.T) {
	f := newFixture(t)
	f.p.credKinds = map[string]string{"claude": cinderline.CredentialRunnerSignin}
	f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
	f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
	f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: true}}
	f.ws.Resets = []error{nil}
	f.cl.Runs = []client.RunReply{{Result: client.Result{SignedOut: true, Tail: "boom"}, Err: errors.New("exit status 1")}}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[1].Step != "resolve" || lasts[1].Outcome != "failed" || lasts[1].Client != nil || lasts[1].Credential != nil {
		t.Fatalf("lasts = %+v", lasts)
	}
	if !slices.Contains(methods(f.ws), "Reset") {
		t.Error("the failed resolve's merge was not undone")
	}
}

// A kept session is fast-forwarded and resumed; the first request names it.
func TestAKeptSessionIsResumed(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	f.p.saveNote("CSR-1", Note{Dir: dir, Session: "old", Client: "claude", Origin: "kept"})
	f.ws.FastForwards = []error{nil}
	f.cl.Runs = []client.RunReply{ok("old", "Again.")}
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"new"`, `"resume"`, 1))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Sessions; len(s) != 1 || s[0].Origin != "kept" {
		t.Errorf("sessions = %+v", s)
	}
	if turn := turns(f.cl)[0]; turn.SessionID != "old" || turn.Dir != dir {
		t.Errorf("turn = %+v", turn)
	}
	if slices.Contains(methods(f.ws), "Prepare") {
		t.Error("a resumed run made a fresh clone")
	}
}

// A clone that could not be checked is not a clone that is gone: the prepare
// fails with the error and keeps the note, so the next run resumes the
// session (CLR-607).
func TestAnUncheckedCloneKeepsItsSession(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	f.p.saveNote("CSR-1", Note{Dir: dir, Session: "old", Client: "claude", Origin: "paused"})
	f.ws.ExistsErrs = []error{errors.New("docker is away")}
	app := &fakeApp{onNext: stepsOf()}
	if started, err := f.run(t, app); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if l := app.lasts(); len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != "failed" || !strings.Contains(deref(l[0].Error), "docker is away") {
		t.Errorf("lasts = %+v, want the prepare failed with the error", l)
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "old" {
		t.Fatalf("note = %+v, %v; want it kept", n, ok)
	}

	f.cl.Runs = []client.RunReply{ok("old", "Again.")}
	app = &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"new"`, `"resume"`, 1))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if ts := turns(f.cl); len(ts) != 1 || ts[0].SessionID != "old" || ts[0].Dir != dir {
		t.Errorf("turns = %+v, want the session resumed in its clone", ts)
	}
}

// A clone that is gone still drops a solo run's note, and the run starts fresh.
func TestAGoneCloneDropsItsSession(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir() + "/gone", Session: "old", Client: "claude", Origin: "paused"})
	app := &fakeApp{onNext: stepsOf()}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if r := app.requests()[0]; r.Last.Outcome != "prepared" || len(r.Sessions) != 0 {
		t.Errorf("request = %+v, want a fresh run prepared", r)
	}
	if n, ok := f.p.readNote("CSR-1"); ok {
		t.Errorf("note = %+v, want it dropped", n)
	}
}

// A note whose session tidying deleted becomes a workspace note.
func TestAPrunedSessionIsANote(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-1", Note{Pruned: prunedDisk})
	app := &fakeApp{onNext: stepsOf()}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if notes := app.requests()[0].Workspace.Notes; len(notes) != 1 || !strings.Contains(notes[0], prunedDisk) {
		t.Errorf("notes = %q", notes)
	}
}

// What stops preparation fails the claimed run's prepare, with its error
// (CL-805), and no step follows.
func TestARunThatCannotPrepareReportsIt(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Err: errors.New("disk full")}}
	app := &fakeApp{onNext: stepsOf()}
	if started, err := f.run(t, app); !started || err != nil {
		t.Errorf("run = %v, %v", started, err)
	}
	if l := app.lasts(); len(app.requests()) != 1 || len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != "failed" || !strings.Contains(deref(l[0].Error), "disk full") ||
		app.requests()[0].Workspace.Branch != "cinderline/CSR-1" || app.requests()[0].Workspace.SetupSeconds == nil {
		t.Errorf("requests %+v, want the prepare failed with the error", app.requests())
	}
}

// An empty repository gets its base before anything reads it (decision
// 2026-12-07-empty-repository): InitBase is the run's first workspace call,
// and when it fails the prepare fails, with no environment or clone
// prepared. A manager run's order is in manager_test.go.
func TestTheBaseIsInitialisedBeforeTheRunPrepares(t *testing.T) {
	f := newFixture(t)
	if _, err := f.run(t, &fakeApp{onNext: stepsOf()}); err != nil {
		t.Fatal(err)
	}
	if c := f.ws.Calls(); c[0].Method != "InitBase" || c[0].Args[0] != "main" || !slices.Contains(methods(f.ws), "Prepare") {
		t.Errorf("workspace calls %+v; want InitBase of main first, then a clone", c)
	}

	f = newFixture(t)
	f.ws.InitBaseErr = errors.New("protected branch")
	prepared := false
	f.p.prepare = func(context.Context, *environment.Compose, func(string)) (int64, tools.Mount, error) {
		prepared = true
		return 0, tools.Mount{}, nil
	}
	app := &fakeApp{onNext: stepsOf()}
	if started, err := f.run(t, app); !started || err != nil {
		t.Errorf("run = %v, %v", started, err)
	}
	if l := app.lasts(); len(l) != 1 || l[0].Outcome != "failed" || !strings.Contains(deref(l[0].Error), "protected branch") {
		t.Errorf("lasts %+v, want the prepare failed with InitBase's error", l)
	}
	if got := methods(f.ws); prepared || !slices.Equal(got, []string{"InitBase"}) {
		t.Errorf("environment prepared %v, workspace calls %v; want nothing after InitBase", prepared, got)
	}
}

// Attachments land under their safe names; a name or issue the runner does
// not accept means the turn does not start.
func TestStepAttachments(t *testing.T) {
	for _, tc := range []struct {
		files, want string
	}{
		{`[{"issue":"CSR-1.1","id":7,"name":"spec.pdf"}]`, "finished"},
		{`[{"issue":"CSR-1","id":7,"name":"../x"}]`, "not_started"},
		{`[{"issue":"CSR-1","id":7,"name":"a.txt"},{"issue":"CSR-1","id":8,"name":"A.TXT"}]`, "not_started"},
		{`[{"issue":"CSR-2","id":7,"name":"spec.pdf"}]`, "not_started"},
	} {
		f := newFixture(t)
		f.cl.Runs = []client.RunReply{ok("s", "")}
		step := strings.Replace(runNew, `"prompt"`, `"attachments":`+tc.files+`,"prompt"`, 1)
		app := &fakeApp{onNext: stepsOf(step), files: map[string]string{"CSR-1.1/7": "PDF", "CSR-1/7": "x"}}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		if got := app.lasts()[0].Outcome; got != tc.want {
			t.Errorf("%s: outcome %s, want %s", tc.files, got, tc.want)
		}
		if tc.want == "finished" {
			b, err := os.ReadFile(filepath.Join(attachmentsDir(f.p.State, cfg, "CSR-1"), "spec.pdf"))
			if string(b) != "PDF" || err != nil {
				t.Errorf("spec.pdf = %q, %v", b, err)
			}
			// CLR-194: each run has its own folder, bound into its turns only.
			if got := turns(f.cl)[0].Attachments; got != attachmentsDir(f.p.State, cfg, "CSR-1") {
				t.Errorf("turn attachments %q", got)
			}
		}
	}
}

// A file of another issue's tree is refused before any download: without
// that check the empty client panics.
func TestStepAttachmentsOutsideTheTree(t *testing.T) {
	f := newFixture(t)
	err := f.p.stepAttachments(context.Background(), &cinderline.Client{}, "CSR-1", []cinderline.StepAttachment{{ID: 1, Issue: "CSR-2", Name: "a.txt"}})
	if err == nil || !strings.Contains(err.Error(), "outside CSR-1") {
		t.Errorf("err = %v", err)
	}
}

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{"a.pdf": "a.pdf", "../etc": ".._etc", "..": "attachment-3", "a`b": "a_b", " x ": "x"} {
		if got := fileName(3, in); got != want {
			t.Errorf("fileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInTree(t *testing.T) {
	for issue, want := range map[string]bool{"CSR-1": true, "CSR-1.2": true, "CSR-1.2.3": true, "CSR-10": false, "CSR-1.": false, "CSR-1.x": false, "CSR-2": false} {
		if got := inTree("CSR-1", issue); got != want {
			t.Errorf("inTree(CSR-1, %s) = %v", issue, got)
		}
	}
}

// A claim the app does not answer is tried three times and never queued:
// the run did not start, a resumed kept session stays kept, and nothing is
// prepared or pushed.
func TestAClaimTheAppDoesNotAnswerIsNotQueued(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s0", Client: "claude", Origin: "kept"})
	app := &fakeApp{onClaim: func(string, cinderline.NextRequest) reply { return reply{503, `{"message":"deploying"}`} }}
	c := app.client(t)
	c.Outbox = filepath.Join(t.TempDir(), "outbox.json")
	started, err := f.p.run(context.Background(), c, proj, soloJob(), 0)
	if started || err == nil {
		t.Errorf("run = %v, %v; want not started with the error", started, err)
	}
	if n := len(app.claims); n != 3 || len(app.requests()) != 0 {
		t.Errorf("%d claims, %d requests, want 3 tries of the claim", n, len(app.requests()))
	}
	if q := c.Queued(); len(q) != 0 {
		t.Errorf("queued %v", q)
	}
	if slices.Contains(methods(f.ws), "Push") {
		t.Errorf("workspace calls %v; want no push", methods(f.ws))
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "s0" || n.Origin != "kept" {
		t.Errorf("note = %+v, %v; want the kept session back", n, ok)
	}
}

// blockingEnv runs every container until its context ends.
type blockingEnv struct {
	environment.Fake
	started chan struct{}
}

func (b *blockingEnv) Run(ctx context.Context, _ environment.Spec) (string, error) {
	close(b.started)
	<-ctx.Done()
	return "", errors.New("killed")
}

// The poll's stop cancels the check in flight; the step reports stopped.
func TestAStopEndsTheCheckAsStopped(t *testing.T) {
	f := newFixture(t)
	env := &blockingEnv{started: make(chan struct{})}
	f.p.Env = env
	app := &fakeApp{onNext: stepsOf(`{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`)}
	c := app.client(t)
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = f.p.run(context.Background(), c, proj, soloJob(), 0) })
	<-env.started
	f.p.stopTurn("CSR-1")
	wg.Wait()
	if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Step != "check" || lasts[0].Outcome != "stopped" {
		t.Errorf("lasts = %+v", lasts)
	}
}

// stoppingForge stops the run while it opens the pull request.
type stoppingForge struct {
	*forge.Fake
	stop func()
}

func (s stoppingForge) OpenPullRequest(ctx context.Context, in forge.PullRequestInput) (forge.PullRequest, error) {
	s.stop()
	return s.Fake.OpenPullRequest(ctx, in)
}

// A stop during the publish, before the runner asked the forge to merge,
// lets the push and the pull request finish, but the merge is not asked for
// and merge stays null.
func TestAStopDuringThePublishSkipsTheMerge(t *testing.T) {
	f := newFixture(t)
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	f.fg.Merges = []error{nil}
	f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergeMerged}}
	f.p.Forge = func(string) (forge.Forge, error) {
		return stoppingForge{f.fg, func() { f.p.stopTurn("CSR-1") }}, nil
	}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","merge":true}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	want := cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Commit: ptr("abc123")}
	if lasts := app.lasts(); len(lasts) != 1 || !sameLast(lasts[0], want) {
		t.Errorf("lasts = %+v", lasts)
	}
	for _, c := range f.fg.Calls() {
		if c.Method == "RequestMerge" {
			t.Error("the merge was asked for after the stop")
		}
	}
}

// stopWhileWaiting stops the run while it waits for the merge it asked for.
type stopWhileWaiting struct {
	*forge.Fake
	stop func()
}

func (s stopWhileWaiting) MergeState(ctx context.Context, branch, base string, merge bool) (forge.PullState, error) {
	s.stop()
	return s.Fake.MergeState(ctx, branch, base, merge)
}

// Willem's decision of 2026-11-17: a stop while the runner waits for a
// merge it has already asked the forge for reports merge "pending" (asked,
// not seen yet), not null.
func TestAStopWhileWaitingForTheMergeReportsItPending(t *testing.T) {
	f := newFixture(t)
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	f.fg.Merges = []error{nil}
	f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending}}
	f.p.Forge = func(string) (forge.Forge, error) {
		return stopWhileWaiting{f.fg, func() { f.p.stopTurn("CSR-1") }}, nil
	}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","merge":true}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	want := cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Commit: ptr("abc123"), Merge: ptr("pending")}
	if lasts := app.lasts(); len(lasts) != 1 || !sameLast(lasts[0], want) {
		t.Errorf("lasts = %+v", lasts)
	}
}

// CLR-201: at the wait's limit a failure on the pushed head is reported
// with the checks that failed so far, even while another still runs; a
// failure on another head is the pending merge of the pushed one.
func TestTheMergeWaitEndsAtItsLimit(t *testing.T) {
	polls := mergePolls(proj)
	for _, tc := range []struct {
		head, merge string
		checks      []cinderline.FailedCheck
	}{
		{"abc123", "failed", []cinderline.FailedCheck{{Name: "test", Log: "FAIL"}}},
		{"old", "pending", nil},
	} {
		f := newFixture(t)
		f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(polls, forge.MergeStateReply{State: forge.MergeFailed, Head: tc.head, Running: true, Failed: []forge.Check{{Name: "test"}}})...)
		f.fg.CheckLogs = []forge.CheckLogReply{{Log: "FAIL"}}
		app := &fakeApp{onNext: stepsOf(`{"kind":"publish","merge":true}`)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		want := cinderline.LastStep{Step: "publish", Issue: "CSR-1", Outcome: "published", PullRequest: ptr("u"), Commit: ptr("abc123"), Merge: ptr(tc.merge), Checks: tc.checks}
		if lasts := app.lasts(); len(lasts) != 1 || !sameLast(lasts[0], want) {
			t.Errorf("head %s: lasts = %+v", tc.head, lasts)
		}
		if len(f.fg.MergeStates) != 0 {
			t.Errorf("head %s: %d polls left; want the wait to its limit", tc.head, len(f.fg.MergeStates))
		}
	}
}

// CLR-422: the merge wait is the project's merge_wait_minutes; 0, as from
// an app that does not send it, is defaultMergeWait.
func TestTheMergeWaitIsTheProjects(t *testing.T) {
	for _, tc := range []struct {
		minutes int
		want    time.Duration
	}{{2, 2 * time.Minute}, {0, defaultMergeWait}} {
		f := newFixture(t)
		f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
		f.fg.Merges = []error{nil}
		polls := int(tc.want/mergeEvery) + 1
		// One poll more than the wait makes: it must be left over.
		f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(polls+1, forge.MergeStateReply{State: forge.MergePending, Head: "abc123"})...)
		p := proj
		p.MergeWaitMinutes = tc.minutes
		app := &fakeApp{onNext: stepsOf(`{"kind":"publish","merge":true}`)}
		if _, err := f.p.run(context.Background(), app.client(t), p, soloJob(), 0); err != nil {
			t.Fatal(err)
		}
		if lasts := app.lasts(); len(lasts) != 1 || deref(lasts[0].Merge) != "pending" {
			t.Errorf("%d minutes: lasts = %+v; want one publish, merge pending", tc.minutes, lasts)
		}
		if len(f.fg.MergeStates) != 1 {
			t.Errorf("%d minutes: %d polls left; want %d polls, one left", tc.minutes, len(f.fg.MergeStates), polls)
		}
	}
}

// Before a fresh clone replaces the issue's clone, what it holds is
// committed and pushed; when the push fails the clone stays and the prepare
// fails, also when the CI files guard refused it.
func TestAFreshCloneKeepsTheWorkOfTheOldOne(t *testing.T) {
	for _, pushErr := range []error{nil, errors.New("denied"), errCIFiles} {
		f := newFixture(t)
		f.ws.Clones = []string{"/runs/CSR-1"}
		f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-1", Branch: "cinderline/CSR-1"}}}}
		f.ws.Pushes = append([]error{pushErr}, f.ws.Pushes...)
		app := &fakeApp{onNext: stepsOf(`{"kind":"done","session":"paused"}`)}
		started, err := f.run(t, app)
		calls := f.ws.Calls()
		if len(calls) < 6 || calls[2].Method != "Commit" || calls[2].Args[0] != "/runs/CSR-1" || calls[2].Args[2] != "CSR-1: Fix it" || calls[4].Method != "InBase" || calls[5].Method != "Push" {
			t.Fatalf("push error %v: workspace calls %v; want InitBase, Exists, Commit, Stranded, InBase, Push first", pushErr, methods(f.ws))
		}
		prepared := slices.Contains(methods(f.ws), "Prepare")
		if pushErr == nil && (!started || err != nil || !prepared) {
			t.Errorf("run = %v, %v, prepared %v; want a fresh clone after the push", started, err, prepared)
		}
		if l := app.lasts(); pushErr != nil && (!started || err != nil || len(l) != 1 || l[0].Outcome != "failed" || !strings.Contains(deref(l[0].Error), "kept") || prepared) {
			t.Errorf("run = %v, %v, lasts %+v, prepared %v; want the clone kept and the prepare failed", started, err, l, prepared)
		}
	}
}

// CLR-458: a clone whose HEAD is on another branch, or detached, holds work
// the push of the issue's branch never reaches: keepWork keeps the clone and
// the prepare fails, with no push and no fresh clone.
func TestAWorkOnAnotherBranchOrDetachedKeepsTheClone(t *testing.T) {
	for _, tc := range []struct{ branch, want string }{
		{"fix-login", "fix-login"},
		{"", "a detached HEAD"},
	} {
		f := newFixture(t)
		f.ws.Clones = []string{"/runs/CSR-1"}
		f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-1", Branch: tc.branch}}}}
		app := &fakeApp{onNext: stepsOf(`{"kind":"done","session":"paused"}`)}
		started, err := f.run(t, app)
		if !started || err != nil {
			t.Errorf("branch %q: run = %v, %v; want the run started and no run error", tc.branch, started, err)
		}
		if m := methods(f.ws); slices.Contains(m, "Push") || slices.Contains(m, "Prepare") {
			t.Errorf("branch %q: workspace calls %v; want no push and no Prepare", tc.branch, m)
		}
		if l := app.lasts(); len(l) != 1 || l[0].Outcome != "failed" || !strings.Contains(deref(l[0].Error), tc.want) {
			t.Errorf("branch %q: lasts %+v; want one failed report saying %q", tc.branch, l, tc.want)
		}
	}
}

// CLR-502: side branches are saved before a fresh clone replaces the issue's,
// after its own work is pushed, and the log names them; the run goes on. When
// they cannot be saved the clone stays and the prepare fails.
func TestAFreshCloneSavesSideBranches(t *testing.T) {
	own := []workspace.Clone{{Dir: "/runs/CSR-1", Branch: "cinderline/CSR-1"}}
	for _, tc := range []struct {
		name     string
		stranded []workspace.Clone
		err      error
		want     []string
	}{
		{"branch pushed", nil, nil, []string{"SaveBranches", "Prepare"}},
		{"branch not pushed", own, nil, []string{"Push", "SaveBranches", "Prepare"}},
		{"not saved", nil, errors.New("disk full"), []string{"SaveBranches"}},
		{"branch not pushed, not saved", own, errors.New("disk full"), []string{"Push", "SaveBranches"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var logs bytes.Buffer
			f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
			f.ws.Clones = []string{"/runs/CSR-1"}
			f.ws.Strandeds = []workspace.StrandedReply{{Clones: tc.stranded}}
			saved := "refs/kept/CSR-1/exp/abc123"
			f.ws.Saves = []workspace.SaveReply{{Saved: []string{saved}, Err: tc.err}}
			app := &fakeApp{onNext: stepsOf(`{"kind":"done","session":"paused"}`)}
			if started, err := f.run(t, app); !started || err != nil {
				t.Fatalf("run = %v, %v", started, err)
			}
			var got []string
			for _, c := range calls(f.ws, "Push", "SaveBranches", "Prepare") {
				got = append(got, c.Method)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("calls %v, want %v", got, tc.want)
			}
			l := app.lasts()
			failed := len(l) == 1 && l[0].Outcome == "failed" && strings.Contains(deref(l[0].Error), "disk full")
			if failed != (tc.err != nil) {
				t.Errorf("lasts %+v, want the prepare failed: %v", l, tc.err != nil)
			}
			if named := strings.Contains(logs.String(), saved); named != (tc.err == nil) {
				t.Errorf("the log names the branch: %v; log:\n%s", named, logs.String())
			}
		})
	}
}

// A finished turn without usage is logged, as the app then records no cost
// for it (CLR-399); one with usage is not.
func TestAFinishedTurnWithoutUsageIsLogged(t *testing.T) {
	for _, withUsage := range []bool{false, true} {
		f := newFixture(t)
		var logs bytes.Buffer
		f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
		reply := ok("s", "Done.")
		if !withUsage {
			reply.Result.Usage = nil
		}
		f.cl.Runs = []client.RunReply{reply}
		app := &fakeApp{onNext: stepsOf(runNew)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "finished" {
			t.Fatalf("lasts = %+v", lasts)
		}
		if got := strings.Contains(logs.String(), `level=WARN msg="turn finished without usage"`); got == withUsage {
			t.Errorf("usage %v: warned %v; log:\n%s", withUsage, got, logs.String())
		}
	}
}
