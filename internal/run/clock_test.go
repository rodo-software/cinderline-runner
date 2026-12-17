package run

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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

// CLR-324, app decision 2026-11-29-time-per-prompt: the runner reports
// the seconds of its own work, on a clock the tests move.

// fakeClock is now for a test: it moves only when the test moves it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// useFakeClock makes now a fakeClock until the test ends, which restores
// the package's default one.
func useFakeClock(t *testing.T) *fakeClock {
	c := &fakeClock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	now = c.now
	t.Cleanup(func() { now = defaultClock.now })
	return c
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// timedClient is a client whose turn takes setup until its container
// starts, then turn.
type timedClient struct {
	clk         *fakeClock
	setup, turn time.Duration
}

func (c timedClient) Run(_ context.Context, t client.Turn) (client.Result, error) {
	c.clk.add(c.setup)
	t.OnStart()
	c.clk.add(c.turn)
	return client.Result{SessionID: "s1", Report: "Done."}, nil
}

// timedEnv is an environment whose check takes setup until its container
// starts, then ran, and passes.
type timedEnv struct {
	environment.Fake
	clk        *fakeClock
	setup, ran time.Duration
}

func (e *timedEnv) Run(_ context.Context, s environment.Spec) (string, error) {
	e.clk.add(e.setup)
	s.OnStart()
	e.clk.add(e.ran)
	return "", nil
}

// Each step reports its whole time and the parts it had, and leaves out
// those it had not; the first request alone has the prepare's time.
func TestStepsReportTheirTimes(t *testing.T) {
	clk := useFakeClock(t)
	f := newFixture(t)
	kept := withTranscripts(t, f)
	f.p.prepare = func(context.Context, cinderline.Project, string, func(string)) (int64, tools.Mount, error) {
		clk.add(40 * time.Second)
		return 0, tools.Mount{}, nil
	}
	f.p.Clients["claude"] = timedClient{clk, 5 * time.Second, 60 * time.Second}
	f.p.Env = &timedEnv{clk: clk, setup: 3 * time.Second, ran: 20 * time.Second}
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{Number: 4, URL: "https://git.example/o/r/pulls/4"}}}
	f.fg.Merges = []error{nil}
	f.fg.MergeStates = []forge.MergeStateReply{noPull, {State: forge.MergePending}, {State: forge.MergePending}, {State: forge.MergeMerged}}
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error { clk.add(d); return ctx.Err() }
	t.Cleanup(func() { sleep = old })

	run := strings.Replace(runNew, `"prompt"`, `"attachments":[{"issue":"CSR-1","id":7,"name":"spec.pdf"}],"prompt"`, 1)
	app := &fakeApp{onNext: stepsOf(run, checkStep, `{"kind":"publish","merge":true}`), files: map[string]string{"CSR-1/7": "PDF"}, onFile: func() { clk.add(2 * time.Second) }}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	reqs := app.requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests, want 4", len(reqs))
	}
	if got := reqs[0].Workspace.SetupSeconds; got == nil || *got != 40 {
		t.Errorf("first request's setup_seconds = %v, want 40", got)
	}
	for _, r := range reqs[1:] {
		if r.Workspace.SetupSeconds != nil {
			t.Errorf("a later request has setup_seconds %d", *r.Workspace.SetupSeconds)
		}
	}
	for i, want := range []cinderline.StepTime{
		{Seconds: 67, SetupSeconds: ptr(7)},      // the attachment, then the container: 2 + 5
		{Seconds: 23, SetupSeconds: ptr(3)},      // the check
		{Seconds: 30, MergeWaitSeconds: ptr(30)}, // two waits of mergeEvery
	} {
		last := reqs[i+1].Last
		if got := last.Time; got == nil || !sameTime(*got, want) {
			t.Errorf("%s time = %s, want %s", last.Step, timeJSON(got), timeJSON(&want))
		}
	}
	// CLR-359: the transcript keeps the run from the job taken, its first
	// step the prepare (CLR-445), and each step with the time it reported,
	// for the debug MCP server.
	runs := kept.List()
	if len(runs) != 1 || runs[0].Run != "20261129T090000Z" {
		t.Fatalf("runs kept = %+v, want one, named by when the job was taken", runs)
	}
	steps := kept.Steps(runs[0].Project, runs[0].Issue, runs[0].Run)
	if len(steps) != 4 || steps[0].Kind != "prepare" || steps[0].Outcome != "ok" {
		t.Fatalf("steps kept = %+v, want the prepare and three", steps)
	}
	for i, st := range steps[1:] {
		if got, want := string(st.Time), timeJSON(reqs[i+1].Last.Time); got != want {
			t.Errorf("%s kept the time %s, want what it reported: %s", st.Kind, got, want)
		}
	}
}

