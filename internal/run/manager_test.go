package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-194: a Project Manager run (decision 2026-11-17-project-manager in
// the app repository) goes in its own slot next to the team's run, reads a
// clone of the base, refreshed in place when it has one (CLR-411), and
// never commits or pushes.

const managerJobJSON = `"manager_job":{"issue":{"ref":"CSR-2","title":"Plan","body":"Plan it."},"team":{"name":"Project Manager","max_minutes":10,"max_turns":50,"agents":[{"name":"Project Manager","client":"claude"}]}}`

const managerRun = `{"kind":"run","issue":{"ref":"CSR-2","title":"Plan"},"agent":"Project Manager","session":"new","token":"manager-token-1234567890","prompt":"Plan it."}`

// managerJob is a Project Manager job: a team of one agent.
func managerJob() cinderline.Job {
	return cinderline.Job{
		Issue: cinderline.JobIssue{Ref: "CSR-2", Title: "Plan", Body: "Plan it."},
		Team:  cinderline.Team{Name: "Project Manager", MaxMinutes: 10, MaxTurns: 50, Agents: []cinderline.TeamAgent{{Name: "Project Manager", Client: "claude"}}},
	}
}

// perRef answers next with each run's own steps in order, then with done kept.
func perRef(steps map[string][]string) func(int, string, cinderline.NextRequest) reply {
	var mu sync.Mutex
	n := map[string]int{}
	return func(_ int, ref string, _ cinderline.NextRequest) reply {
		mu.Lock()
		defer mu.Unlock()
		i := n[ref]
		n[ref]++
		step := `{"kind":"done","session":"kept"}`
		if i < len(steps[ref]) {
			step = steps[ref][i]
		}
		return reply{200, fmt.Sprintf(`{"state":"%s-%d","step":%s}`, ref, i+1, step)}
	}
}

// gate is a client whose turn in each dir waits until it is released or
// stopped; a released turn finishes in session "s-<REF>".
type gate struct {
	linger  time.Duration // how long a stopped turn takes to end
	stopped atomic.Int32  // the stopped turns that ended
	mu      sync.Mutex
	started map[string]chan struct{}
	release map[string]chan struct{}
}

func newGate(dirs ...string) *gate {
	g := &gate{started: map[string]chan struct{}{}, release: map[string]chan struct{}{}}
	for _, d := range dirs {
		g.started[d], g.release[d] = make(chan struct{}), make(chan struct{})
	}
	return g
}

func (g *gate) Run(ctx context.Context, t client.Turn) (client.Result, error) {
	g.mu.Lock()
	started, release := g.started[t.Dir], g.release[t.Dir]
	g.mu.Unlock()
	close(started)
	select {
	case <-release:
		return client.Result{SessionID: "s-" + path.Base(t.Dir), Report: "Done."}, nil
	case <-ctx.Done():
		time.Sleep(g.linger)
		g.stopped.Add(1)
		return client.Result{SessionID: "s-" + path.Base(t.Dir), Report: "half"}, errors.New("killed")
	}
}

func (g *gate) isStarted(dir string) bool {
	select {
	case <-g.started[dir]:
		return true
	default:
		return false
	}
}

// callsOn are the workspace's calls whose first argument is dir, by name.
func callsOn(ws *workspace.Fake, dir string) []string {
	var out []string
	for _, c := range ws.Calls() {
		if len(c.Args) > 0 && c.Args[0] == dir {
			out = append(out, c.Method)
		}
	}
	return out
}

// lastsOf are the last facts of ref's next requests, as fakeApp.lasts.
func lastsOf(app *fakeApp, ref string) []cinderline.LastStep {
	app.mu.Lock()
	defer app.mu.Unlock()
	var out []cinderline.LastStep
	for _, n := range app.nexts {
		if n.ref == ref && n.req.Last != nil && !(n.req.Last.Step == "prepare" && n.req.Last.Outcome == "prepared") {
			out = append(out, *n.req.Last)
		}
	}
	return out
}

// A manager job starts while a team run is going: the poll says the slot
// is free, the manager's ref joins running, the status names both runs,
// and the manager's clone is kept at its end, with its session, without a
// commit or push.
func TestAManagerJobStartsWhileATeamRunIsGoing(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}, {Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	g := newGate("/runs/CSR-1", "/runs/CSR-2")
	f.p.Clients["claude"] = g
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew}, "CSR-2": {managerRun}})}
	var offered, both cinderline.PollRequest
	var during, after localapi.ProjectStatus
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case phase == 0 && req.Idle:
			phase = 1
			return answer(t, proj, jobJSON)
		case phase == 1 && g.isStarted("/runs/CSR-1"):
			phase, offered = 2, req
			return answer(t, proj, managerJobJSON)
		case phase == 2 && g.isStarted("/runs/CSR-2"):
			phase, both, during = 3, req, f.p.Status()
			close(g.release["/runs/CSR-1"])
			close(g.release["/runs/CSR-2"])
		case phase == 3 && len(req.Running) == 0:
			after = f.p.Status()
			stop()
		}
		return answer(t, proj, "")
	})
	if phase != 3 {
		t.Fatalf("stopped in phase %d", phase)
	}
	if !slices.Equal(offered.Running, []string{"CSR-1"}) || offered.Idle || !offered.ManagerIdle {
		t.Errorf("poll that got the manager job: running %v, idle %v, manager_idle %v", offered.Running, offered.Idle, offered.ManagerIdle)
	}
	if !slices.Equal(both.Running, []string{"CSR-1", "CSR-2"}) || both.Idle || !both.ManagerIdle || both.ManagerSlots != 9 {
		t.Errorf("poll during both runs: running %v, idle %v, manager_idle %v, manager_slots %d; want 9 manager slots left", both.Running, both.Idle, both.ManagerIdle, both.ManagerSlots)
	}
	if !slices.Equal(during.Issues, []string{"CSR-1"}) || !slices.Equal(during.Managers, []string{"CSR-2"}) {
		t.Errorf("status during both runs: issues %v, managers %q", during.Issues, during.Managers)
	}
	if len(after.Issues) != 0 || len(after.Managers) != 0 {
		t.Errorf("status after both runs: issues %v, managers %q", after.Issues, after.Managers)
	}
	if l := lastsOf(app, "CSR-2"); len(l) != 1 || l[0].Outcome != "finished" || l[0].Issue != "CSR-2" {
		t.Errorf("manager lasts = %+v", l)
	}
	if got := callsOn(f.ws, "/runs/CSR-2"); !slices.Equal(got, []string{"Head", "Changed"}) {
		t.Errorf("calls on the manager's clone = %v, want only the turn's reads", got)
	}
	if got := drops(f.env); !slices.Equal(got, []string{"CSR-2"}) {
		t.Errorf("compose volumes dropped for %v, want the manager's only", got)
	}
	if n, ok := f.p.readNote("CSR-2"); !ok || !n.Manager || n.Session != "s-CSR-2" || n.Origin != "kept" {
		t.Errorf("manager note = %+v, %v", n, ok)
	}
}

