package run

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// flipServer answers GET of anything with the model list while it is up and
// with 503 once down; it counts every request it saw.
func flipServer(t *testing.T) (*httptest.Server, func(bool), func() int) {
	t.Helper()
	var mu sync.Mutex
	up, n := true, 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		ok := up
		mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(openAIList))
	}))
	t.Cleanup(s.Close)
	return s,
		func(v bool) { mu.Lock(); up = v; mu.Unlock() },
		func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// twoLan is provider lan with servers a and b, each of one place.
func twoLan(a, b string) config.Provider {
	return config.Provider{Name: "lan", BaseURL: a, MaxAgents: 1, More: []config.Server{{BaseURL: b, MaxAgents: 1}}}
}

// CLR-442: a server whose fetch failed is left out: its place is not counted
// in provider_places and new runs go to the server that answers; a good
// fetch brings it back, its place counts and it gets runs.
func TestALeftOutServerHasNoPlaceAndComesBackWithAFetch(t *testing.T) {
	a, _, _ := flipServer(t)
	b, bUp, _ := flipServer(t)
	out := &ServerOut{}
	providers := []config.Provider{twoLan(a.URL+"/v1", b.URL+"/v1")}
	m := &Models{Out: out}
	src := serverSources("lan", a, b)
	bUp(false)
	m.refresh(context.Background(), src, discard())
	turns := &ProviderTurns{Out: out}
	if got := placesOf(turns, "CSR", providers)["lan"]; got != 1 {
		t.Errorf("places %d, want 1: b is left out", got)
	}
	turns.unreserve("CSR")
	bUp(true)
	m.refresh(context.Background(), src, discard())
	if got := placesOf(turns, "CSR", providers)["lan"]; got != 2 {
		t.Errorf("places %d, want 2 after b answers again", got)
	}
	turns.unreserve("CSR")
	if s, _ := turns.enter("R1", providers[0], ""); s.BaseURL != a.URL+"/v1" {
		t.Errorf("R1 on %s, want the first, a", s.BaseURL)
	}
	if s, _ := turns.enter("R2", providers[0], ""); s.BaseURL != b.URL+"/v1" {
		t.Errorf("R2 on %s, want b: a holds a run in play and b is back", s.BaseURL)
	}
}

// CLR-442: the provider's reported models are those of the servers that
// answer; a server that never answered does not empty the list.
func TestTheReportedModelsAreThoseOfTheServersThatAnswer(t *testing.T) {
	a, _ := modelServer(t, 200, `{"data":[{"id":"x"},{"id":"y"}]}`)
	down, _ := modelServer(t, 503, "")
	m := &Models{Out: &ServerOut{}}
	m.refresh(context.Background(), serverSources("lan", a, down), discard())
	got := m.Get(false)
	if len(got) != 1 || got[0].Provider != "lan" || !slices.Equal(got[0].Models, []string{"x", "y"}) || got[0].ModelsAge == nil {
		t.Errorf("models = %+v, want lan with x and y, the list of the server that answers", got)
	}
}

// CLR-442: with every server left out, the provider reports what one dead
// provider reports today, its places are counted, and a run takes the server
// the pick gives: the runner never refuses a run.
func TestWithEveryServerLeftOutTheProviderBehavesAsToday(t *testing.T) {
	s1, _ := modelServer(t, 200, openAIList)
	s2, _ := modelServer(t, 200, openAIList)
	out := &ServerOut{}
	m := &Models{Out: out}
	m.refresh(context.Background(), serverSources("lan", s1, s2), discard())
	out.drop("lan", s1.URL+"/v1")
	out.drop("lan", s2.URL+"/v1")
	got := m.Get(false)
	if len(got) != 1 || !slices.Equal(got[0].Models, []string{"llama3.1:8b", "qwen/qwen3-coder"}) || got[0].ModelsAge == nil {
		t.Fatalf("models = %+v, want the last good list with its age", got)
	}
	turns := &ProviderTurns{Out: out}
	providers := []config.Provider{twoLan(s1.URL+"/v1", s2.URL+"/v1")}
	if got := placesOf(turns, "CSR", providers)["lan"]; got != 2 {
		t.Errorf("places %d, want 2 counted as today", got)
	}
	turns.unreserve("CSR")
	if s, _ := turns.enter("R1", providers[0], ""); s.BaseURL != s1.URL+"/v1" {
		t.Errorf("R1 on %s, want the first, as the pick gives", s.BaseURL)
	}
}

