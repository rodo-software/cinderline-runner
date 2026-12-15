package run

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// Decision 2026-12-09-reload-in-place: a reload gives a running loop the
// project's newest version (Renew), which its next poll takes; the runs in
// flight carry on with the version they started with.

// successor is f's project as a reload builds it again: the same project,
// with change applied.
func successor(f *fixture, change func(*Project)) *Project {
	p := f.p
	next := &Project{Config: p.Config, Secrets: p.Secrets, State: p.State, Env: p.Env, Log: p.Log, Clients: p.Clients, Workspace: p.Workspace, Forge: p.Forge, MaxParallelRuns: p.MaxParallelRuns}
	change(next)
	return next
}

// With a run in flight, more slots are offered at the next poll and a job
// starts in one, while the run in flight carries on.
func TestRenewAddsSlots(t *testing.T) {
	f, g := laneFixture(t, 1, "CSR-1", "CSR-3")
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runOn("CSR-1")}, "CSR-3": {runOn("CSR-3")}})}
	var after cinderline.PollRequest
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case phase == 0 && req.Idle:
			phase = 1
			return answer(t, proj, jobsJSON("CSR-1"))
		case phase == 1 && g.isStarted("/runs/CSR-1"):
			if req.Idle || req.MaxParallel != 0 {
				t.Errorf("poll with one slot busy: idle %v, max_parallel %d", req.Idle, req.MaxParallel)
			}
			phase = 2
			f.p.Renew(successor(f, func(p *Project) { p.Config.MaxParallelRuns = 2 }))
		case phase == 2:
			phase, after = 3, req
			return answer(t, proj, jobsJSON("CSR-3"))
		case phase == 3 && g.isStarted("/runs/CSR-3"):
			phase = 4
			close(g.release["/runs/CSR-1"])
			close(g.release["/runs/CSR-3"])
		case phase == 4 && len(req.Running) == 0:
			stop()
		}
		return answer(t, proj, jobsJSON())
	})
	if phase != 4 {
		t.Fatalf("stopped in phase %d", phase)
	}
	if !after.Idle || after.MaxParallel != 2 || !slices.Equal(after.Running, []string{"CSR-1"}) {
		t.Errorf("poll after the reload: idle %v, max_parallel %d, running %v; want idle, 2, CSR-1", after.Idle, after.MaxParallel, after.Running)
	}
	if got := nextRefs(app); !slices.Equal(got, []string{"CSR-1", "CSR-3"}) {
		t.Errorf("runs %v, want CSR-1 and CSR-3", got)
	}
}

// Fewer slots stop no run, and none starts until the runs in flight are
// below the new number.
func TestRenewRemovesSlots(t *testing.T) {
	f, g := laneFixture(t, 2, "CSR-1", "CSR-3")
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runOn("CSR-1")}, "CSR-3": {runOn("CSR-3")}})}
	var oneLeft, none []cinderline.PollRequest
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case phase == 0 && req.Idle:
			phase = 1
			return answer(t, proj, jobsJSON("CSR-1", "CSR-3"))
		case phase == 1 && g.isStarted("/runs/CSR-1") && g.isStarted("/runs/CSR-3"):
			phase = 2
			f.p.Renew(successor(f, func(p *Project) { p.Config.MaxParallelRuns = 1 }))
			close(g.release["/runs/CSR-1"]) // one of the two ends; the other keeps its slot
		case phase == 2 && len(req.Running) == 1:
			if oneLeft = append(oneLeft, req); len(oneLeft) == 2 {
				phase = 3
				close(g.release["/runs/CSR-3"])
			}
			return answer(t, proj, jobsJSON("CSR-5")) // an offer it must not take
		case phase == 3 && len(req.Running) == 0:
			if none = append(none, req); len(none) == 2 {
				stop()
			}
		}
		return answer(t, proj, jobsJSON())
	})
	if phase != 3 || len(none) != 2 {
		t.Fatalf("stopped in phase %d", phase)
	}
	for _, req := range oneLeft {
		if req.Idle || req.MaxParallel != 0 {
			t.Errorf("poll with one run left in one slot: idle %v, max_parallel %d; want neither", req.Idle, req.MaxParallel)
		}
	}
	if !none[1].Idle {
		t.Error("poll with no run in flight is not idle")
	}
	if got := nextRefs(app); !slices.Equal(got, []string{"CSR-1", "CSR-3"}) {
		t.Errorf("runs %v, want CSR-1 and CSR-3 only, both to their end", got)
	}
}