// An app that does not read manager_slots answers with manager_job alone:
// while a manager run goes, no second one starts, though the answer keeps
// offering it; a team job still does, and tidying next to the
// manager's run leaves its clone alone (decision 2026-11-24-housekeeping-next-to-runs).
func TestNoSecondManagerJobWhileOneRuns(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}, {Dir: "/runs/CSR-1"}}
	f.ws.Removes = []error{nil}
	g := newGate("/runs/CSR-1", "/runs/CSR-2")
	f.p.Clients["claude"] = g
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew}, "CSR-2": {managerRun}})}
	second := strings.Replace(managerJobJSON, "CSR-2", "CSR-3", 1)
	var whileManager []cinderline.PollRequest
	var afterTeam *cinderline.PollRequest
	phase := 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		if slices.Contains(req.Running, "CSR-2") {
			whileManager = append(whileManager, req)
		}
		switch {
		case phase == 0 && req.ManagerIdle:
			phase = 1
			return answer(t, proj, managerJobJSON)
		case phase == 1 && g.isStarted("/runs/CSR-2"):
			if g.isStarted("/runs/CSR-1") {
				phase = 2
				close(g.release["/runs/CSR-1"])
			}
			return answer(t, proj, jobJSON+","+second)
		case phase == 2 && !slices.Contains(req.Running, "CSR-1"):
			phase, afterTeam = 3, &req
			close(g.release["/runs/CSR-2"])
			return answer(t, proj, second)
		case phase == 3 && len(req.Running) == 0:
			stop()
		}
		return answer(t, proj, "")
	})
	if phase != 3 {
		t.Fatalf("stopped in phase %d", phase)
	}
	if len(whileManager) == 0 {
		t.Fatal("no poll while the manager ran")
	}
	for _, req := range whileManager {
		if !req.ManagerIdle || req.ManagerSlots != 9 {
			t.Errorf("poll while the manager ran: manager_idle %v, manager_slots %d; want the other 9 offered", req.ManagerIdle, req.ManagerSlots)
		}
	}
	if afterTeam == nil || slices.Contains(afterTeam.Held, "CSR-2") {
		t.Errorf("poll after the team run, during the manager's: %+v; want the manager's issue not held", afterTeam)
	}
	app.mu.Lock()
	for _, n := range app.nexts {
		if n.ref == "CSR-3" {
			t.Errorf("a second manager job started: %+v", n)
		}
	}
	app.mu.Unlock()
	if l := lastsOf(app, "CSR-1"); len(l) != 1 || l[0].Outcome != "finished" {
		t.Errorf("team lasts = %+v", l)
	}
}