// opencodeOn runs one turn of a run whose agent is on the provider, as the
// app's steps name it, and returns the turns the client saw. The test sets
// f.p.Turns itself, with the ServerOut it shares with its Models.
func opencodeOn(t *testing.T, f *fixture, pr config.Provider) []client.Turn {
	t.Helper()
	f.p.Clients["opencode"] = f.cl
	f.p.Providers = []config.Provider{pr}
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	model := pr.Name + "/qwen3"
	jb := soloJob()
	jb.Team.Agents[0].Client, jb.Team.Agents[0].Model = "opencode", &model
	if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(runNew)}).client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	return turns(f.cl)
}

// CLR-442: a server that died since its last good fetch is found by the ask
// before a run: the run goes to the next server by the pick, and the dead
// one is left out.
func TestTheAskBeforeARunFindsADeadServer(t *testing.T) {
	first, firstUp, _ := flipServer(t)
	second, _, _ := flipServer(t)
	f := newFixture(t)
	lan := twoLan(first.URL+"/v1", second.URL+"/v1")
	m := &Models{Out: &ServerOut{}}
	f.p.Turns = &ProviderTurns{Out: m.Out}
	m.refresh(context.Background(), serverSources("lan", first, second), discard())
	firstUp(false) // the first died since its last good fetch
	ts := opencodeOn(t, f, lan)
	if len(ts) != 1 || ts[0].Server == nil || ts[0].Server.BaseURL != second.URL+"/v1" {
		t.Fatalf("turns %+v; want the one turn on the second server", ts)
	}
	if !m.Out.isOut("lan", first.URL+"/v1") {
		t.Error("the dead server is not left out")
	}
}