// firstWaits is a client whose first turn waits until release is closed;
// every turn is recorded by its turn's dir.
type firstWaits struct {
	started, release chan struct{}
	once             sync.Once
	mu               sync.Mutex
	dirs             []string
}

func newFirstWaits() *firstWaits {
	return &firstWaits{started: make(chan struct{}), release: make(chan struct{})}
}

func (b *firstWaits) Run(ctx context.Context, t client.Turn) (client.Result, error) {
	b.mu.Lock()
	b.dirs = append(b.dirs, t.Dir)
	b.mu.Unlock()
	first := false
	b.once.Do(func() { first = true })
	if first {
		close(b.started)
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}
	return client.Result{SessionID: "s", Report: "Done."}, nil
}

// hasStarted reports whether the first turn has started.
func (b *firstWaits) hasStarted() bool {
	select {
	case <-b.started:
		return true
	default:
		return false
	}
}

func (b *firstWaits) turns() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.dirs)
}

// A run in flight keeps its clients and environment, which hold its
// endpoints, credential and memory limit, for its later steps; the next
// run takes the new ones.
func TestRunInFlightKeepsItsVersion(t *testing.T) {
	f, _ := laneFixture(t, 2, "CSR-1", "CSR-3")
	old, oldEnv := newFirstWaits(), &environment.Fake{Runs: []environment.RunReply{{}}}
	f.p.Clients, f.p.Env = map[string]client.Client{"claude": old}, oldEnv
	newer, newEnv := newFirstWaits(), &environment.Fake{Runs: []environment.RunReply{{}}}
	close(newer.release)
	check := func(ref string) string { return `{"kind":"check","issue":{"ref":"` + ref + `","title":"Fix it"}}` }
	app := &fakeApp{onNext: perRef(map[string][]string{
		"CSR-1": {runOn("CSR-1"), runOn("CSR-1"), check("CSR-1")},
		"CSR-3": {runOn("CSR-3"), check("CSR-3")},
	})}
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case phase == 0 && req.Idle:
			phase = 1
			return answer(t, proj, jobsJSON("CSR-1"))
		// Not waited for here: the handler holds the app's lock, which the
		// run's first next request needs before its turn can start.
		case phase == 1 && old.hasStarted():
			phase = 2
			f.p.Renew(successor(f, func(p *Project) {
				p.Clients, p.Env = map[string]client.Client{"claude": newer}, newEnv
			}))
		case phase == 2:
			phase = 3
			return answer(t, proj, jobsJSON("CSR-3"))
		case phase == 3 && len(newer.turns()) > 0:
			phase = 4
			close(old.release)
		case phase == 4 && len(req.Running) == 0:
			stop()
		}
		return answer(t, proj, jobsJSON())
	})
	if phase != 4 {
		t.Fatalf("stopped in phase %d", phase)
	}
	if got := old.turns(); !slices.Equal(got, []string{"/runs/CSR-1", "/runs/CSR-1"}) {
		t.Errorf("old client's turns %v, want CSR-1's two", got)
	}
	if got := newer.turns(); !slices.Equal(got, []string{"/runs/CSR-3"}) {
		t.Errorf("new client's turns %v, want CSR-3's", got)
	}
	issues := func(env *environment.Fake) []string {
		var out []string
		for _, c := range env.Calls() {
			if c.Method == "Run" {
				out = append(out, c.Args[0].(environment.Spec).Issue)
			}
		}
		return out
	}
	if got, want := issues(oldEnv), []string{"CSR-1"}; !slices.Equal(got, want) {
		t.Errorf("old environment's checks %v, want %v", got, want)
	}
	if got, want := issues(newEnv), []string{"CSR-3"}; !slices.Equal(got, want) {
		t.Errorf("new environment's checks %v, want %v", got, want)
	}
}