// An answer without manager_job, as an app before CL-241 sends, runs the
// job alone; the poll still says the slot is free throughout.
func TestAnAnswerWithoutManagerJobRunsTheJobAlone(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"paused"}`)}
	offered := -1
	polls := runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case offered < 0 && req.Idle:
			offered = n
			return answer(t, proj, jobJSON)
		case offered >= 0 && len(req.Running) == 0 && n > offered+1:
			stop()
		}
		return answer(t, proj, "")
	})
	for i, p := range polls[1:] {
		if !p.ManagerIdle {
			t.Errorf("poll %d: manager_idle false with no manager run", i+1)
		}
	}
	if l := app.lasts(); len(l) != 1 || l[0].Outcome != "finished" {
		t.Errorf("lasts = %+v", l)
	}
	if st := f.p.Status(); len(st.Managers) != 0 {
		t.Errorf("status names manager runs %q", st.Managers)
	}
}

// A manager run's stop does not commit or push, even when the agent changed
// files: it reports not_pushed. Its run refreshes its clone, without keeping
// earlier work or merging the base, and keeps it with the session.
func TestAManagerRunsStopDoesNotPush(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	f.ws.Clones = []string{"/runs/CSR-2"} // left by an earlier run: replaced, never pushed
	f.cl.Runs = []client.RunReply{ok("s-2", "Planned.")}
	app := &fakeApp{onNext: stepsOf(managerRun, `{"kind":"stop"}`, `{"kind":"done","session":"paused"}`)}
	started, err := f.p.run(context.Background(), app.client(t), proj, managerJob(), managerSlot)
	if !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	reqs := app.requests()
	if len(reqs) != 3 || reqs[0].Workspace.Branch != "cinderline/CSR-2" || reqs[0].Workspace.Base != "main" || reqs[0].Last.Step != "prepare" {
		t.Fatalf("requests = %+v", reqs)
	}
	stop := reqs[2].Last
	if stop.Step != "stop" || stop.Issue != "CSR-2" || stop.Outcome != "not_pushed" || stop.Commit != nil || stop.Secrets != nil {
		t.Errorf("stop facts = %+v", stop)
	}
	// Head and Changed only read: the turn's changed fact (CLR-475).
	if got := methods(f.ws); !slices.Equal(got, []string{"InitBase", "Refresh", "Head", "Changed"}) {
		t.Errorf("workspace calls = %v, want InitBase, Refresh and the turn's reads only", got)
	}
	if c := f.ws.Calls(); c[0].Args[0] != "main" || c[1].Args[0] != "cinderline/CSR-2" || c[1].Args[1] != "main" {
		t.Errorf("workspace calls = %+v", c)
	}
	if tr := turns(f.cl); len(tr) != 1 || tr[0].Dir != "/runs/CSR-2" || tr[0].Token != "manager-token-1234567890" || tr[0].Attachments != attachmentsDir(f.p.State, cfg, "CSR-2") {
		t.Errorf("turns = %+v", tr)
	}
	if n, ok := f.p.readNote("CSR-2"); !ok || !n.Manager || n.Session != "s-2" || n.Origin != "paused" || n.Client != "claude" {
		t.Errorf("note = %+v, %v", n, ok)
	}
}

// hangingDrop is an Environment whose Docker does not answer Drop.
type hangingDrop struct{ environment.Environment }

func (hangingDrop) Drop(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// CLR-581: what a manager run removes at its end has a limit, so a stop
// ends while Docker hangs.
func TestAManagerRunEndsWhileDockerHangs(t *testing.T) {
	old := removeLimit
	t.Cleanup(func() { removeLimit = old })
	removeLimit = 50 * time.Millisecond
	f := newFixture(t)
	f.p.Env = hangingDrop{f.env}
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	app := &fakeApp{onNext: stepsOf(`{"kind":"done","session":"paused"}`)}
	done := make(chan error, 1)
	go func() {
		_, err := f.p.run(context.Background(), app.client(t), proj, managerJob(), managerSlot)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end")
	}
}

// A manager run is never checked, published or merged: such a step ends the
// run with the runner's own stop, which does not push either.
func TestAManagerRunRefusesCheckPublishAndResolve(t *testing.T) {
	for _, step := range []string{
		`{"kind":"check","issue":{"ref":"CSR-2","title":"Plan"}}`,
		`{"kind":"publish"}`,
		`{"kind":"resolve","agent":"Project Manager","session":"new","prompt":"Merge."}`,
	} {
		f := newFixture(t)
		f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
		f.ws.Removes = []error{nil}
		app := &fakeApp{onNext: stepsOf(step, `{"kind":"done","session":"paused"}`)}
		if _, err := f.p.run(context.Background(), app.client(t), proj, managerJob(), managerSlot); err != nil {
			t.Fatal(err)
		}
		l := app.lasts()
		if len(l) != 1 || l[0].Step != "stop" || l[0].Outcome != "not_pushed" || !strings.Contains(deref(l[0].Error), "Project Manager") {
			t.Errorf("%s: lasts = %+v", step, l)
		}
		// No turn ran, so no session keeps the clone: it goes, as before CLR-411.
		if got := methods(f.ws); !slices.Equal(got, []string{"InitBase", "Refresh", "Remove"}) {
			t.Errorf("%s: workspace calls = %v", step, got)
		}
		if len(f.cl.Calls()) != 0 {
			t.Errorf("%s: a turn ran", step)
		}
	}
}

// A follow-up resumes the manager's kept session in its clone refreshed to
// the base: the old clone need not be there, and nothing is fast-forwarded.
func TestAManagerRunResumesItsSessionInAFreshClone(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-2", Note{Dir: "/runs/CSR-2", Session: "s-1", Client: "claude", Origin: "kept", Manager: true})
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	f.cl.Runs = []client.RunReply{ok("", "Answered.")}
	resume := strings.Replace(managerRun, `"session":"new"`, `"session":"resume"`, 1)
	app := &fakeApp{onNext: stepsOf(resume)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, managerJob(), managerSlot); err != nil {
		t.Fatal(err)
	}
	reqs := app.requests()
	if s := reqs[0].Sessions; len(s) != 1 || s[0] != (cinderline.Session{Issue: "CSR-2", Agent: "Project Manager", Origin: "kept"}) {
		t.Errorf("first request sessions = %+v", s)
	}
	if tr := turns(f.cl); len(tr) != 1 || tr[0].SessionID != "s-1" {
		t.Errorf("turns = %+v", tr)
	}
	if l := app.lasts(); len(l) != 1 || l[0].Outcome != "finished" {
		t.Errorf("lasts = %+v", l)
	}
	// Head and Changed only read: the turn's changed fact (CLR-475).
	if got := methods(f.ws); !slices.Equal(got, []string{"InitBase", "Refresh", "Head", "Changed"}) {
		t.Errorf("workspace calls = %v, want InitBase, Refresh and the turn's reads only", got)
	}
	if n, ok := f.p.readNote("CSR-2"); !ok || !n.Manager || n.Session != "s-1" || n.Origin != "kept" {
		t.Errorf("note = %+v, %v", n, ok)
	}
}

// Tidying never pushes or commits a manager's clone, stranded or not: it
// only deletes it, with the run's attachments folder.
func TestTidyNeverPushesAManagerClone(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-2", Note{Dir: "/runs/CSR-2", Session: "s-1", Client: "claude", Origin: "kept", Manager: true})
	f.ws.Clones = []string{"/runs/CSR-2"}
	f.ws.Removes = []error{nil}
	att := attachmentsDir(f.p.State, cfg, "CSR-2")
	if err := os.MkdirAll(att, 0o755); err != nil {
		t.Fatal(err)
	}
	stranded := []workspace.Clone{{Dir: "/runs/CSR-2", Branch: "cinderline/CSR-2"}}
	f.p.tidy(context.Background(), proj, []string{"CSR-2"}, []cinderline.HeldItem{{Ref: "CSR-2", Session: "drop"}}, stranded)
	got := methods(f.ws)
	if slices.Contains(got, "Push") || slices.Contains(got, "Commit") || !slices.Contains(got, "Remove") {
		t.Errorf("workspace calls = %v; want Remove, no Commit or Push", got)
	}
	if _, ok := f.p.readNote("CSR-2"); ok {
		t.Error("note kept")
	}
	if _, err := os.Stat(att); !os.IsNotExist(err) {
		t.Errorf("attachments folder kept: %v", err)
	}
}

// The poll's stop ends only its own run's turn when two runs go at once.
func TestAStopEndsOnlyItsOwnRunsTurn(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}, {Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	g := newGate("/runs/CSR-1", "/runs/CSR-2")
	f.p.Clients["claude"] = g
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew, `{"kind":"done","session":"paused"}`}, "CSR-2": {managerRun, `{"kind":"done","session":"paused"}`}})}
	c := app.client(t)
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = f.p.run(context.Background(), c, proj, soloJob(), 0) })
	<-g.started["/runs/CSR-1"]
	wg.Go(func() { _, _ = f.p.run(context.Background(), c, proj, managerJob(), managerSlot) })
	<-g.started["/runs/CSR-2"]
	f.p.stopTurn("CSR-2")
	// The manager's run reports its stopped turn while the team's turn goes on.
	for deadline := time.Now().Add(5 * time.Second); len(lastsOf(app, "CSR-2")) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the manager's turn did not stop")
		}
	}
	if len(lastsOf(app, "CSR-1")) != 0 {
		t.Error("the team's turn ended with the manager's")
	}
	close(g.release["/runs/CSR-1"])
	wg.Wait()
	if l := lastsOf(app, "CSR-2"); len(l) != 1 || l[0].Outcome != "stopped" {
		t.Errorf("manager lasts = %+v", l)
	}
	if l := lastsOf(app, "CSR-1"); len(l) != 1 || l[0].Outcome != "finished" {
		t.Errorf("team lasts = %+v", l)
	}
}

// Refused hosts are each run's own: a step reports only its issue's.
func TestRefusedHostsArePerRun(t *testing.T) {
	f := newFixture(t)
	f.p.AddRefused("CSR-1", notAllowed("a.example:443"))
	f.p.AddRefused("CSR-2", notAllowed("b.example:443"))
	f.p.AddRefused("CSR-1", notAllowed("A.example:443"))
	if got := hostsOf(f.p.takeRefused("CSR-1", nil, false)); !slices.Equal(got, []string{"a.example:443"}) {
		t.Errorf("CSR-1 refused %q", got)
	}
	if got := f.p.takeRefused("CSR-1", nil, false); got != nil {
		t.Errorf("CSR-1 refused %v again", got)
	}
	if got := hostsOf(f.p.takeRefused("CSR-2", nil, false)); !slices.Equal(got, []string{"b.example:443"}) {
		t.Errorf("CSR-2 refused %q", got)
	}
	if f.p.refused != 3 {
		t.Errorf("refused count %d, want 3", f.p.refused)
	}
}

// A plain stop with both runs in flight ends the loop: it waits for each run once.
func TestAPlainStopEndsBothRuns(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}, {Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	g := newGate("/runs/CSR-1", "/runs/CSR-2")
	g.linger = 50 * time.Millisecond // so the loop sees the stop while both runs are still in flight
	f.p.Clients["claude"] = g
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew}, "CSR-2": {managerRun}})}
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case g.isStarted("/runs/CSR-1") && g.isStarted("/runs/CSR-2"):
			stop()
		case req.Idle && req.ManagerIdle:
			return answer(t, proj, jobJSON+","+managerJobJSON)
		}
		return answer(t, proj, "")
	})
}

// A manager run that does not start holds off the next manager job, not the team's.
func TestAManagerRunThatDoesNotStartHoldsOffOnlyItsSlot(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	broken := strings.Replace(managerJobJSON, `"client":"claude"`, `"client":"nope"`, 1)
	var after *cinderline.PollRequest
	app := &fakeApp{onNext: stepsOf(runNew)}
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case after != nil:
			stop()
		case len(req.Report.Errors) > 0:
			after = &req
			return answer(t, proj, jobJSON)
		case req.ManagerIdle:
			return answer(t, proj, broken)
		}
		return answer(t, proj, "")
	})
	if after == nil || after.ManagerIdle || !after.Idle || after.Report.Errors[0].Issue != "CSR-2" {
		t.Errorf("poll after the manager run did not start: %+v", after)
	}
}

// Tidying a team issue deletes its run's attachments folder too.
func TestTidyDeletesATeamIssuesAttachments(t *testing.T) {
	f := newFixture(t)
	f.ws.Removes = []error{nil}
	att := attachmentsDir(f.p.State, cfg, "CSR-1")
	if err := os.MkdirAll(att, 0o755); err != nil {
		t.Fatal(err)
	}
	f.p.tidy(context.Background(), proj, []string{"CSR-1"}, []cinderline.HeldItem{{Ref: "CSR-1", Session: "drop"}}, nil)
	if _, err := os.Stat(att); !os.IsNotExist(err) {
		t.Errorf("attachments folder kept: %v", err)
	}
}

// CLR-644, decision 2026-12-28-parallel-manager-slots: an app that reads
// manager_slots answers with manager_jobs, and each gets a slot of its own.

// dirPerRef is a workspace whose clones are at /runs/<REF>, so runs that
// start side by side each get their own whatever their order.
type dirPerRef struct{ *workspace.Fake }

func (w dirPerRef) Refresh(_ context.Context, branch, _ string) (string, error) {
	return "/runs/" + path.Base(branch), nil
}

// managerJobsJSON is manager_jobs with a job for each ref, on provider.
func managerJobsJSON(provider string, refs ...string) string {
	var jobs []string
	for _, ref := range refs {
		job := strings.Replace(strings.TrimPrefix(managerJobJSON, `"manager_job":`), "CSR-2", ref, 1)
		jobs = append(jobs, strings.TrimSuffix(job, "}")+`,"provider":"`+provider+`"}`)
	}
	return `"manager_job":null,"manager_jobs":[` + strings.Join(jobs, ",") + `]`
}

// managersFixture is a fixture whose claude is g, with room for runs of 4 GiB
// in its budget and a limited provider, "lan".
func managersFixture(t *testing.T, room int64, g *gate) (*fixture, *ProviderTurns) {
	turns := &ProviderTurns{}
	f := placesProject(t, "CSR", turns, []config.Provider{{Name: "lan", MaxAgents: 20}}, g)
	f.p.Budget = budgetOf(room * 4 << 30)
	f.p.Workspace = dirPerRef{f.ws}
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}} // the team run's
	f.ws.Removes = []error{nil}
	return f, turns
}

func managerSteps(refs ...string) map[string][]string {
	steps := map[string][]string{"CSR-1": {runNew}}
	for _, ref := range refs {
		steps[ref] = []string{strings.Replace(managerRun, "CSR-2", ref, 1)}
	}
	return steps
}

func allStarted(g *gate, refs ...string) bool {
	return !slices.ContainsFunc(refs, func(ref string) bool { return !g.isStarted("/runs/" + ref) })
}

// Three manager jobs of one answer run side by side next to a team run, and
// the next poll names all four. A job for one in flight is not started
// again, one that ends leaves the others going with their memory and
// provider places, and a drain waits for them all.
func TestSeveralManagerJobsRunSideBySide(t *testing.T) {
	g := newGate("/runs/CSR-1", "/runs/CSR-2", "/runs/CSR-3", "/runs/CSR-4")
	f, turns := managersFixture(t, 6, g)
	app := &fakeApp{onNext: perRef(managerSteps("CSR-2", "CSR-3", "CSR-4"))}
	inPlay := func() int { turns.mu.Lock(); defer turns.mu.Unlock(); return len(turns.inPlay["lan"]) }
	jobs := managerJobsJSON("lan", "CSR-2", "CSR-3", "CSR-4")
	drain := make(chan struct{})
	phase := 0
	polls := runLoop(t, f, app, nil, drain, func(n int, req cinderline.PollRequest, _ func()) reply {
		switch {
		case phase == 0:
			phase = 1
			if !req.Idle || req.ManagerSlots != 5 {
				t.Errorf("first poll: idle %v, manager_slots %d; want the team slot and the 5 runs that fit beside it", req.Idle, req.ManagerSlots)
			}
			return answer(t, proj, jobJSON+","+jobs)
		case phase == 1:
			if want := []string{"CSR-1", "CSR-2", "CSR-3", "CSR-4"}; !slices.Equal(req.Running, want) || req.ManagerSlots != 2 {
				t.Errorf("poll next to four runs: running %v, manager_slots %d; want %v and 2", req.Running, req.ManagerSlots, want)
			}
			if !allStarted(g, "CSR-1", "CSR-2", "CSR-3", "CSR-4") {
				break
			}
			if st := f.p.Status(); !slices.Equal(st.Managers, []string{"CSR-2", "CSR-3", "CSR-4"}) {
				t.Errorf("status names manager runs %v", st.Managers)
			}
			if got := reserved(f.p.Budget); got != 16<<30 || inPlay() != 3 {
				t.Errorf("four runs reserve %d, %d in play on lan; want 16 GiB and 3", got, inPlay())
			}
			phase = 2
			close(g.release["/runs/CSR-3"])
		case phase == 2 && !slices.Contains(req.Running, "CSR-3"):
			if want := []string{"CSR-1", "CSR-2", "CSR-4"}; !slices.Equal(req.Running, want) || req.ManagerSlots != 3 {
				t.Errorf("poll after CSR-3 ended: running %v, manager_slots %d; want %v and 3", req.Running, req.ManagerSlots, want)
			}
			if got := reserved(f.p.Budget); got != 12<<30 || inPlay() != 2 {
				t.Errorf("three runs reserve %d, %d in play on lan; want 12 GiB and 2", got, inPlay())
			}
			phase = 3
			close(drain)
			close(g.release["/runs/CSR-1"])
			close(g.release["/runs/CSR-2"])
			return answer(t, proj, "")
		case phase == 3 && slices.Equal(req.Running, []string{"CSR-4"}):
			phase = 4
			if req.ManagerSlots != 0 || req.ManagerIdle || !f.p.InFlight() {
				t.Errorf("draining next to CSR-4: manager_slots %d, manager_idle %v, in flight %v", req.ManagerSlots, req.ManagerIdle, f.p.InFlight())
			}
			close(g.release["/runs/CSR-4"])
		}
		if phase > 2 {
			return answer(t, proj, "")
		}
		return answer(t, proj, managerJobsJSON("lan", "CSR-2", "CSR-4")) // in flight: not started again
	})
	if phase != 4 {
		t.Fatalf("ended in phase %d after %d polls", phase, len(polls))
	}
	for _, ref := range []string{"CSR-1", "CSR-2", "CSR-3", "CSR-4"} {
		if l := lastsOf(app, ref); len(l) != 1 || l[0].Outcome != "finished" {
			t.Errorf("%s lasts = %+v, want one finished turn", ref, l)
		}
	}
	if reserved(f.p.Budget) != 0 || f.p.InFlight() {
		t.Errorf("after the drain: reserved %d, in flight %v", reserved(f.p.Budget), f.p.InFlight())
	}
	noneLeft(t, turns)
}

// A poll offers no more manager slots than runs fit next to its team slot.
// A job whose memory is gone when the answer comes is left, and so is the
// one after it. Where one run fits, the team's slot and the managers' take
// turns, also next to a manager run.
func TestManagerSlotsFitTheMemory(t *testing.T) {
	g := newGate("/runs/CSR-2", "/runs/CSR-3", "/runs/CSR-4")
	f, _ := managersFixture(t, 4, g)
	other := func(runs int64) { // another project's runs, in place of what they held
		if ok, _ := f.p.Budget.reserve(context.Background(), "other", runs*4<<30); !ok {
			t.Errorf("no memory for %d other runs", runs)
		}
	}
	app := &fakeApp{onNext: perRef(managerSteps("CSR-2", "CSR-3", "CSR-4"))}
	type offer struct {
		team     bool
		managers int
	}
	var offers []offer
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		offers = append(offers, offer{req.Idle, req.ManagerSlots})
		if req.ManagerIdle != (req.ManagerSlots > 0) {
			t.Errorf("poll %d: manager_idle %v with manager_slots %d", n, req.ManagerIdle, req.ManagerSlots)
		}
		if n > 0 && !slices.Equal(req.Running, []string{"CSR-2"}) {
			t.Errorf("poll %d: running %v, want CSR-2 alone, the one that still fitted", n, req.Running)
		}
		switch n {
		case 0:
			other(3)
			return answer(t, proj, managerJobsJSON("lan", "CSR-2", "CSR-3", "CSR-4"))
		case 1:
			other(2)
		case 5:
			other(3)
		case 6:
			stop()
		}
		return answer(t, proj, "")
	})
	want := []offer{{true, 3}, {false, 0}, {true, 0}, {false, 1}, {true, 0}, {false, 1}, {false, 0}}
	if !slices.Equal(offers, want) {
		t.Errorf("team slot and manager slots offered per poll = %v, want %v", offers, want)
	}
}

// A conversation that does not start holds off new manager runs only: the
// ones in flight go on, with their status, and a team run may start. A plain
// stop then waits for every run.
func TestAManagerJobThatDoesNotStartEndsNoOther(t *testing.T) {
	g := newGate("/runs/CSR-2", "/runs/CSR-3", "/runs/CSR-4")
	g.linger = 50 * time.Millisecond
	f, _ := managersFixture(t, 9, g)
	app := &fakeApp{onNext: perRef(managerSteps("CSR-2", "CSR-4"))}
	jobs := managerJobsJSON("lan", "CSR-2", "CSR-3", "CSR-4")
	at := strings.Index(jobs, "CSR-3")
	jobs = jobs[:at] + strings.Replace(jobs[at:], `"client":"claude"`, `"client":"nope"`, 1)
	held := false
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		if n == 0 {
			return answer(t, proj, jobs)
		}
		if len(req.Report.Errors) > 0 && allStarted(g, "CSR-2", "CSR-4") {
			held = true
			if req.Report.Errors[0].Issue != "CSR-3" || !req.Idle || req.ManagerSlots != 0 || !slices.Equal(req.Running, []string{"CSR-2", "CSR-4"}) {
				t.Errorf("poll during the hold: errors %+v, idle %v, manager_slots %d, running %v; want CSR-3's error, the team slot alone and the other two running", req.Report.Errors, req.Idle, req.ManagerSlots, req.Running)
			}
			stop()
		}
		return answer(t, proj, "")
	})
	if !held {
		t.Fatal("no poll during the hold")
	}
	if got := g.stopped.Load(); got != 2 {
		t.Errorf("the loop ended after %d of its 2 stopped runs", got)
	}
}

// The budget and the provider places name a run by its slot, so no two
// slots of a project share a name.
func TestEverySlotHasItsOwnName(t *testing.T) {
	p := newFixture(t).p
	names := map[string]int{}
	for n := managerSlot - maxManagers + 1; n < config.MaxParallel; n++ {
		if other, ok := names[p.slot(n)]; ok {
			t.Errorf("slots %d and %d are both named %q", other, n, p.slot(n))
		}
		names[p.slot(n)] = n
	}
}