// A turn's wait for a place on its model provider is its wait_seconds.
func TestATurnReportsItsWaitForItsProvider(t *testing.T) {
	clk := useFakeClock(t)
	f, jb := providerFixture(t, "lan/qwen3")
	f.p.Clients["opencode"] = timedClient{clk, time.Second, 10 * time.Second}
	app := &fakeApp{onNext: stepsOf(runNew)}
	c := app.client(t)
	done := make(chan error, 1)
	go func() { _, err := f.p.run(context.Background(), c, proj, jb, 0); done <- err }()
	for waitsFor(f.p, "CSR-1") == "" {
		time.Sleep(time.Millisecond)
	}
	clk.add(90 * time.Second)
	f.p.Turns.done("lan", studio)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := cinderline.StepTime{Seconds: 101, SetupSeconds: ptr(1), WaitSeconds: ptr(90)}
	if got := app.lasts()[0].Time; got == nil || !sameTime(*got, want) {
		t.Errorf("run time = %s, want %s", timeJSON(got), timeJSON(&want))
	}
}

// The runner's own stop reports the whole step the app asked for; a stop
// the app asked for its own time.
func TestAnUnaskedStopReportsTheWholeStep(t *testing.T) {
	clk := useFakeClock(t)
	f := newFixture(t)
	// The prepare's, the publish's, which fails, the runner's stop's and the app's stop's.
	f.ws.Commits = []workspace.CommitReply{{Committed: true}, {Err: errors.New("disk full")}, {Committed: true}, {Committed: true}}
	f.p.Workspace = &slowCommits{Fake: f.ws, clk: clk, each: 4 * time.Second}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish"}`, `{"kind":"stop"}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[0].Step != "stop" || lasts[0].Error == nil {
		t.Fatalf("lasts = %+v; want the runner's stop, then the app's", lasts)
	}
	// The failed commit and the stop's own commit.
	if got := lasts[0].Time; got == nil || !sameTime(*got, cinderline.StepTime{Seconds: 8}) {
		t.Errorf("unasked stop time = %s, want 8 seconds", timeJSON(got))
	}
	if got := lasts[1].Time; got == nil || !sameTime(*got, cinderline.StepTime{Seconds: 4}) {
		t.Errorf("stop time = %s, want 4 seconds", timeJSON(got))
	}
}

// slowCommits is a workspace whose every commit takes each.
type slowCommits struct {
	*workspace.Fake
	clk  *fakeClock
	each time.Duration
}

func (w *slowCommits) Commit(ctx context.Context, dir, author, message string) (bool, error) {
	w.clk.add(w.each)
	return w.Fake.Commit(ctx, dir, author, message)
}

// A report that goes to the outbox keeps the times measured when its step
// ran; its replay, later, sends them as they were.
func TestAQueuedReportKeepsItsTimes(t *testing.T) {
	clk := useFakeClock(t)
	f := newFixture(t)
	f.p.Clients["claude"] = timedClient{clk, 2 * time.Second, 50 * time.Second}
	down := true
	app := &fakeApp{}
	app.onNext = func(n int, ref string, req cinderline.NextRequest) reply {
		if n > 0 && down {
			return reply{503, `{"message":"deploying"}`}
		}
		return stepsOf(runNew)(n, ref, req)
	}
	c := app.client(t)
	c.Outbox = filepath.Join(t.TempDir(), "outbox.json")
	if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	clk.add(3 * time.Hour)
	app.mu.Lock()
	down = false
	app.mu.Unlock()
	c.Replay(context.Background())
	reqs := app.requests()
	want := cinderline.StepTime{Seconds: 52, SetupSeconds: ptr(2)}
	if got := reqs[len(reqs)-1].Last.Time; len(c.Queued()) != 0 || got == nil || !sameTime(*got, want) {
		t.Errorf("replayed time = %s, queued %v; want %s", timeJSON(got), c.Queued(), timeJSON(&want))
	}
}

func sameTime(a, b cinderline.StepTime) bool { return timeJSON(&a) == timeJSON(&b) }

func timeJSON(t *cinderline.StepTime) string {
	b, _ := json.Marshal(t)
	return string(b)
}

// A run step's time has its turn's time inside tool calls and its slowest
// calls, as the client measured them (CLR-325).
func TestARunReportsItsCommandTime(t *testing.T) {
	useFakeClock(t)
	f := newFixture(t)
	f.p.Clients["claude"] = &client.Fake{Runs: []client.RunReply{{Result: client.Result{
		SessionID: "s1", Report: "Done.", CommandSeconds: ptr(45),
		Commands: []client.Command{{Tool: "Bash", Text: "go test ./...", Seconds: 40, Background: true}},
	}}}}
	app := &fakeApp{onNext: stepsOf(runNew)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	want := cinderline.StepTime{Seconds: 0, SetupSeconds: ptr(0), CommandSeconds: ptr(45), Commands: []cinderline.StepCommand{{Tool: "Bash", Text: "go test ./...", Seconds: 40, Background: true}}}
	if got := app.lasts()[0].Time; got == nil || !sameTime(*got, want) {
		t.Errorf("run time = %s, want %s", timeJSON(got), timeJSON(&want))
	}
}
