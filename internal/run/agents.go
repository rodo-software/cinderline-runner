package run

import (
	"context"
	"math"
	"slices"
	"sync"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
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
	// missed are the providers a project's last poll offered fewer places on
	// than were free, as other polls held them, by project ID.
	missed map[string][]config.Provider
	left   map[string]chan struct{} // by project ID: closed, and dropped, when its loop is woken

	// Out says which servers are left out, shared with the model fetch
	// (Models); nil leaves every server in.
	Out *ServerOut
	// asks are the asks before a run's first turn on a provider, begun
	// where the run got its server (its job naming it), by run and provider.
	asks map[askKey]chan struct{}
}

// serverID is a server of a provider, by the provider's name and its base URL.
type serverID struct{ provider, url string }

// ServerOut says which of a provider's servers are left out (decision
// 2026-12-16-provider-servers): one whose last model fetch, or the ask
// before a run, failed gets no new run, its places are not counted and its
// list is not needed for the provider's models, until a fetch answers
// again. A nil ServerOut, as one not wired, leaves every server in. It is
// safe for concurrent use.
type ServerOut struct {
	mu  sync.Mutex
	out map[serverID]bool
}

// drop leaves out provider's server at url and reports whether it was not
// left out before, so the change is logged once.
func (o *ServerOut) drop(provider, url string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	id := serverID{provider, url}
	if o.out[id] {
		return false
	}
	if o.out == nil {
		o.out = map[serverID]bool{}
	}
	o.out[id] = true
	return true
}

// back takes provider's server at url out of being left out, as a fetch
// answered, and reports whether it was left out before, so the change is
// logged once.
func (o *ServerOut) back(provider, url string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	id := serverID{provider, url}
	if !o.out[id] {
		return false
	}
	delete(o.out, id)
	return true
}

// isOut says whether provider's server at url is left out.
func (o *ServerOut) isOut(provider, url string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.out[serverID{provider, url}]
}

