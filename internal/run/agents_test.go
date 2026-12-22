package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// CLR-243: a provider's max_agents holds every turn past it until one on
// that provider ends, over every project; other providers and a provider
// without a limit never wait.
func TestProviderTurnsLimit(t *testing.T) {
	var turns ProviderTurns
	ctx := context.Background()
	waits := 0
	waiting := func() { waits++ }
	for range 2 {
		if err := turns.take(ctx, "lan", config.Server{MaxAgents: 2}, waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := turns.take(ctx, "other", config.Server{MaxAgents: 1}, waiting); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := turns.take(ctx, "open", config.Server{MaxAgents: 0}, waiting); err != nil {
			t.Fatal(err)
		}
	}
	if waits != 0 {
		t.Fatalf("waited %d times below the limits", waits)
	}

	got := make(chan error, 1)
	go func() { got <- turns.take(ctx, "lan", config.Server{MaxAgents: 2}, waiting) }()
	select {
	case err := <-got:
		t.Fatalf("a third turn on lan started (%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	turns.done("other", "") // another provider's turn frees no place on lan
	select {
	case err := <-got:
		t.Fatalf("a third turn on lan started after another provider's ended (%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	turns.done("lan", "")
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if waits != 1 {
		t.Errorf("waiting called %d times, want once", waits)
	}
	if n := turns.busy[serverID{"lan", ""}]; n != 2 {
		t.Errorf("lan busy %d, want 2", n)
	}
}

// A limit lowered by a reload holds new turns until the turns in flight are
// under it; a cancelled wait takes no place and says why.
func TestProviderTurnsLowerLimitAndCancel(t *testing.T) {
	var turns ProviderTurns
	for range 2 {
		if err := turns.take(context.Background(), "lan", config.Server{MaxAgents: 2}, nil); err != nil {
			t.Fatal(err)
		}
	}
	got := make(chan error, 1)
	go func() { got <- turns.take(context.Background(), "lan", config.Server{MaxAgents: 1}, nil) }()
	turns.done("lan", "")
	select {
	case err := <-got:
		t.Fatalf("a turn started with 1 in flight and a limit of 1 (%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	turns.done("lan", "")
	if err := <-got; err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	why := errors.New("stopped")
	go func() { got <- turns.take(ctx, "lan", config.Server{MaxAgents: 1}, nil) }()
	time.Sleep(20 * time.Millisecond)
	cancel(why)
	if err := <-got; !errors.Is(err, why) {
		t.Errorf("err = %v, want the cause of the cancel", err)
	}
	if n := turns.busy[serverID{"lan", ""}]; n != 1 {
		t.Errorf("lan busy %d after a cancelled wait, want 1", n)
	}
}

// studio is the base URL of providerFixture's provider.
const studio = "http://studio.local:8080/v1"

// providerFixture is a project whose OpenCode agent Coder runs on the
// runner's provider lan, at most one turn at a time, with one turn on lan
// held elsewhere.
func providerFixture(t *testing.T, model string) (*fixture, cinderline.Job) {
	t.Helper()
	f := newFixture(t)
	f.p.Clients["opencode"] = f.cl
	f.p.Providers = []config.Provider{{Name: "lan", BaseURL: studio, MaxAgents: 1}}
	f.p.Turns = &ProviderTurns{}
	if err := f.p.Turns.take(context.Background(), "lan", f.p.Providers[0].Servers()[0], nil); err != nil {
		t.Fatal(err)
	}
	jb := soloJob()
	jb.Team.Agents[0].Client, jb.Team.Agents[0].Model = "opencode", &model
	return f, jb
}

// waitForStep waits until run ref has a step in flight that the poll's stop can end.
func waitForStep(t *testing.T, p *Project, ref string) {
	t.Helper()
	for range 500 {
		p.mu.Lock()
		in := p.stopRuns[ref] != nil
		p.mu.Unlock()
		if in {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no step in flight")
}

// CLR-243: a turn on a provider at its max_agents waits for a place and
// starts once another turn on it ends; it then holds the place until it ends.
func TestATurnWaitsForItsProvider(t *testing.T) {
	f, jb := providerFixture(t, "lan/qwen3")
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew)}
	c := app.client(t)
	done := make(chan error, 1)
	go func() { _, err := f.p.run(context.Background(), c, proj, jb, 0); done <- err }()
	waitForStep(t, f.p, "CSR-1")
	time.Sleep(50 * time.Millisecond)
	if n := len(f.cl.Calls()); n != 0 {
		t.Fatalf("%d turns started on a full provider", n)
	}
	f.p.Turns.done("lan", studio)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lasts := app.lasts(); len(f.cl.Calls()) != 1 || len(lasts) != 1 || lasts[0].Outcome != "finished" {
		t.Fatalf("calls %d, lasts %+v", len(f.cl.Calls()), lasts)
	}
	if n := f.p.Turns.busy[serverID{"lan", studio}]; n != 0 {
		t.Errorf("lan busy %d after the turn, want 0", n)
	}
}

// Only a turn on the runner's own provider waits: OpenRouter's, an unknown
// provider's and another client's do not.
func TestOtherTurnsDoNotWaitForAProvider(t *testing.T) {
	for _, tc := range []struct{ client, model string }{
		{"opencode", "openrouter/qwen/qwen3"},
		{"opencode", "qwen3"},
		{"opencode", "elsewhere/qwen3"},
		{"claude", "lan/qwen3"},
	} {
		f, jb := providerFixture(t, tc.model)
		jb.Team.Agents[0].Client = tc.client
		f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
		if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(runNew)}).client(t), proj, jb, 0); err != nil {
			t.Fatal(err)
		}
		if len(f.cl.Calls()) != 1 {
			t.Errorf("%s %s: the turn did not run", tc.client, tc.model)
		}
	}
}

// The poll's stop ends a turn that waits for its provider as stopped,
// without running it or taking a place.
func TestAStopEndsATurnWaitingForItsProvider(t *testing.T) {
	f, jb := providerFixture(t, "lan/qwen3")
	app := &fakeApp{onNext: stepsOf(runNew)}
	c := app.client(t)
	done := make(chan error, 1)
	go func() { _, err := f.p.run(context.Background(), c, proj, jb, 0); done <- err }()
	waitForStep(t, f.p, "CSR-1")
	f.p.stopTurn("CSR-1")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lasts := app.lasts(); len(f.cl.Calls()) != 0 || len(lasts) != 1 || lasts[0].Outcome != "stopped" {
		t.Fatalf("calls %d, lasts %+v", len(f.cl.Calls()), lasts)
	}
	if n := f.p.Turns.busy[serverID{"lan", studio}]; n != 1 {
		t.Errorf("lan busy %d, want only the turn held elsewhere", n)
	}
}

// placesOf are the places reserved for poll, by provider, read as the poll sends them.
func placesOf(t *ProviderTurns, poll string, providers []config.Provider) map[string]int {
	out := map[string]int{}
	for _, pl := range t.reserve(poll, providers) {
		out[pl.Provider] = pl.Free
	}
	return out
}

// CLR-253: a provider with max_agents has max_agents + lookahead places for
// runs in play; a provider without a limit has none listed, and with no
// limited provider the list is nil. A run is in play once, on every
// provider it is on, and leaves them all when it ends.
func TestProviderPlaces(t *testing.T) {
	var turns ProviderTurns
	providers := []config.Provider{{Name: "lan", MaxAgents: 1}, {Name: "ahead", MaxAgents: 1, Lookahead: 1}, {Name: "open"}}
	check := func(what string, want map[string]int) {
		t.Helper()
		got := placesOf(&turns, "CSR", providers)
		turns.unreserve("CSR")
		if !maps.Equal(got, want) {
			t.Errorf("%s: places %v, want %v", what, got, want)
		}
	}
	check("idle", map[string]int{"lan": 1, "ahead": 2})
	turns.enter("CSR", config.Provider{Name: "lan"}, "")
	turns.enter("CSR", config.Provider{Name: "lan"}, "") // once
	turns.enter("CSR", config.Provider{Name: "ahead"}, "")
	check("one run on both", map[string]int{"lan": 0, "ahead": 1})
	turns.enter("WEB", config.Provider{Name: "ahead"}, "")
	check("two runs on ahead", map[string]int{"lan": 0, "ahead": 0})
	turns.enter("APP", config.Provider{Name: "ahead"}, "") // past the cap: a run that goes is never refused
	check("three runs on ahead", map[string]int{"lan": 0, "ahead": 0})
	if left := turns.leave("CSR", providers); !left {
		t.Error("CSR left lan and ahead, both limited, yet no limited place was freed")
	}
	check("CSR ended", map[string]int{"lan": 1, "ahead": 0})
	turns.leave("APP", providers)
	check("APP ended", map[string]int{"lan": 1, "ahead": 1})
	if turns.leave("APP", providers) {
		t.Error("a run that is in play nowhere freed a place")
	}
	turns.enter("WEB", config.Provider{Name: "open"}, "")
	turns.leave("WEB", []config.Provider{{Name: "open"}, {Name: "ahead"}})
	check("WEB ended", map[string]int{"lan": 1, "ahead": 2})

	if got := turns.reserve("CSR", []config.Provider{{Name: "open"}}); got != nil {
		t.Errorf("no provider with a limit: %v, want nil", got)
	}
	turns.unreserve("CSR")
	if len(turns.inPlay) != 0 || len(turns.reserved) != 0 {
		t.Errorf("left in play %v, reserved %v; want none", turns.inPlay, turns.reserved)
	}
}

// A place is in one outstanding poll at a time: a second poll gets only
// what the first left, its own earlier reservation is replaced, and an
// unreserve gives the places back.
func TestProviderPlacesReservedByOnePoll(t *testing.T) {
	var turns ProviderTurns
	providers := []config.Provider{{Name: "lan", MaxAgents: 2, Lookahead: 1}}
	turns.enter("APP", config.Provider{Name: "lan"}, "")
	if got := placesOf(&turns, "CSR", providers)["lan"]; got != 2 {
		t.Errorf("CSR's poll: %d, want 2", got)
	}
	if got := placesOf(&turns, "CSR", providers)["lan"]; got != 2 {
		t.Errorf("CSR's next poll: %d, want its own 2 again", got)
	}
	if got := placesOf(&turns, "WEB", providers)["lan"]; got != 0 {
		t.Errorf("WEB's poll next to CSR's: %d, want 0", got)
	}
	turns.unreserve("CSR")
	if got := placesOf(&turns, "WEB", providers)["lan"]; got != 2 {
		t.Errorf("WEB's poll after CSR's: %d, want 2", got)
	}
}

// A run is in play on the provider from enter, also while its turn waits,
// and a run already in play is not counted again.
func TestATurnPutsItsRunInPlay(t *testing.T) {
	var turns ProviderTurns
	providers := []config.Provider{{Name: "lan", MaxAgents: 1}}
	take := func(run string) error {
		s, _ := turns.enter(run, providers[0], "")
		return turns.take(context.Background(), "lan", s, nil)
	}
	if err := take("CSR"); err != nil {
		t.Fatal(err)
	}
	turns.done("lan", "")
	if err := take("CSR"); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- take("WEB") }()
	until(t, "WEB in play", func() bool { turns.mu.Lock(); defer turns.mu.Unlock(); return len(turns.inPlay["lan"]) == 2 })
	if p := placesOf(&turns, "X", providers)["lan"]; p != 0 {
		t.Errorf("places %d, want 0", p)
	}
	turns.unreserve("X")
	turns.done("lan", "")
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	turns.done("lan", "")
	turns.leave("CSR", providers)
	turns.leave("WEB", providers)
	if len(turns.inPlay) != 0 {
		t.Errorf("in play %v, want none", turns.inPlay)
	}
}

// A run that leaves a limited provider wakes every waiter of placesFreed; one
// that leaves only providers without a limit does not.
func TestLeavingAProviderWakes(t *testing.T) {
	var turns ProviderTurns
	freed := turns.placesFreed("WEB")
	turns.enter("CSR", config.Provider{Name: "open"}, "")
	turns.leave("CSR", []config.Provider{{Name: "open"}})
	select {
	case <-freed:
		t.Error("woken by a provider without a limit")
	default:
	}
	turns.enter("CSR", config.Provider{Name: "lan"}, "")
	turns.leave("CSR", []config.Provider{{Name: "lan", MaxAgents: 1}})
	select {
	case <-freed:
	default:
		t.Error("not woken when a place on lan was freed")
	}
	select {
	case <-turns.placesFreed("WEB"):
		t.Error("the next channel is closed already")
	default:
	}
}

// CLR-508: a poll that gives places back wakes the projects whose own poll
// missed them, once no poll holds a place, and no other: an idle project
// that woke itself, or two that woke each other, would poll without end.
func TestPlacesGivenBackWakeWhoMissedThem(t *testing.T) {
	lan, wan := config.Provider{Name: "lan", MaxAgents: 2}, config.Provider{Name: "wan", MaxAgents: 1}
	both := []config.Provider{lan, wan}
	setup := func() (*ProviderTurns, func(what string, want ...string)) {
		turns := &ProviderTurns{}
		left := map[string]<-chan struct{}{}
		for _, id := range []string{"A", "B", "C"} {
			left[id] = turns.placesFreed(id)
		}
		return turns, func(what string, want ...string) {
			t.Helper()
			var woken []string
			for _, id := range []string{"A", "B", "C"} {
				select {
				case <-left[id]:
					woken = append(woken, id)
					left[id] = turns.placesFreed(id)
				default:
				}
			}
			if !slices.Equal(woken, want) {
				t.Errorf("%s: woken %v, want %v", what, woken, want)
			}
		}
	}

	turns, woken := setup()
	turns.reserve("A", both)
	turns.unreserve("A")
	woken("an idle poll alone")

	turns.reserve("A", both)
	turns.reserve("B", both)
	turns.enter("A/0", lan, "")
	woken("A's poll still out")
	turns.unreserve("A")
	woken("A used one of lan's two places", "B")
	turns.unreserve("B")
	woken("B's poll, which held none")
	turns.reserve("B", both)
	turns.unreserve("B")
	woken("B's next poll, alone and unused")

	turns, woken = setup()
	turns.reserve("A", []config.Provider{lan})
	turns.reserve("B", []config.Provider{lan})
	turns.enter("A/0", lan, "")
	turns.enter("A/1", lan, "")
	turns.unreserve("A")
	turns.unreserve("B")
	woken("A used every place")

	// Three idle polls at once: each round of wakes is smaller than the last.
	turns, woken = setup()
	for _, round := range [][]string{{"A", "B", "C"}, {"B", "C"}, {"C"}} {
		for _, id := range round {
			turns.reserve(id, both)
		}
		for _, id := range round {
			turns.unreserve(id)
		}
		woken(fmt.Sprintf("after the polls of %v", round), round[1:]...)
	}

	// A run that ends between two polls splits the places, so each misses
	// some of the other's. They are woken when neither holds any, not each
	// by the other while it polls, which would never end.
	turns, woken = setup()
	turns.enter("C/0", wan, "")
	turns.reserve("A", both) // lan's two
	turns.leave("C/0", both)
	woken("a run left wan", "A", "B", "C")
	turns.reserve("B", both) // wan's one, and misses lan's
	turns.unreserve("A")
	woken("B's poll holds wan's place")
	turns.reserve("A", both) // lan's two again, and misses wan's
	turns.unreserve("B")
	woken("A's poll holds lan's places")
	turns.unreserve("A")
	woken("no poll holds a place", "A", "B")
	turns.reserve("A", both)
	turns.reserve("B", both)
	turns.unreserve("A")
	woken("A had every place", "B")
	turns.unreserve("B")
	turns.reserve("B", both)
	turns.unreserve("B")
	woken("B had every place")
}

// twoServers is provider lan with servers a and b, each of max places.
func twoServers(a, b int) config.Provider {
	return config.Provider{Name: "lan", BaseURL: "http://a:1/v1", MaxAgents: a, More: []config.Server{{BaseURL: "http://b:1/v1", MaxAgents: b}}}
}

// Decision 2026-12-16-provider-servers: a provider's places are the sum of
// its servers'; two runs land on two servers of one place each, and a run
// keeps its server.
func TestServerPlaces(t *testing.T) {
	var turns ProviderTurns
	lan := twoServers(1, 1)
	providers := []config.Provider{lan}
	if got := placesOf(&turns, "CSR", providers)["lan"]; got != 2 {
		t.Errorf("idle: %d places, want 2", got)
	}
	turns.unreserve("CSR")
	s1, why1 := turns.enter("R1", lan, "")
	if s2, why2 := turns.enter("R2", lan, ""); why1 == "" || why2 == "" || s1.BaseURL != "http://a:1/v1" || s2.BaseURL != "http://b:1/v1" {
		t.Errorf("servers %s and %s, want a then b", s1.BaseURL, s2.BaseURL)
	}
	if again, why := turns.enter("R1", lan, ""); why != "" || again != s1 {
		t.Errorf("R1 again: %s, why %q; want it kept", again.BaseURL, why)
	}
	if got := placesOf(&turns, "CSR", providers)["lan"]; got != 0 {
		t.Errorf("both taken: %d places, want 0", got)
	}
	turns.unreserve("CSR")
	if !turns.leave("R1", providers) {
		t.Error("R1 left a limited server, yet no place was freed")
	}
	if got := placesOf(&turns, "CSR", providers)["lan"]; got != 1 {
		t.Errorf("R1 ended: %d places, want 1", got)
	}
	if got := placesOf(&turns, "WEB", providers)["lan"]; got != 0 {
		t.Errorf("WEB's poll next to CSR's: %d, want 0", got)
	}
	turns.unreserve("CSR")
	turns.unreserve("WEB")
	if s, _ := turns.enter("R3", lan, ""); s.BaseURL != "http://a:1/v1" {
		t.Errorf("R3 on %s, want the free a", s.BaseURL)
	}
	// A server without max_agents leaves the provider unlisted, as a provider without it.
	if got := turns.reserve("CSR", []config.Provider{twoServers(1, 0)}); got != nil {
		t.Errorf("a server without a limit: %v, want the provider unlisted", got)
	}
}

// The pick: of the servers with a free place, the fewest runs in play,
// ties to the first; with none free, the fewest runs of all.
func TestServerPick(t *testing.T) {
	var turns ProviderTurns
	lan := twoServers(4, 1)
	var got []string
	for _, run := range []string{"R1", "R2", "R3", "R4", "R5", "R6"} {
		s, _ := turns.enter(run, lan, "")
		got = append(got, s.BaseURL[7:8])
	}
	if want := []string{"a", "b", "a", "a", "a", "b"}; !slices.Equal(got, want) {
		t.Errorf("servers %v, want %v", got, want)
	}
}

// Every turn of one run on a provider goes to the server the run took,
// with that server's key, also on a later turn; a run whose first turn is
// on another client takes its server at its first turn on the provider.
func TestARunKeepsItsServer(t *testing.T) {
	f := newFixture(t)
	f.p.Clients["opencode"] = f.cl
	// Real servers: the ask before the run asks the server the run took
	// (decision 2026-12-16-provider-servers), which a fake URL cannot answer.
	first, _ := modelServer(t, 200, openAIList)
	second, _ := modelServer(t, 200, openAIList)
	lan := config.Provider{Name: "lan", BaseURL: first.URL + "/v1", MaxAgents: 1, More: []config.Server{{BaseURL: second.URL + "/v1", MaxAgents: 1}}}
	f.p.Providers = []config.Provider{lan}
	f.p.Turns = &ProviderTurns{}
	for kind, key := range map[secrets.Kind]string{secrets.ServerKey(lan, first.URL+"/v1"): "sk-a", secrets.ServerKey(lan, second.URL+"/v1"): "sk-b"} {
		if _, err := f.p.Secrets.Set(secrets.Runner, kind, key); err != nil {
			t.Fatal(err)
		}
	}
	// The snapshot NewProject takes (CLR-457); the run keeps it.
	var err error
	f.p.serverKeys, err = providerServerKeys(f.p.Providers, f.p.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	f.p.Turns.enter("elsewhere", lan, "") // a run of another project holds the first
	model := "lan/qwen3"
	jb := soloJob()
	jb.Team.Agents = append(jb.Team.Agents, cinderline.TeamAgent{Name: "Local", Client: "opencode", Model: &model})
	f.cl.Runs = []client.RunReply{ok("s1", "Done."), ok("s2", "Done."), ok("s3", "Done.")}
	local := `{"kind":"run","issue":{"ref":"CSR-1","title":"Fix it"},"agent":"Local","session":"new","prompt":"Do it."}`
	if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(runNew, local, local)}).client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	ts := turns(f.cl)
	if len(ts) != 3 || ts[0].Server != nil {
		t.Fatalf("turns %d, first on %+v; want 3, the first on no server", len(ts), ts[0].Server)
	}
	for i, tn := range ts[1:] {
		if tn.Server == nil || *tn.Server != (client.Provider{BaseURL: second.URL + "/v1", Key: "sk-b"}) {
			t.Errorf("turn %d on %+v, want the second server with its key", i+2, tn.Server)
		}
	}
}

// CLR-457: removing the provider's first server moves the next one's key to
// the provider's name and deletes the removed server's; a run in flight
// keeps the keys of the config version it started with, so its next turn
// still goes with the key of the server it is on, whichever one that is.
func TestARunKeepsItsServerKeyAfterARemoval(t *testing.T) {
	for _, onFirst := range []bool{true, false} {
		what := "on the second server"
		if onFirst {
			what = "on the first server"
		}
		t.Run(what, func(t *testing.T) {
			f := newFixture(t)
			f.p.Clients["opencode"] = f.cl
			// Real servers: the ask before the run asks the server the run took.
			first, _ := modelServer(t, 200, openAIList)
			second, _ := modelServer(t, 200, openAIList)
			lan := config.Provider{Name: "lan", BaseURL: first.URL + "/v1", MaxAgents: 1, More: []config.Server{{BaseURL: second.URL + "/v1", MaxAgents: 1}}}
			f.p.Providers = []config.Provider{lan}
			f.p.Turns = &ProviderTurns{}
			for kind, key := range map[secrets.Kind]string{secrets.ServerKey(lan, lan.BaseURL): "sk-a", secrets.ServerKey(lan, second.URL+"/v1"): "sk-b"} {
				if _, err := f.p.Secrets.Set(secrets.Runner, kind, key); err != nil {
					t.Fatal(err)
				}
			}
			// The snapshot NewProject takes; the run keeps it.
			var err error
			f.p.serverKeys, err = providerServerKeys(f.p.Providers, f.p.Secrets)
			if err != nil {
				t.Fatal(err)
			}
			wantURL, wantKey := lan.BaseURL, "sk-a"
			if !onFirst {
				// A run of another project holds the first: this one takes the second.
				f.p.Turns.enter("elsewhere", lan, "")
				wantURL, wantKey = second.URL+"/v1", "sk-b"
			}
			model := "lan/qwen3"
			jb := soloJob()
			jb.Team.Agents = append(jb.Team.Agents, cinderline.TeamAgent{Name: "Local", Client: "opencode", Model: &model})
			f.cl.Runs = []client.RunReply{ok("s1", "Done."), ok("s2", "Done."), ok("s3", "Done.")}
			removed := false
			f.cl.OnRun = func(tn client.Turn) {
				if removed || tn.Server == nil {
					return
				}
				removed = true
				// As manage.RemoveServer does when it removes the first
				// server: the next one's key moves to the provider's name,
				// and the removed server's own key goes.
				if _, err := f.p.Secrets.Set(secrets.Runner, secrets.ProviderKey("lan"), "sk-b"); err != nil {
					t.Error(err)
				}
				if err := f.p.Secrets.Delete(secrets.Runner, secrets.ServerKey(lan, second.URL+"/v1")); err != nil {
					t.Error(err)
				}
			}
			local := `{"kind":"run","issue":{"ref":"CSR-1","title":"Fix it"},"agent":"Local","session":"new","prompt":"Do it."}`
			if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(runNew, local, local)}).client(t), proj, jb, 0); err != nil {
				t.Fatal(err)
			}
			ts := turns(f.cl)
			if len(ts) != 3 {
				t.Fatalf("turns %d, want 3", len(ts))
			}
			for i, tn := range ts[1:] {
				if tn.Server == nil || tn.Server.BaseURL != wantURL || tn.Server.Key != wantKey {
					t.Errorf("turn %d on %+v, want the server %s with its key %q", i+2, tn.Server, wantURL, wantKey)
				}
			}
		})
	}
}

// takeAs puts run in play on provider's one server of limit places and
// takes a turn there, as a turn of the run does.
func (t *ProviderTurns) takeAs(ctx context.Context, run, provider string, limit int, waiting func()) error {
	s, _ := t.enter(run, config.Provider{Name: provider, MaxAgents: limit}, "")
	return t.take(ctx, provider, s, waiting)
}
