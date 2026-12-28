package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// answer is a poll answer with the project and extra, a JSON fragment of more fields.
func answer(t *testing.T, project cinderline.Project, extra string) reply {
	t.Helper()
	b, err := json.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	if extra != "" {
		extra = "," + extra
	}
	return reply{200, `{"poll_after":30,"review_after":300,"project":` + string(b) + extra + `}`}
}

const jobJSON = `"job":{"issue":{"ref":"CSR-1","title":"Fix it","body":"Please."},"team":{"name":"Dev","max_minutes":10,"max_turns":50,"agents":[{"name":"Coder","client":"claude"}]}}`

// runLoop runs the project's loop against app, whose polls answerOf
// answers; stop ends the loop. It fails the test when the loop does not
// end within ten seconds.
func runLoop(t *testing.T, f *fixture, app *fakeApp, c *cinderline.Client, drain <-chan struct{}, answerOf func(n int, req cinderline.PollRequest, stop func()) reply) []cinderline.PollRequest {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app.onPoll = func(n int, req cinderline.PollRequest) reply { return answerOf(n, req, cancel) }
	if c == nil {
		c = app.client(t)
	}
	f.p.Loop(ctx, c, drain)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("the loop did not end")
	}
	return app.pollsSoFar()
}

// stopAt ends the loop at the nth poll and answers every poll with r.
func stopAt(n int, r reply) func(int, cinderline.PollRequest, func()) reply {
	return func(i int, _ cinderline.PollRequest, stop func()) reply {
		if i == n {
			stop()
		}
		return r
	}
}

// The poll carries the whole report, what the runner holds and, when due,
// held and review; an empty review the first time. Held issues are tidied.
func TestThePollRequest(t *testing.T) {
	f := newFixture(t)
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready"}}
	f.p.AddRefused("CSR-9", notAllowed("evil.example:443"))
	f.p.HostPolicy = config.HostsStrict
	f.p.saveNote("CSR-9", Note{Dir: "/runs/CSR-9", Session: "s", Client: "claude", Origin: "kept"})
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-8", Branch: "cinderline/CSR-8"}}}}
	f.ws.Clones = []string{"/runs/CSR-8"}
	f.fg.MergeStates = []forge.MergeStateReply{{}} // the stranded clone's branch has no pull request
	skillTidies := 0
	f.p.tidySkills = func(context.Context) { skillTidies++ }
	app := &fakeApp{}
	polls := runLoop(t, f, app, nil, nil, stopAt(2, answer(t, proj, `"held":[{"ref":"CSR-9","session":"keep"},{"ref":"CSR-8","session":"keep"}],"review":[]`)))
	// Skill package volumes are tidied with the rest, once per tidy (CLR-257).
	if skillTidies != 1 {
		t.Errorf("%d skill package tidies, want 1", skillTidies)
	}
	first := polls[0]
	r := first.Report
	if r.RunnerVersion != "0.0.0-test" || len(r.Clients) != 1 || !slices.Equal(r.Environments, Environments) || r.Errors == nil || len(r.Errors) != 0 || r.RefusedConnections != 1 || !r.StrictHosts || r.HostPolicy != config.HostsStrict ||
		r.ModelProviders == nil || len(r.ModelProviders) != 0 {
		t.Errorf("report = %+v", r)
	}
	// Idle while it asks for the review list too: the pass runs next to runs.
	if first.Running == nil || len(first.Running) != 0 || !first.Idle || !polls[1].Idle {
		t.Errorf("running %v, idle %v then %v", first.Running, first.Idle, polls[1].Idle)
	}
	if !slices.Equal(first.Held, []string{"CSR-8", "CSR-9"}) || first.Review == nil || len(first.Review) != 0 {
		t.Errorf("held %v, review %v; want both, review empty", first.Held, first.Review)
	}
	if second := polls[1]; second.Held != nil || second.Review != nil {
		t.Errorf("second poll held %v, review %v; want neither so soon", second.Held, second.Review)
	}
	if !slices.Contains(methods(f.ws), "Push") {
		t.Error("the stranded clone was not pushed")
	}
}

