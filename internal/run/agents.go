package run

import (
	"context"
	"math"
	"slices"
	"sync"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// ProviderTurns are the agent turns in flight on each server of the
// runner's model providers, over every project, so a server's max_agents
// holds the turns past it (CLR-243), and the runs in play on each, so a
// poll tells the app how many more it may start (CLR-253, decision
// 2026-11-25-provider-places in the app repository); a provider's places
// are the sum of its servers' (decision 2026-12-16-provider-servers). The
// zero value is ready; it is safe for concurrent use: every project's runs
// share one, also over a reload.
type ProviderTurns struct {
	mu    sync.Mutex
	busy  map[serverID]int // its turns in flight
	freed chan struct{}    // closed, and replaced, when a turn ends

	// A run is in play on a provider, on one of its servers, from its job,
	// or its first turn on it, until it ends; runs are named as the budget
	// names them (Project.slot).
	inPlay map[string]map[string]string // by provider, then run: its server's base URL
	// reserved are the places each poll in flight offered, by project ID,
	// then by provider: a place is in one outstanding poll at a time.
	reserved map[string]map[string]int
	left     chan struct{} // closed, and replaced, when a run leaves a limited provider
}

// serverID is a server of a provider, by the provider's name and its base URL.
type serverID struct{ provider, url string }

// take holds a place for one turn on provider's server s: at once while
// fewer than its max_agents turns are on it, or when that is 0; otherwise
// it calls waiting, once, and waits for a turn on it to end. It gives up
// with ctx's cause. The limit is the caller's, as its config has it: a
// reload may lower it while turns of the older config are in flight, and
// they count. The caller puts the run in play first (enter).
func (t *ProviderTurns) take(ctx context.Context, provider string, s config.Server, waiting func()) error {
	id := serverID{provider, s.BaseURL}
	for {
		t.mu.Lock()
		if t.busy == nil {
			t.busy, t.freed = map[serverID]int{}, make(chan struct{})
		}
		if s.MaxAgents == 0 || t.busy[id] < s.MaxAgents {
			t.busy[id]++
			t.mu.Unlock()
			return nil
		}
		freed := t.freed
		t.mu.Unlock()
		if waiting != nil {
			waiting()
			waiting = nil
		}
		select {
		case <-freed:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// done frees the place a turn on provider's server at url held.
func (t *ProviderTurns) done(provider, url string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := serverID{provider, url}
	if t.busy[id]--; t.busy[id] <= 0 {
		delete(t.busy, id)
	}
	close(t.freed) // wakes every waiter; those of other servers wait again
	t.freed = make(chan struct{})
}

// enter puts run in play on p and returns its server there: the one it
// holds, or else one it picks now (picked). It never waits and may pass
// the server's places: a run that goes is not refused. A run keeps its
// server until it ends; nothing moves it.
func (t *ProviderTurns) enter(run string, p config.Provider) (s config.Server, picked bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	servers := p.Servers()
	if url, ok := t.inPlay[p.Name][run]; ok {
		// Not found only when a reload removed the server, which a run that
		// keeps its config never sees; it then picks again.
		if i := slices.IndexFunc(servers, func(s config.Server) bool { return s.BaseURL == url }); i >= 0 {
			return servers[i], false
		}
	}
	// The pick: of the servers with a free place, the fewest runs in play;
	// with none free, the fewest of all; ties to the first in config order
	// (Willem, question 4 C on CL-800).
	best, bestFull, bestRuns := 0, true, math.MaxInt
	for i, sv := range servers {
		n := t.runsOnLocked(p.Name, sv.BaseURL)
		full := sv.MaxAgents > 0 && n >= sv.MaxAgents+sv.Lookahead
		if !full && bestFull || full == bestFull && n < bestRuns {
			best, bestFull, bestRuns = i, full, n
		}
	}
	if t.inPlay == nil {
		t.inPlay = map[string]map[string]string{}
	}
	if t.inPlay[p.Name] == nil {
		t.inPlay[p.Name] = map[string]string{}
	}
	t.inPlay[p.Name][run] = servers[best].BaseURL
	return servers[best], true
}

// runsOnLocked is how many runs are in play on provider's server at url.
func (t *ProviderTurns) runsOnLocked(provider, url string) int {
	n := 0
	for _, u := range t.inPlay[provider] {
		if u == url {
			n++
		}
	}
	return n
}

// limited says every server of p has a max_agents, so p has places.
func limited(p config.Provider) bool {
	return !slices.ContainsFunc(p.Servers(), func(s config.Server) bool { return s.MaxAgents == 0 })
}

// leave takes run out of play on every provider, as it ended. It says
// whether that freed a place on one of providers with a limit, and then
// wakes every placesFreed.
func (t *ProviderTurns) leave(run string, providers []config.Provider) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	freed := false
	for pr, runs := range t.inPlay {
		if _, ok := runs[run]; !ok {
			continue
		}
		delete(runs, run)
		if len(runs) == 0 {
			delete(t.inPlay, pr)
		}
		for _, c := range providers {
			freed = freed || c.Name == pr && limited(c)
		}
	}
	if freed {
		t.wakeLocked()
	}
	return freed
}

// placesFreed is closed when a run next leaves a provider with a limit,
// or wake is called.
func (t *ProviderTurns) placesFreed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.left == nil {
		t.left = make(chan struct{})
	}
	return t.left
}

// wake closes placesFreed without a place freed: a turn started or stopped
// waiting, which its project's next poll reports (CLR-254).
func (t *ProviderTurns) wake() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wakeLocked()
}

func (t *ProviderTurns) wakeLocked() {
	if t.left != nil {
		close(t.left)
	}
	t.left = make(chan struct{})
}

// reserve holds, for project's poll, every free place of each of providers
// with a limit, in place of what its poll held before, and returns them as
// the poll sends them; nil when no provider has a limit. A place is free
// when it is neither in play on its server nor held by another project's poll.
func (t *ProviderTurns) reserve(project string, providers []config.Provider) []cinderline.ProviderPlace {
	t.mu.Lock()
	defer t.mu.Unlock()
	var places []cinderline.ProviderPlace
	held := map[string]int{}
	for _, pr := range providers {
		if !limited(pr) {
			continue
		}
		free := 0
		for _, s := range pr.Servers() {
			free += max(s.MaxAgents+s.Lookahead-t.runsOnLocked(pr.Name, s.BaseURL), 0)
		}
		for other, r := range t.reserved {
			if other != project {
				free -= r[pr.Name]
			}
		}
		free = max(free, 0)
		held[pr.Name] = free
		places = append(places, cinderline.ProviderPlace{Provider: pr.Name, Free: free})
	}
	if places == nil {
		delete(t.reserved, project)
		return nil
	}
	if t.reserved == nil {
		t.reserved = map[string]map[string]int{}
	}
	t.reserved[project] = held
	return places
}

// unreserve gives back what project's poll held.
func (t *ProviderTurns) unreserve(project string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.reserved, project)
}