// kept are the servers of a provider that are not left out, or all of them
// when every one is: a provider of only left out servers behaves as one dead
// provider does today.
func (o *ServerOut) kept(provider string, servers []config.Server) []config.Server {
	if o == nil {
		return servers
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var kept []config.Server
	for _, s := range servers {
		if !o.out[serverID{provider, s.BaseURL}] {
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		return servers
	}
	return kept
}

// askKey is one run's ask before its first turn on one provider.
type askKey struct{ provider, run string }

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

// enter puts run in play on p and returns its server there and why it got
// that one: the one it holds (""); else home, the ticket's last server on p
// (CLR-443), when it is still in the config, not left out and has a free
// place ("its own"); else the pick ("picked"), or a move from home with the
// reason ("moved: full", "moved: left out", "moved: gone from the config").
// It never waits and may pass the server's places: a run that goes is not
// refused. A run keeps its server until it ends; nothing moves it, also not
// a server left out after the run took it.
func (t *ProviderTurns) enter(run string, p config.Provider, home string) (config.Server, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	servers := p.Servers()
	if url, ok := t.inPlay[p.Name][run]; ok {
		// Not found only when a reload removed the server, which a run that
		// keeps its config never sees; it then picks again.
		if i := slices.IndexFunc(servers, func(s config.Server) bool { return s.BaseURL == url }); i >= 0 {
			return servers[i], ""
		}
	}
	return t.pickLocked(run, p, home)
}

// pickLocked chooses a server for run on p and puts it in play there, and
// says why: home, the ticket's own server (CLR-443), when it is still in
// the config, not left out and has a free place; else of the servers not
// left out with a free place, the fewest runs in play; with none free, the
// fewest of all; ties to the first in config order (Willem, question 4 C on
// CL-800). A provider of only left out servers behaves as one dead provider
// does: the pick is over all its servers.
func (t *ProviderTurns) pickLocked(run string, p config.Provider, home string) (config.Server, string) {
	all := p.Servers()
	why := "picked"
	if home != "" {
		why = "moved: gone from the config"
		if i := slices.IndexFunc(all, func(s config.Server) bool { return s.BaseURL == home }); i >= 0 {
			n := t.runsOnLocked(p.Name, home)
			switch {
			case t.Out.isOut(p.Name, home):
				why = "moved: left out"
			case all[i].MaxAgents == 0 || n < all[i].MaxAgents+all[i].Lookahead:
				t.putInPlayLocked(p.Name, run, home)
				return all[i], "its own"
			default:
				why = "moved: full"
			}
		}
	}
	servers := t.Out.kept(p.Name, all)
	best, bestFull, bestRuns := 0, true, math.MaxInt
	for i, sv := range servers {
		n := t.runsOnLocked(p.Name, sv.BaseURL)
		full := sv.MaxAgents > 0 && n >= sv.MaxAgents+sv.Lookahead
		if !full && bestFull || full == bestFull && n < bestRuns {
			best, bestFull, bestRuns = i, full, n
		}
	}
	s := servers[best]
	if home != "" && s.BaseURL == home {
		// Every server is left out, or full: the pick lands on the ticket's
		// own server after all, and the run goes there.
		t.putInPlayLocked(p.Name, run, home)
		return s, "its own"
	}
	t.putInPlayLocked(p.Name, run, s.BaseURL)
	return s, why
}

// putInPlayLocked records that run is in play on provider's server at url.
func (t *ProviderTurns) putInPlayLocked(provider, run, url string) {
	if t.inPlay == nil {
		t.inPlay = map[string]map[string]string{}
	}
	if t.inPlay[provider] == nil {
		t.inPlay[provider] = map[string]string{}
	}
	t.inPlay[provider][run] = url
}

// move gives run another of p's servers, as the ask before its first turn
// found its server dead: it picks again, among the servers not left out,
// and records the run there. It reports whether the run is still in play
// on p; a run that ended takes no server. ch, when the ask began at the
// run's job, is the ask's channel: an ask replaced by a newer run on the
// same slot moves no run (nothing moves a run mid-run, decision
// 2026-12-16-provider-servers).
func (t *ProviderTurns) move(run string, p config.Provider, ch chan struct{}) (config.Server, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ch != nil && t.asks[askKey{p.Name, run}] != ch {
		return config.Server{}, false
	}
	if _, ok := t.inPlay[p.Name][run]; !ok {
		return config.Server{}, false
	}
	s, _ := t.pickLocked(run, p, "")
	return s, true
}

// beginAsk marks that the ask before run's first turn on p has begun, where
// the run got its server, and returns its channel: the run's first turn
// waits for it with awaitAsk, and askDone ends it. A newer run on the same
// slot replaces the entry, and the older ask then moves nothing (move) and
// ends nothing (askDone).
func (t *ProviderTurns) beginAsk(run string, p config.Provider) chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asks == nil {
		t.asks = map[askKey]chan struct{}{}
	}
	ch := make(chan struct{})
	t.asks[askKey{p.Name, run}] = ch
	return ch
}

// askDone ends the ask begun by beginAsk on run and p, when its channel is
// still the one registered: a newer run on the same slot has its own.
func (t *ProviderTurns) askDone(run string, p config.Provider, ch chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := askKey{p.Name, run}
	if t.asks[k] == ch {
		delete(t.asks, k)
		close(ch)
	}
}

// awaitAsk waits for the ask begun by beginAsk on run and p, until ctx is
// done; a run that picks its server at its first turn is asked there, and
// none waits.
func (t *ProviderTurns) awaitAsk(ctx context.Context, run string, p config.Provider) {
	t.mu.Lock()
	ch := t.asks[askKey{p.Name, run}]
	t.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

// askServer asks the server s of p once, as the model fetch does (GET its
// models, five seconds), before a run's first turn goes to it (decision
// 2026-12-16-provider-servers). A server that does not answer is left out,
// logged once, and the run takes the next server by the pick, asked as
// well; when every server is left out, the run takes the server the pick
// gives and its turn fails as today. ch is the ask begun at the run's job,
// nil when the ask is the run's own at its turn. It returns the server the
// run goes to and why (as enter says it), the ask's move reading "moved:
// left out".
func (p *Project) askServer(ctx context.Context, issue, run string, pr config.Provider, s config.Server, why string, ch chan struct{}) (config.Server, string) {
	for {
		if p.Turns.Out.isOut(pr.Name, s.BaseURL) {
			return s, why // every server is left out: the run takes the server the pick gives
		}
		// The key of the config version the run started with (CLR-457): the
		// ask goes with the key the turn will go with, not the keychain's.
		key := p.serverKeys[serverID{pr.Name, s.BaseURL}]
		_, err := FetchModels(ctx, ProviderURL(s.BaseURL, "models"), key)
		if err == nil || ctx.Err() != nil {
			return s, why // it answers, or the ask ended with the run, not with the server
		}
		if p.Turns.Out == nil {
			return s, why // nothing is left out where it is not wired
		}
		// A fetch may have left it out meanwhile: the run moves all the same.
		if p.Turns.Out.drop(pr.Name, s.BaseURL) {
			p.Log.Info("a server is left out", "project", p.Config.Key, "issue", issue, "provider", pr.Name, "server", s.BaseURL, "err", err)
		}
		moved, ok := p.Turns.move(run, pr, ch)
		if !ok {
			return s, why // the run ended, or a newer one took its slot: no run moves
		}
		s, why = moved, "moved: left out"
	}
}

// noteServers are the servers of the ticket's last run, from its note, when
// the note still names a session to resume (CLR-443): a ticket returns to
// its own server while the runner holds a context of it. A note that names
// no session names no own server, and one from before the ticket names
// none, so the ticket picks like a new one. The loop asks before the run
// checks its job's ref, which names the note's file, so it is checked here.
func (p *Project) noteServers(ref string) map[string]string {
	if !workspace.IssueRef.MatchString(ref) {
		return nil
	}
	n, ok := p.readNote(ref)
	if !ok || len(n.sessions()) == 0 {
		return nil
	}
	return n.Servers
}

// ownServer is the server of the ticket's last run on pr, from its note
// (CLR-443); "" when the note names no session or no server for pr.
func (p *Project) ownServer(ref string, pr config.Provider) string {
	return p.noteServers(ref)[pr.Name]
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
// wake is called, or places project's poll missed are given back.
func (t *ProviderTurns) placesFreed(project string) <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.left == nil {
		t.left = map[string]chan struct{}{}
	}
	if t.left[project] == nil {
		t.left[project] = make(chan struct{})
	}
	return t.left[project]
}

// wake closes every placesFreed without a place freed: a turn started or stopped
// waiting, which its project's next poll reports (CLR-254).
func (t *ProviderTurns) wake() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wakeLocked()
}

func (t *ProviderTurns) wakeLocked() {
	for project := range t.left {
		t.wakeProjectLocked(project)
	}
}

func (t *ProviderTurns) wakeProjectLocked(project string) {
	if ch := t.left[project]; ch != nil {
		close(ch)
		delete(t.left, project)
	}
}

// freeLocked is how many places p has that no run in play takes, those a
// poll holds included; a server left out has none.
func (t *ProviderTurns) freeLocked(p config.Provider) int {
	free := 0
	for _, s := range t.Out.kept(p.Name, p.Servers()) {
		free += max(s.MaxAgents+s.Lookahead-t.runsOnLocked(p.Name, s.BaseURL), 0)
	}
	return free
}

// reserve holds, for project's poll, every free place of each of providers
// with a limit, in place of what its poll held before, and returns them as
// the poll sends them; nil when no provider has a limit. A place is free
// when it is neither in play on its server nor held by another project's
// poll; a server left out has none (decision 2026-12-16-provider-servers).
func (t *ProviderTurns) reserve(project string, providers []config.Provider) []cinderline.ProviderPlace {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.missed, project)
	var places []cinderline.ProviderPlace
	held := map[string]int{}
	for _, pr := range providers {
		if !limited(pr) {
			continue
		}
		all := t.freeLocked(pr)
		free := all
		for other, r := range t.reserved {
			if other != project {
				free -= r[pr.Name]
			}
		}
		free = max(free, 0)
		if free < all {
			if t.missed == nil {
				t.missed = map[string][]config.Provider{}
			}
			t.missed[project] = append(t.missed[project], pr)
		}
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

// unreserve gives back what project's poll held. Once no poll holds a
// place, it wakes the projects that missed one that is free (decision
// 2026-12-22-missed-places-wake). Not every project, and not while a poll
// still holds one: idle projects would then wake themselves or each other
// for ever. This way the first woken to poll misses nothing, so each round
// wakes fewer.
func (t *ProviderTurns) unreserve(project string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.reserved, project)
	for _, held := range t.reserved {
		for _, n := range held {
			if n > 0 {
				return
			}
		}
	}
	for other, providers := range t.missed {
		if slices.ContainsFunc(providers, func(p config.Provider) bool { return t.freeLocked(p) > 0 }) {
			t.wakeProjectLocked(other)
		}
	}
	clear(t.missed)
}