// A job starts a run that is running at once; the poll's stop ends its
// turn as stopped, and the app's steps end the run.
func TestAJobRunsAndAStopEndsItsTurn(t *testing.T) {
	f := newFixture(t)
	f.p.Clients["claude"] = &blocking{started: make(chan struct{})}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`, `{"kind":"done","session":"paused"}`)}
	running, offered := 0, -1
	polls := runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case offered < 0 && req.Idle:
			offered = n
			return answer(t, proj, jobJSON)
		case slices.Contains(req.Running, "CSR-1"):
			running++
			return answer(t, proj, `"stop":["CSR-1"]`)
		case running > 0:
			stop() // the run ended
		}
		return answer(t, proj, "")
	})
	if after := polls[offered+1]; after.Idle || !slices.Equal(after.Running, []string{"CSR-1"}) {
		t.Errorf("poll after the job: running %v, idle %v", after.Running, after.Idle)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[0].Outcome != "stopped" || lasts[1].Step != "stop" {
		t.Errorf("lasts = %+v", lasts)
	}
	if st := f.p.Status(); !st.Connected || len(st.Issues) != 0 || st.LastPoll.IsZero() {
		t.Errorf("status = %+v", st)
	}
}

// Drain takes no new job, lets the run in flight finish, and then the loop ends.
func TestDrainLetsTheRunFinish(t *testing.T) {
	f := newFixture(t)
	f.p.Clients["claude"] = &blocking{started: make(chan struct{})}
	app := &fakeApp{onNext: stepsOf(runNew)}
	drain := make(chan struct{})
	drained := false
	polls := runLoop(t, f, app, nil, drain, func(n int, req cinderline.PollRequest, _ func()) reply {
		if n > 0 && slices.Contains(req.Running, "CSR-1") {
			if !drained {
				close(drain)
				drained = true
			}
			return answer(t, proj, jobJSON+`,"stop":["CSR-1"]`)
		}
		return answer(t, proj, jobJSON) // offered again and again
	})
	app.mu.Lock()
	runs := len(app.claims)
	app.mu.Unlock()
	if runs != 1 {
		t.Errorf("%d runs, want 1", runs)
	}
	if last := polls[len(polls)-1]; last.Idle {
		t.Error("a draining runner said it was idle")
	}
}

// An update's drain keeps an idle loop polling, idle and saying restarting,
// until Restarted is closed, so the app does not show the runner offline
// (CLR-438). A plain drain ends it at once.
func TestUpdateDrainKeepsPollingUntilRestarted(t *testing.T) {
	for _, update := range []bool{false, true} {
		f := newFixture(t)
		f.p.Update = func() cinderline.ReportUpdate { return cinderline.ReportUpdate{Restarting: update} }
		restarted := make(chan struct{})
		f.p.Restarted = restarted
		drain := make(chan struct{})
		close(drain)
		polls := runLoop(t, f, &fakeApp{}, nil, drain, func(n int, req cinderline.PollRequest, _ func()) reply {
			// Poll 0 may go out before the loop takes the drain: both are ready.
			if n > 0 && (req.Idle || req.ManagerIdle || !req.Report.Update.Restarting) {
				t.Errorf("poll %d: idle %v, manager_idle %v, restarting %v", n, req.Idle, req.ManagerIdle, req.Report.Update.Restarting)
			}
			if n == 2 {
				close(restarted)
			}
			return answer(t, proj, "")
		})
		if update && len(polls) != 3 || !update && len(polls) > 1 {
			t.Errorf("update %v: %d polls", update, len(polls))
		}
	}
}

// A drain that comes while a poll is out leaves the job it answers: a job
// is an offer, and a run that starts after a reload must have the new
// config (decision 2026-11-24-rolling-reload).
func TestDrainDuringAPollLeavesItsJob(t *testing.T) {
	f := newFixture(t)
	f.p.Clients["claude"] = &blocking{started: make(chan struct{})}
	app := &fakeApp{onNext: stepsOf(runNew)}
	drain := make(chan struct{})
	runLoop(t, f, app, nil, drain, func(_ int, req cinderline.PollRequest, _ func()) reply {
		if req.Idle {
			close(drain)
		}
		return answer(t, proj, jobJSON)
	})
	if reqs := app.requests(); len(reqs) != 0 {
		t.Errorf("a draining loop started a run: %+v", reqs)
	}
}

// A 426 shows in the status, has the runner check its latest release at
// once and waits an hour.
func TestUpgradeRequired(t *testing.T) {
	f := newFixture(t)
	var told atomic.Int32
	f.p.UpgradeRequired = func() { told.Add(1) }
	app := &fakeApp{}
	var waits []time.Duration
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(d time.Duration) time.Duration { waits = append(waits, d); return time.Millisecond }
	runLoop(t, f, app, nil, nil, stopAt(1, reply{426, `{"message":"too old","minimum_runner_version":"9.9.9"}`}))
	if len(waits) == 0 || waits[0] != upgradeWait {
		t.Errorf("waits = %v, want an hour first", waits)
	}
	if st := f.p.Status(); st.Connected || !strings.Contains(st.LastError, "9.9.9") {
		t.Errorf("status = %+v", st)
	}
	if told.Load() == 0 {
		t.Error("the 426 did not ask for a release check")
	}
}

// A failed poll backs off from a second and shows in the status.
func TestAFailedPollBacksOff(t *testing.T) {
	f := newFixture(t)
	app := &fakeApp{}
	var waits []time.Duration
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(d time.Duration) time.Duration { waits = append(waits, d); return time.Millisecond }
	runLoop(t, f, app, nil, nil, stopAt(3, reply{503, `{"message":"down"}`}))
	if !slices.Equal(waits[:3], []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Errorf("waits = %v, want 1s doubling", waits)
	}
	if st := f.p.Status(); st.Connected || !strings.Contains(st.LastError, "503") {
		t.Errorf("status = %+v", st)
	}
}

// CLR-569: while the app does not answer, the clones are listed for the
// first poll only; tidying goes on at the poll after an answered one.
func TestAFailedPollPutsTidyingOff(t *testing.T) {
	f := newFixture(t)
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(time.Duration) time.Duration { return time.Millisecond }
	var listed []int // by poll
	runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		listed = append(listed, strings.Count(strings.Join(methods(f.ws), " "), "Stranded"))
		if n < 3 {
			return reply{503, `{"message":"down"}`}
		}
		if n == 4 {
			stop()
		}
		return answer(t, proj, "")
	})
	if want := []int{1, 1, 1, 1, 2}; !slices.Equal(listed, want) {
		t.Errorf("clones listed by each poll = %v, want %v", listed, want)
	}
}

// A run that does not start is reported with its issue, and no job is
// taken for a while.
func TestARunThatDoesNotStartIsReported(t *testing.T) {
	f := newFixture(t)
	delete(f.p.Clients, "claude")
	app := &fakeApp{}
	polls := runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		if n >= 2 && len(req.Report.Errors) > 0 { // polls may go out before the run has ended
			stop()
		}
		return answer(t, proj, jobJSON)
	})
	last := polls[len(polls)-1]
	errs := last.Report.Errors
	if len(errs) != 1 || errs[0].Kind != cinderline.KindNotStarted || errs[0].Issue != "CSR-1" || last.Idle {
		t.Errorf("report errors %+v, idle %v", errs, last.Idle)
	}
	if len(app.requests()) != 0 {
		t.Error("a run that did not start called next")
	}
}

// CLR-569: the error of a run that did not start is reported only while it
// holds off the next job: no later run may come to clear it.
func TestANotStartedErrorEndsWithItsWait(t *testing.T) {
	f := newFixture(t)
	l := &loop{p: f.p, c: (&fakeApp{}).client(t)}
	l.ended(ended{ref: "CSR-2", slot: managerSlot, began: time.Now(), err: errors.New("no")})
	if errs := l.report().Errors; len(errs) != 1 || errs[0].Issue != "CSR-2" {
		t.Errorf("errors during the wait = %+v, want CSR-2's", errs)
	}
	l.managerHold.at = time.Now()
	if errs := l.report().Errors; len(errs) != 0 {
		t.Errorf("errors after the wait = %+v, want none", errs)
	}
}

// A run whose environment fails on a git command reports git's own reason,
// not the helper's docker command line (CLR-219), in its failed prepare (CL-805).
func TestANotStartedReportCarriesGitsReason(t *testing.T) {
	f := newFixture(t)
	fatal := "fatal: Authentication failed for 'https://git.example.com/o/r.git/'"
	ws := &workspace.Docker{Project: "CSR", Repository: "https://git.example.com/o/r.git", Token: "t",
		Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			if slices.Contains(argv, "fetch") {
				return "", &workspace.CommandError{Argv: argv, Err: errors.New("exit status 128"), Output: fatal + "\n"}
			}
			return "", nil
		}}
	f.p.prepare = func(ctx context.Context, _ *environment.Compose, _ func(string)) (int64, tools.Mount, error) {
		return 0, tools.Mount{}, ws.Fetch(ctx)
	}
	app := &fakeApp{onNext: stepsOf()}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	// A next request's text has its URLs redacted, as every step's error.
	want := "the run's environment could not be prepared: git fetch: exit status 128\nfatal: Authentication failed for '<URL>'"
	if l := app.lasts(); len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != "failed" || deref(l[0].Error) != want {
		t.Errorf("lasts %+v (error %q), want the prepare failed with %q", l, deref(l[0].Error), want)
	}
}

// A long output is cut in the middle: the first line and the output's last
// line stay, within the contract's limit, and a secret in it is redacted.
func TestNotStartedMessageKeepsTheEnd(t *testing.T) {
	secret := "clr219-secret-value-0123456789"
	redact.Add("test secret", secret)
	out := strings.Repeat("é", 3000) + secret + "\n" + strings.Repeat("x\n", 500) + "fatal: the last line\n"
	err := fmt.Errorf("prepared: %w", &workspace.CommandError{Argv: []string{"docker", "run", "--rm", "img"}, Err: errors.New("exit status 1"), Output: out})
	msg := notStartedMessage(err)
	if n := utf8.RuneCountInString(msg); n != cinderline.MaxErrorMessage {
		t.Errorf("message is %d characters, want %d", n, cinderline.MaxErrorMessage)
	}
	if !strings.HasPrefix(msg, "prepared: docker run: exit status 1\n…") || !strings.HasSuffix(msg, "\nfatal: the last line") {
		t.Errorf("message = %q, want the first line and the last", msg)
	}
	msg = notStartedMessage(errors.New("token " + secret + " refused\n" + secret))
	if strings.Contains(msg, secret) || !strings.Contains(msg, "[redacted test secret]") {
		t.Errorf("message = %q, want the secret redacted", msg)
	}
	if msg := notStartedMessage(errors.New(strings.Repeat("a", 3000))); len(msg) != cinderline.MaxErrorMessage {
		t.Errorf("a one-line message is %d characters, want %d", len(msg), cinderline.MaxErrorMessage)
	}
}

// withRepository is proj's answer with repository_url, which the runner
// never reads, set to url (decision 2026-12-08-runner-owns-repository).
func withRepository(t *testing.T, project cinderline.Project, url, extra string) reply {
	t.Helper()
	r := answer(t, project, extra)
	r.body = strings.Replace(r.body, `"project":{`, `"project":{"repository_url":`+strconv.Quote(url)+`,`, 1)
	return r
}

// runOnce runs the loop with every poll answered by answerOf plus the job,
// until the job's run has asked for its steps and ended; it returns the
// polls and the forge kinds the run asked for.
func runOnce(t *testing.T, f *fixture, answerOf func(n int) reply) ([]cinderline.PollRequest, []string) {
	t.Helper()
	var mu sync.Mutex
	var kinds []string
	f.p.Forge = func(kind string) (forge.Forge, error) {
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, kind)
		return f.fg, nil
	}
	var nexts atomic.Int32 // not app.requests(): onPoll runs under the app's lock
	steps := stepsOf(runNew)
	app := &fakeApp{onNext: func(n int, ref string, req cinderline.NextRequest) reply {
		nexts.Add(1)
		return steps(n, ref, req)
	}}
	polls := runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		if nexts.Load() >= 2 && !slices.Contains(req.Running, "CSR-1") {
			stop()
		}
		return answerOf(n)
	})
	mu.Lock()
	defer mu.Unlock()
	return polls, kinds
}

// CLR-392: the runner no longer compares repositories: a poll that names
// none, or another, runs its job on config.json's repository, and nothing is
// reported for it.
func TestAPollWithoutTheRepositoryRunsTheJob(t *testing.T) {
	for _, url := range []string{"", "https://evil.example/o/r", "http://git.example/o/r"} {
		f := newFixture(t)
		polls, kinds := runOnce(t, f, func(int) reply { return withRepository(t, proj, url, jobJSON) })
		if len(kinds) == 0 {
			t.Errorf("repository_url %q: no run asked for the forge", url)
		}
		for _, p := range polls {
			if len(p.Report.Errors) != 0 {
				t.Errorf("repository_url %q: report errors %+v", url, p.Report.Errors)
			}
		}
	}
	// No repository_url at all, as from an app past CL-637.
	f := newFixture(t)
	if _, kinds := runOnce(t, f, func(int) reply { return answer(t, proj, jobJSON) }); len(kinds) == 0 {
		t.Error("without repository_url: no run")
	}
}

// CLR-392: a project without a forge of its own takes the one the app names
// into config.json once, and keeps working with it when the app stops naming
// it; the report names the forge it works with, told from the host before.
func TestTheForgeIsTakenOverOnce(t *testing.T) {
	f := newFixture(t)
	var taken []string
	f.p.TakeForge = func(kind string) error {
		taken = append(taken, kind)
		return nil
	}
	gitlab, none, github := proj, proj, proj
	gitlab.Forge, none.Forge, github.Forge = "gitlab", "", "github"
	polls, kinds := runOnce(t, f, func(n int) reply {
		switch n {
		case 0:
			return answer(t, gitlab, "")
		case 1:
			return answer(t, github, "") // taken over already: ignored
		}
		return answer(t, none, jobJSON)
	})
	if !slices.Equal(taken, []string{"gitlab"}) {
		t.Errorf("taken over %q, want gitlab once", taken)
	}
	if len(kinds) == 0 || slices.ContainsFunc(kinds, func(k string) bool { return k != "gitlab" }) {
		t.Errorf("the run asked for forges %q, want gitlab", kinds)
	}
	// git.example is a host of its own: forgejo until the takeover.
	if polls[0].Report.Forge != "forgejo" || polls[1].Report.Forge != "gitlab" || polls[len(polls)-1].Report.Forge != "gitlab" {
		t.Errorf("report forges %q, %q, %q; want forgejo, then gitlab", polls[0].Report.Forge, polls[1].Report.Forge, polls[len(polls)-1].Report.Forge)
	}
}

// CLR-392: the project's own forge wins over the app's, which is not taken
// over, and a failed save keeps the taken one for this process.
func TestTheProjectsOwnForgeWins(t *testing.T) {
	f := newFixture(t)
	f.p.Config.Forge = "github"
	f.p.TakeForge = func(kind string) error { t.Errorf("took over %q over the project's own", kind); return nil }
	gitlab := proj
	gitlab.Forge = "gitlab"
	polls, kinds := runOnce(t, f, func(int) reply { return answer(t, gitlab, jobJSON) })
	if len(kinds) == 0 || slices.ContainsFunc(kinds, func(k string) bool { return k != "github" }) || polls[0].Report.Forge != "github" {
		t.Errorf("forges %q, report %q; want github", kinds, polls[0].Report.Forge)
	}

	f = newFixture(t)
	f.p.TakeForge = func(string) error { return errors.New("disk full") }
	_, kinds = runOnce(t, f, func(int) reply { return answer(t, gitlab, jobJSON) })
	if len(kinds) == 0 || slices.ContainsFunc(kinds, func(k string) bool { return k != "gitlab" }) {
		t.Errorf("after a failed save the run asked for %q, want gitlab", kinds)
	}
}

// A queued report is sent before the poll; until it is delivered its run is running.
func TestTheOutboxIsReplayedBeforeEachPoll(t *testing.T) {
	f := newFixture(t)
	down := true
	app := &fakeApp{onNext: func(int, string, cinderline.NextRequest) reply {
		if down {
			return reply{503, ""}
		}
		return reply{200, `{"state":"x","step":{"kind":"done","session":"kept"}}`}
	}}
	c := app.client(t)
	c.Outbox = filepath.Join(t.TempDir(), "outbox.json")
	c.Queue("CSR-5", cinderline.NextRequest{ID: "id-5", Sessions: []cinderline.Session{}})
	polls := runLoop(t, f, app, c, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		if n == 0 {
			down = false
		} else {
			stop()
		}
		return answer(t, proj, "")
	})
	if !slices.Equal(polls[0].Running, []string{"CSR-5"}) || len(polls[1].Running) != 0 {
		t.Errorf("running %v then %v", polls[0].Running, polls[1].Running)
	}
	if reqs := app.requests(); len(reqs) != 2 || reqs[1].ID != "id-5" {
		t.Errorf("next requests %+v", reqs)
	}
}

// Decision 2026-12-05-one-active-runner: a poll refused with a 423 starts
// nothing, shows why and polls again after the last poll_after; the next
// answered poll ends it. Every poll carries the instance id.
func TestAPollRefusedWithA423StandsBy(t *testing.T) {
	f := newFixture(t)
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready"}}
	app := &fakeApp{}
	c := app.client(t)
	c.Instance = "instance-1"
	var waits []time.Duration
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(d time.Duration) time.Duration { waits = append(waits, d); return time.Millisecond }
	refused := reply{423, `{"message":"another runner"}`}
	polls := runLoop(t, f, app, c, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		st := f.p.Status()
		switch n {
		case 0:
			return refused
		case 1:
			if st.Connected || st.LastError != "" || st.StandingBy != standingBy("CSR") || !strings.Contains(st.StandingBy, "key set runner-token --project CSR") {
				t.Errorf("status while standing by = %+v", st)
			}
			if len(f.env.Calls()) != 0 || len(f.cl.Calls()) != 0 {
				t.Errorf("environment calls %v, client calls %v; want nothing started", f.env.Calls(), f.cl.Calls())
			}
			return refused
		case 2:
			// Tidying waits too: the clones were listed for the first poll only.
			if n := strings.Count(strings.Join(methods(f.ws), " "), "Stranded"); n != 1 {
				t.Errorf("clones listed %d times while standing by, want once", n)
			}
			return answer(t, proj, `"poll_after":7`)
		case 3:
			if !st.Connected || st.StandingBy != "" {
				t.Errorf("status once answered = %+v", st)
			}
			return refused
		}
		stop()
		return answer(t, proj, "")
	})
	if want := []time.Duration{defaultPollAfter, defaultPollAfter, 7 * time.Second, 7 * time.Second}; !slices.Equal(waits[:4], want) {
		t.Errorf("waits = %v, want %v: the last poll_after, no back-off", waits, want)
	}
	if errs := polls[2].Report.Errors; len(errs) != 0 {
		t.Errorf("report errors after standing by = %+v; want none", errs)
	}
	if len(app.instances) != len(polls) || slices.ContainsFunc(app.instances, func(id string) bool { return id != "instance-1" }) {
		t.Errorf("instances %v for %d polls", app.instances, len(polls))
	}
}

// The runner is not idle before client detection has a result, so the app
// never judges its clients by an empty report.
func TestNotIdleBeforeDetection(t *testing.T) {
	f := newFixture(t)
	f.p.clients = nil
	f.p.detect = func(context.Context) ([]cinderline.ReportClient, bool, error) {
		return []cinderline.ReportClient{{Name: "claude", State: "ready"}}, false, nil
	}
	polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		switch n {
		case 1:
			f.p.Detect(context.Background())
		case 2:
			stop()
		}
		return answer(t, proj, "")
	})
	if polls[1].Idle || len(polls[1].Report.Clients) != 0 || !polls[2].Idle || len(polls[2].Report.Clients) != 1 {
		t.Errorf("idle %v with %v, then %v with %v", polls[1].Idle, polls[1].Report.Clients, polls[2].Idle, polls[2].Report.Clients)
	}
}

// blockingForge holds the upkeep pass in its first forge call until release.
type blockingForge struct {
	*forge.Fake
	started, release chan struct{}
}

func (b blockingForge) MergeState(ctx context.Context, branch, base string, merge bool) (forge.PullState, error) {
	close(b.started)
	<-b.release
	return forge.PullState{}, nil
}

// Decision 2026-11-24-housekeeping-next-to-runs: while an upkeep pass runs
// a job starts next to it, but not one for an issue of the pass, and no
// tidying or second pass starts.
func TestAnUpkeepPassRunsNextToJobs(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{}}
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	f.p.saveNote("CSR-9", Note{Dir: "/runs/CSR-9", Session: "s", Client: "claude", Origin: "kept"})
	fg := blockingForge{&forge.Fake{}, make(chan struct{}), make(chan struct{})}
	f.p.Forge = func(string) (forge.Forge, error) { return fg, nil }
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew}})}
	var during []cinderline.PollRequest
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case n == 0:
			if f.p.InFlight() {
				t.Error("in flight before anything started")
			}
			return answer(t, proj, `"review":[{"ref":"CSR-7","title":"T","merge":false}]`)
		case phase == 0:
			<-fg.started
			if !f.p.InFlight() { // CLR-371: the automatic update waits for a pass too
				t.Error("not in flight during the upkeep pass")
			}
			phase, during = 1, append(during, req)
			return answer(t, proj, strings.Replace(jobJSON, "CSR-1", "CSR-7", 1)+`,"review":[]`)
		case phase == 1:
			phase, during = 2, append(during, req)
			return answer(t, proj, jobJSON+`,"review":[]`)
		case phase == 2 && len(req.Running) == 0 && len(f.cl.Calls()) > 0:
			// The run ended, which makes tidying due, but the pass still runs.
			phase, during = 3, append(during, req)
			close(fg.release)
			stop()
		}
		return answer(t, proj, "")
	})
	if phase != 3 {
		t.Fatalf("stopped in phase %d", phase)
	}
	for _, p := range during {
		if !p.Idle || p.Held != nil || p.Review != nil {
			t.Errorf("poll during the pass: idle %v, held %v, review %v; want idle, no held or review", p.Idle, p.Held, p.Review)
		}
	}
	if got := nextRefs(app); !slices.Equal(got, []string{"CSR-1"}) {
		t.Errorf("runs during the pass = %v, want CSR-1 only, not the pass's CSR-7", got)
	}
}

// Decision 2026-11-24-housekeeping-next-to-runs: an upkeep pass and
// tidying next to runs leave the issues in flight alone: the pass skips
// their Review items, held leaves them out, and no clone of theirs, by
// folder or by branch, is pushed.
func TestHousekeepingSkipsTheIssuesInFlight(t *testing.T) {
	f := newFixture(t)
	for _, ref := range []string{"CSR-1", "CSR-2", "CSR-9"} {
		f.p.saveNote(ref, Note{Dir: "/runs/" + ref, Session: "s", Client: "claude", Origin: "kept"})
	}
	f.p.MaxParallelRuns = 2 // the loop's two team slots
	clones := []workspace.Clone{{Dir: "/runs/CSR-1", Branch: "cinderline/CSR-1"}, {Dir: "/runs/CSR-5", Branch: "cinderline/CSR-2"}, {Dir: "/runs/CSR-8", Branch: "cinderline/CSR-8"}}
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: clones}, {}}
	f.ws.Behinds = []workspace.BehindReply{{}}
	// The tidying's guard reads CSR-8's pull request, the pass CSR-7's.
	f.fg.MergeStates = fill(2, forge.MergeStateReply{})
	app := &fakeApp{onPoll: func(int, cinderline.PollRequest) reply {
		return answer(t, proj, `"held":[{"ref":"CSR-8","session":"keep"},{"ref":"CSR-9","session":"keep"}],"review":[{"ref":"CSR-1","title":"T","merge":false},{"ref":"CSR-7","title":"T","merge":false}]`)
	}}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), running: []string{"CSR-1", ""}, managers: [maxManagers]string{"CSR-2"}, runDone: make(chan ended, 3), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Minute}
	l.poll()
	refs := l.upkeepRefs
	<-l.upkeepDone
	p := app.pollsSoFar()[0]
	if !p.Idle || p.Review == nil || !slices.Equal(p.Held, []string{"CSR-9"}) {
		t.Errorf("poll next to runs: idle %v, held %v, review %v; want idle, CSR-9 held, review asked", p.Idle, p.Held, p.Review)
	}
	if !slices.Equal(refs, []string{"CSR-7"}) {
		t.Errorf("pass on %v, want CSR-7 only", refs)
	}
	var pushed []string
	for _, c := range f.ws.Calls() {
		if c.Method == "Push" {
			pushed = append(pushed, c.Args[0].(string))
		}
	}
	if !slices.Equal(pushed, []string{"/runs/CSR-8"}) {
		t.Errorf("pushed %v, want only the clone no run holds", pushed)
	}
}

// CLR-595: an empty review list starts no upkeep pass, whose end would poll
// again at once; the list is still asked for again after review_after.
func TestAnEmptyReviewListCausesNoExtraPoll(t *testing.T) {
	const wait = 200 * time.Millisecond
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(time.Duration) time.Duration { return wait }
	r := answer(t, proj, `"review":[]`)
	r.body = strings.Replace(r.body, `"review_after":300`, `"review_after":1`, 1)
	var at, asked []time.Time
	runLoop(t, newFixture(t), &fakeApp{}, nil, nil, func(_ int, req cinderline.PollRequest, stop func()) reply {
		at = append(at, time.Now())
		if req.Review != nil {
			asked = append(asked, time.Now())
		}
		if len(asked) == 2 {
			stop()
		}
		return r
	})
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap < wait {
			t.Errorf("poll %d came %v after the one before, want at least %v", i, gap, wait)
		}
	}
	if gap := asked[1].Sub(asked[0]); gap < time.Second {
		t.Errorf("review sent again after %v, want review_after, 1s", gap)
	}
}

// The end of an upkeep pass with items polls at once: a job the pass held
// back need not wait for poll_after.
func TestAnUpkeepPassWithItemsPollsAtOnce(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{}}
	f.fg.MergeStates = []forge.MergeStateReply{{}}
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(time.Duration) time.Duration { return time.Hour }
	runLoop(t, f, &fakeApp{}, nil, nil, stopAt(1, answer(t, proj, `"review":[{"ref":"CSR-7","title":"T","merge":false}]`)))
}

// The first detection's result brings the next poll forward, so a job need
// not wait a whole interval after a start.
func TestTheFirstDetectionPollsAtOnce(t *testing.T) {
	f := newFixture(t)
	f.p.clients, f.p.detected = nil, make(chan struct{})
	f.p.detect = func(context.Context) ([]cinderline.ReportClient, bool, error) { return nil, false, nil }
	old := waitFor
	t.Cleanup(func() { waitFor = old })
	waitFor = func(time.Duration) time.Duration { return time.Hour }
	polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		if n == 0 {
			go f.p.Detect(context.Background())
		} else {
			stop()
		}
		return answer(t, proj, "")
	})
	if len(polls) != 2 || polls[0].Idle || !polls[1].Idle {
		t.Errorf("%d polls; want a second, idle one at once", len(polls))
	}
}

// Decision 2026-11-17-local-model-providers point 4: the report names the
// providers OpenCode agents can use: openrouter when detection found its key
// usable, then each of the runner's, by name only.
func TestTheReportNamesModelProviders(t *testing.T) {
	f := newFixture(t)
	f.p.Providers = []config.Provider{{Name: "cerebellum", BaseURL: "http://localhost:8080/v1"}, {Name: "lan", BaseURL: "http://provider.example:8080/v1"}}
	f.p.openRouter = true
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	if got := l.report().ModelProviders; !slices.Equal(got, []string{"openrouter", "cerebellum", "lan"}) {
		t.Errorf("model_providers = %q", got)
	}
	f.p.openRouter = false
	if got := l.report().ModelProviders; !slices.Equal(got, []string{"cerebellum", "lan"}) {
		t.Errorf("model_providers = %q", got)
	}
}

func TestPollReportsConfiguredFreeProviders(t *testing.T) {
	f := newFixture(t)
	f.p.Providers = []config.Provider{
		{Name: "local", BaseURL: "http://localhost:8080/v1", Free: true},
		{Name: "paid", BaseURL: "https://provider.example/v1"},
		{Name: "lan", BaseURL: "http://lan.example:8080/v1", Free: true},
	}
	f.p.openRouter = true
	polls := runLoop(t, f, &fakeApp{}, nil, nil, stopAt(0, answer(t, proj, "")))
	got := polls[0].Report
	if !slices.Equal(got.ModelProviders, []string{"openrouter", "local", "paid", "lan"}) ||
		!slices.Equal(got.FreeProviders, []string{"local", "lan"}) {
		t.Errorf("model_providers = %q, free_providers = %q", got.ModelProviders, got.FreeProviders)
	}
}

// Decision 2026-12-04-docker-watched: while Docker is not fine the loop
// polls, offers no slot, does no Docker work (no cleanup, tidy or upkeep)
// and reports one docker error in place of the not_started its runs got;
// the next poll once Docker is fine offers the slots again, without the
// hold of a run that did not start.
func TestDockerDownTakesNoWork(t *testing.T) {
	f := newFixture(t)
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready"}}
	delete(f.p.Clients, "claude") // so the job of the poll it is fine at does not start
	why := text.Wrap(errors.New("Docker Desktop is not running: start it"), "docker_desktop_not_running", nil)
	var fine atomic.Bool
	f.p.Docker = func() (bool, error) {
		if fine.Load() {
			return true, nil
		}
		return false, why
	}
	skillTidies := 0
	f.p.tidySkills = func(context.Context) { skillTidies++ }
	cleaned := func() bool {
		return slices.ContainsFunc(f.env.Calls(), func(c environment.Call) bool { return c.Method == "Cleanup" })
	}
	work := `"held":[],"review":[{"ref":"CSR-7","title":"T","merge":false}],` + jobJSON
	dockerErr := []cinderline.ReportError{{Kind: cinderline.KindDocker, Message: why.Error(), MessageCode: "docker_desktop_not_running"}}
	var polls []cinderline.PollRequest // without those sent before poll 1's run has ended
	runLoop(t, f, &fakeApp{}, nil, nil, func(_ int, req cinderline.PollRequest, stop func()) reply {
		if len(polls) == 2 && len(req.Report.Errors) == 0 {
			return answer(t, proj, "")
		}
		polls = append(polls, req)
		switch len(polls) - 1 {
		case 0: // down
			if cleaned() {
				t.Error("cleaned up while Docker was down")
			}
			fine.Store(true)
			return answer(t, proj, work)
		case 1: // fine: the job does not start
			return answer(t, proj, jobJSON)
		case 2: // its not_started
			// Cleaned at the answer of poll 1, before its job: not before a poll is answered (decision 2026-12-05-one-active-runner).
			if !cleaned() {
				t.Error("not cleaned up once Docker was fine")
			}
			fine.Store(false)
		case 3: // down
			fine.Store(true)
		case 4:
			stop()
		}
		return answer(t, proj, "")
	})
	for _, n := range []int{0, 3} {
		p := polls[n]
		if p.Idle || p.ManagerIdle || p.ProviderPlaces != nil || p.Held != nil || p.Review != nil || !reflect.DeepEqual(p.Report.Errors, dockerErr) {
			t.Errorf("poll %d while down: idle %v, manager %v, places %v, held %v, review %v, errors %+v; want no slot and no tidy or review, the one docker error",
				n, p.Idle, p.ManagerIdle, p.ProviderPlaces, p.Held, p.Review, p.Report.Errors)
		}
	}
	if p := polls[1]; !p.Idle || !p.ManagerIdle || p.Review == nil || len(p.Report.Errors) != 0 {
		t.Errorf("poll 1, fine: idle %v, manager %v, review %v, errors %+v", p.Idle, p.ManagerIdle, p.Review, p.Report.Errors)
	}
	if errs := polls[2].Report.Errors; len(errs) != 1 || errs[0].Kind != cinderline.KindNotStarted {
		t.Errorf("poll 2: errors %+v, want the not_started", errs)
	}
	if p := polls[4]; !p.Idle || !p.ManagerIdle || len(p.Report.Errors) != 0 {
		t.Errorf("poll 4, fine again: idle %v, manager %v, errors %+v; want the slots offered at once", p.Idle, p.ManagerIdle, p.Report.Errors)
	}
	if slices.Contains(methods(f.ws), "Behind") {
		t.Error("an upkeep pass ran on the review list answered while Docker was down")
	}
	if skillTidies != 2 {
		t.Errorf("%d skill tidies, want 2: at poll 1 and, after the run, 2", skillTidies)
	}
}

// While Docker is not fine detection keeps its last result: every client would seem missing.
func TestNoDetectionWhileDockerIsDown(t *testing.T) {
	f := newFixture(t)
	n := 0
	f.p.detect = func(context.Context) ([]cinderline.ReportClient, bool, error) {
		n++
		return []cinderline.ReportClient{{Name: "claude", State: "ready"}}, false, nil
	}
	f.p.listModels = func(context.Context, []string) map[string][]string { n++; return nil }
	f.p.Docker = func() (bool, error) { return false, nil }
	f.p.Detect(t.Context())
	f.p.ListModels(t.Context())
	if n != 0 {
		t.Errorf("%d detections and model lists while Docker was down, want none", n)
	}
}

// An answered poll's locale is in the status, for the page's language
// (decision 2026-12-10-page-language).
func TestThePollsLocaleIsInTheStatus(t *testing.T) {
	f := newFixture(t)
	runLoop(t, f, &fakeApp{}, nil, nil, stopAt(1, answer(t, proj, `"locale":"nl"`)))
	if st := f.p.Status(); st.Locale != "nl" {
		t.Errorf("locale %q, want nl", st.Locale)
	}
}

// Decision 2026-12-22-cli-updates-per-vendor: from the second failed update
// in a row every poll names the CLI once, where it is ready or usage_held,
// with the contract's code and values, until an update works.
func TestFailedCLIUpdatesAreReported(t *testing.T) {
	f := newFixture(t)
	f.p.Failures = &tools.Failures{}
	f.p.clients = []cinderline.ReportClient{{Name: "agy", State: "missing_binary"}, {Name: "claude", State: "usage_held"},
		{Name: "codex", State: "ready"}, {Name: "gemini", State: "invalid_credential"}, {Name: "opencode", State: "ready"}, {Name: "vibe", State: "ready"}}
	live := tools.Versions{Agy: "1.5.26", Claude: "2.1.400", Codex: "0.171.0", Gemini: "0.71.0", OpenCode: "1.19.5"}
	failed := func(port string) map[string]tools.Failure {
		reset := errors.New(`Get "https://api.github.com/x": read tcp 192.168.1.5:` + port + `->140.82.121.6:443: read: connection reset by peer`)
		return map[string]tools.Failure{"agy": {Err: reset}, "claude": {Version: "2.1.410"}, "codex": {Err: reset}, "gemini": {Err: reset},
			"opencode": {Version: "1.19.6", Err: errors.New("no image")}, "vibe": {Version: "3.2.1"}}
	}
	const words = `Get "https://api.github.com/x": read tcp: read: connection reset by peer`
	want := []cinderline.ReportError{
		{Kind: "cli_update", Message: "claude 2.1.410 failed the runner's check, so the runner stays at 2.1.400",
			MessageCode: "cli_release_failed_check", MessageValues: map[string]any{"client": "claude", "version": "2.1.410", "live": "2.1.400"}},
		{Kind: "cli_update", Message: "The runner could not read codex's latest release, so it stays at 0.171.0: " + words,
			MessageCode: "cli_release_unread", MessageValues: map[string]any{"client": "codex", "live": "0.171.0", "error": words}},
		{Kind: "cli_update", Message: "The runner could not check opencode 1.19.6, so it stays at 1.19.5: no image",
			MessageCode: "cli_release_unchecked", MessageValues: map[string]any{"client": "opencode", "version": "1.19.6", "live": "1.19.5", "error": "no image"}},
		{Kind: "cli_update", Message: "vibe 3.2.1 failed the runner's check, so the runner has no version of it yet",
			MessageCode: "cli_release_failed_check", MessageValues: map[string]any{"client": "vibe", "version": "3.2.1"}},
	}
	f.p.Failures.Record(live, failed("50001"))
	polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		switch n {
		case 0, 2: // the second failure, and a third with another local port
			f.p.Failures.Record(live, failed(fmt.Sprint(50002+n)))
		case 3:
			f.p.Failures.Record(live, nil)
		case 4:
			stop()
		}
		return answer(t, proj, "")
	})
	for n, want := range [][]cinderline.ReportError{{}, want, want, want, {}} {
		if got := polls[n].Report.Errors; len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("poll %d: errors %+v, want %+v", n, got, want)
		}
	}
}

// The words of a failed update lose what changes by itself, and leave room
// for the sentence, so the code and values go with a long docker error too.
func TestUpdateErrorWords(t *testing.T) {
	for in, want := range map[string]string{
		"dial tcp 104.16.0.35:443: i/o timeout":                                                 "dial tcp: i/o timeout",
		"dial tcp [2606:4700::6810:23]:443: connect: no route to host":                          "dial tcp: connect: no route to host",
		"lookup pypi.org on 127.0.0.53:53: read udp 127.0.0.1:4321->127.0.0.53:53: i/o timeout": "lookup pypi.org: read udp: i/o timeout",
		"read tcp [fe80::1%en0]:5000->[2606:4700::1]:443: EOF":                                  "read tcp: EOF",
		"https://registry.npmjs.org/opencode-linux-x64/latest: 503 Service Unavailable":         "https://registry.npmjs.org/opencode-linux-x64/latest: 503 Service Unavailable",
		"manifest of linux-x64: unexpected release \"1.6.2\" at 12:34":                          "manifest of linux-x64: unexpected release \"1.6.2\" at 12:34",
	} {
		if got := updateError("codex", tools.Failure{Live: "1.0.0", Err: errors.New(in)}).MessageValues["error"]; got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	long := &workspace.CommandError{Argv: []string{"docker", "run", "--rm", strings.Repeat("a", 3000)}, Err: errors.New("exit status 125"), Output: strings.Repeat("é", 3000) + "\nlast line"}
	app := &fakeApp{}
	f := newFixture(t)
	f.p.Failures = &tools.Failures{}
	f.p.clients = []cinderline.ReportClient{{Name: "codex", State: "ready"}}
	for range 2 {
		f.p.Failures.Record(tools.Versions{Codex: "0.171.0"}, map[string]tools.Failure{"codex": {Version: "0.172.0", Err: long}})
	}
	e := runLoop(t, f, app, nil, nil, stopAt(0, answer(t, proj, "")))[0].Report.Errors
	if len(e) != 1 || e[0].MessageCode != "cli_release_unchecked" || !strings.HasSuffix(e[0].Message, "\nlast line") ||
		!strings.HasPrefix(fmt.Sprint(e[0].MessageValues["error"]), "docker run: exit status 125\n") || utf8.RuneCountInString(e[0].Message) > cinderline.MaxErrorMessage {
		t.Errorf("errors %+v, want the code, docker's first and last line", e)
	}
}