// CLR-442: the ask at the job's start runs beside the loop, so a server
// being asked delays no poll; the run's first turn waits for that ask and
// takes the server that answers, and the dead one is left out.
func TestTheAskAtTheJobsStartDoesNotDelayThePoll(t *testing.T) {
	// The dead server answers the fetch below and blocks, then refuses, the
	// ask before the run.
	var mu sync.Mutex
	deadPhase := 0
	asked, release := make(chan struct{}, 1), make(chan struct{})
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		phase := deadPhase
		mu.Unlock()
		if phase == 0 {
			_, _ = w.Write([]byte(openAIList))
			return
		}
		asked <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	defer dead.Close()
	alive, _, _ := flipServer(t)
	f := newFixture(t)
	lan := twoLan(dead.URL+"/v1", alive.URL+"/v1")
	f.p.Providers = []config.Provider{lan}
	m := &Models{Out: &ServerOut{}}
	f.p.Turns = &ProviderTurns{Out: m.Out}
	f.p.Clients["opencode"] = f.cl
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	m.refresh(context.Background(), serverSources("lan", dead, alive), discard()) // both answer once
	mu.Lock()
	deadPhase = 1
	mu.Unlock()
	app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew}})}
	var polls pollLog
	polls.record(app, func(n int) reply {
		if n == 0 {
			return answer(t, proj, jobOn("lan", "opencode", "lan/qwen3"))
		}
		return answer(t, proj, "")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := loopIn(ctx, t, f, app)
	defer func() { cancel(); <-done }()
	<-asked                  // the ask before the run's first turn is out, and waits
	polls.waitPolls(t, 0, 3) // the loop polls on while the server is asked
	if n := len(f.cl.Calls()); n != 0 {
		t.Fatalf("%d turns started while its server was asked", n)
	}
	close(release) // the dead server does not answer
	until(t, "the turn on the alive server", func() bool { return len(f.cl.Calls()) == 1 })
	if ts := turns(f.cl); ts[0].Server == nil || ts[0].Server.BaseURL != alive.URL+"/v1" {
		t.Errorf("turn on %+v, want the alive server", ts[0].Server)
	}
	if !m.Out.isOut("lan", dead.URL+"/v1") {
		t.Error("the dead server is not left out")
	}
}

// CLR-442: a provider with one server is not asked before a run, as there
// is nothing to choose: it behaves exactly as today.
func TestOneServerIsNotAskedBeforeARun(t *testing.T) {
	s, _, count := flipServer(t)
	f := newFixture(t)
	lan := config.Provider{Name: "lan", BaseURL: s.URL + "/v1", MaxAgents: 1}
	m := &Models{Out: &ServerOut{}}
	f.p.Turns = &ProviderTurns{Out: m.Out}
	m.refresh(context.Background(), serverSources("lan", s), discard())
	n := count()
	ts := opencodeOn(t, f, lan)
	if len(ts) != 1 || ts[0].Server == nil || ts[0].Server.BaseURL != s.URL+"/v1" {
		t.Fatalf("turns %+v; want the one turn on the server", ts)
	}
	if got := count(); got != n {
		t.Errorf("%d requests to the server, want %d: the ask before the run asked again", got, n)
	}
}

// CLR-442: with every server left out, the run takes the server the pick
// gives and no server is asked again: its turn fails as today.
func TestTheRunOnALeftOutProviderIsNotAskedAgain(t *testing.T) {
	d1, _, c1 := flipServer(t)
	d2, _, c2 := flipServer(t)
	f := newFixture(t)
	lan := twoLan(d1.URL+"/v1", d2.URL+"/v1")
	f.p.Turns = &ProviderTurns{Out: &ServerOut{}}
	f.p.Turns.Out.drop("lan", d1.URL+"/v1")
	f.p.Turns.Out.drop("lan", d2.URL+"/v1")
	s, _ := f.p.askServer(context.Background(), "CSR-1", f.p.slot(0), lan, config.Server{BaseURL: d1.URL + "/v1"}, "", nil)
	if s.BaseURL != d1.URL+"/v1" {
		t.Errorf("the run was moved to %s, want the server the pick gives", s.BaseURL)
	}
	if n1, n2 := c1(), c2(); n1 != 0 || n2 != 0 {
		t.Errorf("%d and %d requests, want none: every server is left out", n1, n2)
	}
}

// A server left out and a server back each log one line, not one per fetch,
// with the provider and the server.
func TestLeftOutAndBackAreLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	s, up, _ := flipServer(t)
	m := &Models{Out: &ServerOut{}}
	src := serverSources("lan", s)
	up(false)
	m.refresh(context.Background(), src, log)
	m.refresh(context.Background(), src, log)
	up(true)
	m.refresh(context.Background(), src, log)
	m.refresh(context.Background(), src, log)
	logMu.Lock()
	defer logMu.Unlock()
	got := logs.String()
	if n := strings.Count(got, "a server is left out"); n != 1 {
		t.Errorf("left out logged %d times, want once:\n%s", n, got)
	}
	if n := strings.Count(got, "a server is back"); n != 1 {
		t.Errorf("back logged %d times, want once:\n%s", n, got)
	}
	if !strings.Contains(got, "provider=lan") || !strings.Contains(got, "server="+s.URL+"/v1") {
		t.Errorf("the lines lack the provider or the server:\n%s", got)
	}
}

// CLR-442: a server the fetch leaves out while the ask before a run is out
// to it is still left behind by the run: the run goes to the next server.
func TestTheAskMovesTheRunWhenTheFetchLeftItsServerOutMeanwhile(t *testing.T) {
	out := &ServerOut{}
	var dead *httptest.Server
	dead = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out.drop("lan", dead.URL+"/v1") // the fetch fails on it first
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer dead.Close()
	alive, _, _ := flipServer(t)
	f := newFixture(t)
	lan := twoLan(dead.URL+"/v1", alive.URL+"/v1")
	f.p.Turns = &ProviderTurns{Out: out}
	s, _ := f.p.Turns.enter(f.p.slot(0), lan, "")
	if got, _ := f.p.askServer(context.Background(), "CSR-1", f.p.slot(0), lan, s, "", nil); got.BaseURL != alive.URL+"/v1" {
		t.Errorf("the run is on %s, want the server that answers", got.BaseURL)
	}
}
