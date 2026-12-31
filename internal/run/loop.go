package run

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"path"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// The loop's waits.
const (
	defaultPollAfter   = 30 * time.Second // while the app sends no poll_after
	defaultReviewAfter = time.Minute      // while the app sends no review_after
	maxPollAfter       = time.Hour        // a bad value must not stall the runner
	maxBackoff         = time.Minute      // between failed polls, from 1s doubling
	upgradeWait        = time.Hour        // after a 426: a new minimum stays until the person updates
	minStartWait       = time.Minute      // after a run that did not start, doubling
	maxStartWait       = 10 * time.Minute
	tidyEvery          = 10 * time.Minute // how often an idle runner sends held, besides after each run
	searchEvery        = 5 * time.Minute  // between searches for the highest ticket number, which every answer may ask for
)

// Environments are the environments this runner can run, for the report.
var Environments = []string{"default", "docker"}

// waitFor is the wait before the next poll for an interval d: d plus a
// random quarter of it, at most three seconds, so many runners polling one
// app do not line up. A variable so tests need not wait.
var waitFor = func(d time.Duration) time.Duration {
	if j := min(d/4, 3*time.Second); j > 0 {
		return d + rand.N(j)
	}
	return d
}

// ended is how a run ended, for the loop.
type ended struct {
	ref     string
	slot    int       // a team slot, or managerSlot or below
	began   time.Time // when the loop started it
	started bool
	err     error
}

// loop is the state of one project's loop, owned by its goroutine.
type loop struct {
	p        *Project
	c        *cinderline.Client
	ctx      context.Context
	drain    <-chan struct{} // closed: drain
	draining bool

	running []string   // the team's runs in flight, by slot; "": the slot is free
	slots   int        // the team slots at this poll; running is longer while runs of slots above it are in flight
	runDone chan ended // room for every slot's run
	// managers are the Project Manager's runs in flight; managers[i] is
	// slot managerSlot-i; "": the slot is free.
	managers [maxManagers]string

	upkeep     bool                         // a pass is in flight
	upkeepRefs []string                     // the issues of the pass in flight
	upkeepDone chan []cinderline.ReviewFact // room for one: one pass at a time
	facts      []cinderline.ReviewFact      // the last pass's facts; nil until one ended
	lastUpkeep time.Time
	review     time.Duration                    // the app's review_after
	checked    []cinderline.MergeCheckFact      // the merge checks of the last answer, for the next poll
	watching   bool                             // a pass of watchChecks is in flight
	watchDone  chan []cinderline.MergeCheckFact // room for one: one pass at a time
	unmerged   []string                         // the refs of the last answer with no merge scheduled any more, for the next poll

	searching  bool                                 // a search for the highest ticket number is in flight
	searchDone chan *cinderline.HighestTicketNumber // room for one: one search at a time
	highest    *cinderline.HighestTicketNumber      // what the last search found, for the next poll; nil: nothing to send
	searched   time.Time                            // when the last search ended

	lastTidy time.Time // zero: due, as at start and after a run
	cleaned  bool      // what an earlier process left is removed

	// Docker's state at this poll: while it is not fine the loop offers no
	// slot, does no Docker work and reports why (decision 2026-12-04-docker-watched).
	dockerOK  bool
	dockerWhy error // nil before the daemon's first check

	backoff   time.Duration // after a failed poll
	pollAfter time.Duration // the app's last poll_after
	standby   bool          // the last poll was refused with a 423 (decision 2026-12-05-one-active-runner)
	upgrade   string        // the 426 logged last
	moveWait  time.Duration // after a try to follow a moved workspace that failed
	moveAt    time.Time     // no next try before this
	// forge is the project's forge kind: config.json's, or the one taken
	// over from the app once; "": told from the repository's host.
	forge string

	// The team's slots share one hold, so a job that does not start is not
	// tried again at once in the next free slot; the manager's slots share
	// their own, so a manager run that does not start holds off no team run.
	teamHold, managerHold startHold

	waits        bool            // the last poll had a free slot but no room in the memory budget for its run
	full         map[string]bool // by provider: the last poll that offered a slot had no free place on it
	managerFirst bool            // a manager's slot is offered first at the next poll that has both free
	held         map[string]bool // by client: the last report had it usage_held (CLR-362)

	// heldModels are, by client, those of the last report (CLR-593).
	heldModels map[string][]cinderline.HeldModel

	connections []config.Connection // the last project block's (listed), config.json's before the first answer
	stored      []string            // the hand-over ids the last answer stored, for the next report
	handedOver  map[string]bool     // every hand-over id this process stored

	signIns       map[string]*pendingSignIn    // the pending sign-ins, by connection
	signInAnswers []cinderline.McpServerSignIn // how they stand, for the next report
	signInDone    chan signInFound
	signInCtx     context.Context // of the searches for a sign-in address: done once the loop ends
}

// startHold is a slot's wait after a run that did not start.
type startHold struct {
	wait       time.Duration
	since      time.Time               // when the run that did not start ended
	at         time.Time               // no job before this
	notStarted *cinderline.ReportError // reported until at
}

// Loop polls the app for the project every poll_after seconds and does
// what it answers, until ctx is done, or drain is closed and nothing is in
// flight any more, and for an update's drain Project.Restarted is closed too. A plain stop (ctx) cancels a run at once; drain takes no
// new job and lets the run in flight finish.
func (p *Project) Loop(ctx context.Context, c *cinderline.Client, drain <-chan struct{}) {
	n := p.Config.Parallel(p.MaxParallelRuns)
	// Room for the most slots a reload can give it, plus the managers'.
	l := &loop{p: p, c: c, ctx: ctx, drain: drain, running: make([]string, n), slots: n, runDone: make(chan ended, config.MaxParallel+maxManagers), forge: p.Config.Forge, upkeepDone: make(chan []cinderline.ReviewFact, 1), watchDone: make(chan []cinderline.MergeCheckFact, 1), searchDone: make(chan *cinderline.HighestTicketNumber, 1), review: defaultReviewAfter, pollAfter: defaultPollAfter, connections: p.Config.Connections, signInDone: make(chan signInFound)}
	var endSignIns context.CancelFunc
	l.signInCtx, endSignIns = context.WithCancel(ctx)
	defer endSignIns()
	defer p.renewing.Wait() // a renewal cut off before its answer is stored may end the sign-in
	timer := time.NewTimer(0)
	defer timer.Stop()
	detected := p.detected
	var placesFreed <-chan struct{} // nil without Turns: never
	if p.Turns != nil {
		placesFreed = p.Turns.placesFreed(p.Config.ID())
	}
	restarted := p.Restarted
	for {
		if l.draining && !l.teamBusy() && len(l.managerRefs()) == 0 && !l.upkeep && !l.watching && !l.searching && !l.swapping() && !(restarted != nil && l.restarting()) {
			return
		}
		select {
		case <-ctx.Done():
			for range len(l.teamRefs()) + len(l.managerRefs()) {
				<-l.runDone // the run sees ctx too and ends without a word
			}
			if l.upkeep {
				<-l.upkeepDone
			}
			if l.watching {
				<-l.watchDone
			}
			if l.searching {
				<-l.searchDone
			}
			for l.swapping() {
				l.foundSignIn(<-l.signInDone)
			}
			return
		case <-drain:
			l.draining, drain = true, nil
			p.Log.Info("draining", "project", p.Config.Key)
		case e := <-l.runDone:
			l.ended(e)
			timer.Reset(0) // the app may have the next job
			if placesFreed != nil {
				placesFreed = p.Turns.placesFreed(p.Config.ID()) // a place this run freed: this poll tells it already
			}
		case facts := <-l.upkeepDone:
			l.upkeep, l.upkeepRefs, l.facts, l.lastUpkeep = false, nil, facts, time.Now()
			p.setUpkeep(false)
			timer.Reset(0) // a job the pass held back need not wait for poll_after; its facts wait for review_after
		case facts := <-l.watchDone:
			l.watching, l.checked = false, append(l.checked, facts...) // for the next poll, which need not come sooner
		case l.highest = <-l.searchDone:
			l.searching, l.searched = false, time.Now() // for the next poll, which need not come sooner
		case f := <-l.signInDone:
			l.foundSignIn(f)
			timer.Reset(0) // an admin waits for it
		case <-restarted:
			restarted = nil
		case <-p.renewed:
			timer.Reset(0) // the new config's slots need not wait for poll_after
		case <-detected:
			detected = nil
			timer.Reset(0) // the first poll that can take a job
		case <-placesFreed:
			// A run of any project left a provider with a limit, or a turn
			// started or stopped waiting for one, or places this project's
			// poll missed were given back: the app hears it at once, not
			// after poll_after (CLR-253, CLR-254, CLR-508).
			placesFreed = p.Turns.placesFreed(p.Config.ID())
			timer.Reset(0)

		case <-timer.C:
			timer.Reset(l.poll())
		}
	}
}

// poll sends one poll and acts on the answer. It returns the wait until the next.
func (l *loop) poll() (wait time.Duration) {
	l.renew()
	p := l.p
	defer func() {
		if r := recover(); r != nil {
			wait = l.failed(fmt.Errorf("panic: %v\n%s", r, debug.Stack()))
		}
	}()
	l.c.Replay(l.ctx)
	l.dockerOK, l.dockerWhy = true, nil
	if p.Docker != nil {
		l.dockerOK, l.dockerWhy = p.Docker()
	}
	if !l.dockerOK {
		// A run that did not start while Docker was down failed for Docker,
		// which the report says instead, and its hold must not keep the
		// slots back once Docker is fine again.
		l.teamHold, l.managerHold = startHold{}, startHold{}
	}
	// The runs, an upkeep pass and tidying share the bare repository, which
	// the workspace locks, and work side by side, never on the same issue's
	// clone or session (decision 2026-11-24-housekeeping-next-to-runs): the
	// pass skips the issues in flight, a job for an issue in the pass waits,
	// and tidying, done here before a pass or run starts, skips both and
	// never overlaps a pass.
	idle := l.idle()
	managerIdle := l.managerIdle()
	// A project without a repository has no branches or pull requests to
	// upkeep; its folders are tidied as clones are, without git (decision
	// 2026-12-20-no-repository).
	repo := p.Config.HasRepository()
	review := repo && !l.upkeep && !l.draining && l.dockerOK && time.Since(l.lastUpkeep) >= l.review
	req := cinderline.PollRequest{Report: l.report(), Running: l.runningRefs(), Waiting: p.waitingRuns(), Diverged: p.divergedFacts(), HighestTicketNumber: l.highest}
	if l.slots > 1 {
		req.MaxParallel = l.slots // decision 2026-11-30-one-queue in the app repository
	}
	team, mgr := idle, managerIdle
	// A slot is offered only while its run fits next to the runs going, but
	// its memory is reserved only when a job starts in it: a poll that is
	// out holds none, so an idle project cannot shut out another's run
	// (decision 2026-12-09-memory-reserved-at-start, CLR-414).
	room := l.room(team || mgr)
	first := 0 // the manager slots offered before the team's
	if team && mgr && l.managerFirst && room > 0 {
		first, room = 1, room-1
	}
	var offered []int // the team slots offered
	for i, ref := range l.running[:l.slots] {
		if team && ref == "" && len(offered) < min(room, l.teamRoom()) {
			offered = append(offered, i)
		}
	}
	room -= len(offered)
	var managerOffered []int // the manager slots offered
	for i, ref := range l.managers {
		if mgr && ref == "" && len(managerOffered) < first+room {
			managerOffered = append(managerOffered, managerSlot-i)
		}
	}
	req.Idle, req.ManagerSlots, req.ManagerIdle = len(offered) > 0, len(managerOffered), len(managerOffered) > 0
	if team && mgr {
		// Both free: the slots take turns at going first, so where only one
		// run fits the team's offer does not shut out the managers' for good.
		l.managerFirst = !l.managerFirst
	}
	// The places on the limited providers are reserved for the poll, so no
	// other project's poll offers the same place; a job that names one
	// puts its run in play, and the rest are given back once the answer is
	// handled (decision 2026-11-25-provider-places in the app repository).
	if p.Turns != nil && (req.Idle || req.ManagerIdle) {
		req.ProviderPlaces = p.Turns.reserve(p.Config.ID(), p.Providers)
		l.logFull(req.ProviderPlaces)
	}
	defer func() {
		if req.ProviderPlaces != nil {
			p.Turns.unreserve(p.Config.ID())
		}
	}()
	var asked []string
	var stranded []workspace.Clone
	// Standing by or backing off, the poll likely fails again: no Docker work to list the clones each time.
	tidy := !l.upkeep && !l.draining && !l.standby && l.backoff == 0 && l.dockerOK && (l.lastTidy.IsZero() || time.Since(l.lastTidy) >= tidyEvery)
	if tidy {
		var ok bool
		if asked, stranded, ok = p.held(l.ctx); !ok {
			tidy = false
		}
		asked = slices.DeleteFunc(asked, l.holds)
		stranded = slices.DeleteFunc(stranded, func(c workspace.Clone) bool {
			// The agent chose the branch (CLR-204), so its clone's folder and its branch both count.
			return l.holds(path.Base(c.Dir)) || l.holds(strings.TrimPrefix(c.Branch, name.Name+"/"))
		})
		req.Held = asked
	}
	if review {
		req.Review = l.facts
		if req.Review == nil {
			req.Review = []cinderline.ReviewFact{}
		}
	}
	if repo && !l.draining {
		req.MergeChecks = l.checked
		if req.MergeChecks == nil {
			req.MergeChecks = []cinderline.MergeCheckFact{}
		}
		req.CancelMerges = l.unmerged
		if req.CancelMerges == nil {
			req.CancelMerges = []string{}
		}
	}

	ans, err := l.c.Poll(l.ctx, req)
	if cinderline.AnotherInstance(err) && l.ctx.Err() == nil {
		return l.standBy()
	}
	var moved *cinderline.MovedError
	if errors.As(err, &moved) && l.ctx.Err() == nil {
		return l.follow(moved.To)
	}
	if err != nil {
		l.dropRefused(err, req)
		return l.failed(err)
	}
	l.backoff, l.upgrade = 0, ""
	if l.standby {
		l.standby = false
		p.Log.Info("no longer standing by: this runner is the active one on the project's runner token", "project", p.Config.Key)
	}
	p.setStatus(func(s *localapi.ProjectStatus) {
		s.Connected, s.LastPoll, s.LastError, s.LastErrorAt, s.StandingBy, s.Locale = true, time.Now(), "", time.Time{}, "", ans.Locale
	})
	if l.dockerOK && !l.cleaned {
		// What an earlier process left, before the first run starts. Only
		// after an answered poll: an instance standing by may share Docker
		// with the active one, whose containers carry the same labels.
		// Only hygiene, so a failure only logs.
		if err := p.Env.Cleanup(l.ctx); err != nil && l.ctx.Err() == nil {
			p.Log.Warn("stale containers, networks and copies of repositories not removed", "project", p.Config.Key, "err", err)
		}
		l.cleaned = true
	}
	// A drain while the poll was out: the answer's job and pass are offers,
	// left so a run that starts after a reload has the new config (decision
	// 2026-12-09-reload-in-place). The loop logs the drain itself.
	select {
	case <-l.drain:
		l.draining = true
	default:
	}
	if ans.ReviewAfter > 0 {
		l.review = time.Duration(min(ans.ReviewAfter, int(maxPollAfter/time.Second))) * time.Second
	}
	proj := ans.Project
	l.stored, l.highest = nil, nil // delivered
	l.takeConnections(proj.McpServers, ans.McpServerCredentials)
	l.takeSignIns(proj.McpServers, ans.McpServerSignIns)
	if l.forge == "" && repo && slices.Contains(config.ForgeKinds, proj.Forge) {
		l.takeForge(proj.Forge)
	}
	// The runner's own forge, never the app's, and its own repository,
	// whatever the app names (decision 2026-12-08-runner-owns-repository).
	proj.Forge = l.forge

	for _, ref := range ans.Stop {
		p.stopTurn(ref)
	}
	if tidy {
		if len(asked) > 0 {
			p.tidy(l.ctx, proj, asked, ans.Held, stranded)
		}
		if p.tidySkills != nil {
			p.tidySkills(l.ctx)
		}
		p.tidyBundles()
		l.lastTidy = time.Now()
	}
	if review {
		l.facts = nil // delivered
		if len(ans.Review) > 0 && !l.draining {
			l.startUpkeep(proj, ans.Review)
		} else {
			l.lastUpkeep = time.Now()
		}
	}
	jobs := ans.Jobs
	if jobs == nil && ans.Job != nil && !l.teamBusy() {
		// An app before parallel runs answers with one job and runs one at a time.
		jobs = []cinderline.Job{*ans.Job}
	}
	managerJobs := ans.ManagerJobs
	if managerJobs == nil && ans.ManagerJob != nil && len(l.managerRefs()) == 0 {
		// An app that does not read manager_slots answers with one job and runs one at a time.
		managerJobs = []cinderline.Job{*ans.ManagerJob}
	}
	if !l.draining {
		l.startJobs(proj, jobs, offered, req.ProviderPlaces)
		l.startJobs(proj, managerJobs, managerOffered, req.ProviderPlaces)
	}

	if req.MergeChecks != nil {
		l.checked = nil // delivered
		if !l.draining {
			// A pass still in flight leaves the watched refs out: the app
			// lists each again after five minutes, answered or not.
			if len(ans.MergeWatches) > 0 && !l.watching {
				l.watching = true
				try := l.dockerOK // the trial is Docker work, reading the forge is not
				go func() { l.watchDone <- p.watchChecks(l.ctx, proj, ans.MergeWatches, try) }()
			}
			// shortcut: read here, after the jobs started, so the loop waits
			// on the forge for each ref; the app lists few, and only for about
			// a minute after a person asks. Move it off the loop if that bites.
			asked := slices.DeleteFunc(slices.Clone(ans.MergeChecks), func(ref string) bool { return slices.Contains(ans.MergeWatches, ref) })
			l.checked = p.mergeChecks(l.ctx, proj, asked)
		}
	}
	if req.CancelMerges != nil {
		l.unmerged = nil // delivered
		// Not next to an upkeep pass, this poll's included: one started from
		// an earlier answer may still ask for the merge after the cancel. The
		// app lists the refs again, and the pass's end polls at once.
		if !l.draining && !l.upkeep {
			l.unmerged = p.cancelMerges(l.ctx, proj, ans.CancelMerges)
		}
	}

	if q := ans.HighestTicketNumber; q != nil && repo && !l.searching && !l.draining && l.dockerOK && time.Since(l.searched) >= searchEvery {
		l.searching = true
		go func() { l.searchDone <- p.highestTicket(l.ctx, proj, *q) }()
	}

	l.pollAfter = defaultPollAfter
	if ans.PollAfter > 0 {
		l.pollAfter = time.Duration(min(ans.PollAfter, int(maxPollAfter/time.Second))) * time.Second
	}
	return waitFor(l.pollAfter)
}

// renew takes the project's newest version (Project.Renew) for the runs
// and passes that start from now on, and its team slots: more add free
// slots; fewer leave the runs in flight above them to end, and their slots
// are not filled again.
func (l *loop) renew() {
	l.p = l.p.Current()
	l.slots = l.p.Config.Parallel(l.p.MaxParallelRuns)
	for len(l.running) < l.slots {
		l.running = append(l.running, "")
	}
	for len(l.running) > l.slots && l.running[len(l.running)-1] == "" {
		l.running = l.running[:len(l.running)-1]
	}
}

// standBy is a poll refused with a 423: another instance of the runner is
// active on the project's runner token. Nothing starts, and the next poll
// waits the last poll_after, as the wait ends by itself once the other has
// been offline for two minutes, or about four in a quiet project (app
// decision 2026-12-24-quiet-projects-poll-slowly). It is shown and logged,
// once, but not reported: the app takes no report from this instance.
func (l *loop) standBy() time.Duration {
	p := l.p
	why := standingBy(p.Config.Label())
	if !l.standby {
		l.standby = true
		p.Log.Warn("standing by: "+why, "project", p.Config.Key)
	}
	l.backoff = 0
	p.setStatus(func(s *localapi.ProjectStatus) {
		s.Connected, s.LastError, s.LastErrorAt, s.StandingBy = false, "", time.Time{}, why
	})
	return waitFor(l.pollAfter)
}

// standingBy is why a project stands by, one text for both causes, which
// the app cannot tell apart either.
func standingBy(project string) string {
	return "another runner uses your runner token for this project, or this runner's previous process was stopped less than two minutes ago (about four in a project where nothing happened for a while). " +
		"This runner takes over by itself once the other has been offline for that long. " +
		"To move your runner here at once, create a new runner token on the project's Runners page in Cinderline and set it with `" + name.Name + " key set runner-token --project " + project + "`: that stops your other runner, not your colleagues' runners."
}

// failed shows a failed poll in the status and returns the wait before the
// next: an hour after a 426, else 1 second doubling to a minute.
func (l *loop) failed(err error) time.Duration {
	p := l.p
	if l.ctx.Err() != nil {
		return 0 // stopping
	}
	// The first line only: `status` shows one line per project, and a failed
	// poll's reason is on it; the whole error is in the log line below.
	p.setStatus(func(s *localapi.ProjectStatus) {
		s.Connected, s.LastError, s.LastErrorAt = false, firstLine(err.Error()), time.Now()
	})
	var up *cinderline.UpgradeRequiredError
	if errors.As(err, &up) {
		msg := fmt.Sprintf("%s needs runner ≥ %s; run `%s update` and then `%s run`", name.Name, up.MinimumRunnerVersion, name.Name, name.Name)
		if msg != l.upgrade {
			p.Log.Error(msg, "project", p.Config.Key)
			l.upgrade = msg
		}
		if p.UpgradeRequired != nil {
			p.UpgradeRequired()
		}
		p.setStatus(func(s *localapi.ProjectStatus) { s.LastError = msg })
		return waitFor(upgradeWait)
	}
	l.backoff = min(max(2*l.backoff, time.Second), maxBackoff)
	p.Log.Warn("poll failed", "project", p.Config.Key, "err", err, "retry_in", l.backoff)
	return waitFor(l.backoff)
}

// dropRefused drops the review and merge check facts and the highest ticket
// number of a poll the app refused with 422, so one it does not take cannot
// keep the project from every later poll (CLR-577). The app lists their
// issues, or asks for the number, again, so the next pass, check or search
// finds them again.
func (l *loop) dropRefused(err error, req cinderline.PollRequest) {
	var api *cinderline.APIError
	if !errors.As(err, &api) || api.StatusCode != http.StatusUnprocessableEntity {
		return
	}
	l.highest = nil // the app asks again
	var refs []string
	// Only what was in the poll: review facts that wait for review_after did not cause it.
	if len(req.Review) > 0 {
		l.facts = nil
		for _, f := range req.Review {
			refs = append(refs, f.Ref)
		}
	}
	if len(req.MergeChecks) > 0 {
		l.checked = nil
		for _, f := range req.MergeChecks {
			refs = append(refs, f.Ref)
		}
	}
	if len(refs) > 0 {
		l.p.Log.Warn("the app refused the poll, its review and merge check facts dropped", "project", l.p.Config.Key, "issues", refs)
	}
}

// report is the runner's report, whole.
func (l *loop) report() cinderline.Report {
	p := l.p
	p.mu.Lock()
	clients := append([]cinderline.ReportClient{}, p.clients...)
	for i, c := range clients {
		if l, ok := p.models[c.Name]; ok {
			clients[i].Models, clients[i].ModelsAge = l.ids, ageOf(l.at)
		}
	}
	refused := p.refused
	providers := []string{}
	openRouter := p.openRouter
	if openRouter {
		providers = append(providers, "openrouter")
	}
	p.mu.Unlock()
	var free []string
	for _, pr := range p.Providers {
		providers = append(providers, pr.Name)
		if pr.Free {
			free = append(free, pr.Name)
		}
	}
	l.hold(clients)
	var accesses []localapi.ClientAccesses
	for _, c := range clients {
		if c.Accesses != nil {
			a := localapi.ClientAccesses{Client: c.Name}
			if c.Accesses.Signin != nil {
				a.Signin = c.Accesses.Signin.State
			}
			if c.Accesses.Key != nil {
				a.Key = c.Accesses.Key.State
			}
			accesses = append(accesses, a)
		}
	}
	p.setStatus(func(s *localapi.ProjectStatus) { s.Accesses = accesses })
	errs := []cinderline.ReportError{}
	if !l.dockerOK && l.dockerWhy != nil {
		c := text.Of(l.dockerWhy)
		errs = append(errs, cinderline.ReportError{Kind: cinderline.KindDocker, Message: l.dockerWhy.Error(), MessageCode: c.Code, MessageValues: c.Values})
	}
	for _, h := range []startHold{l.teamHold, l.managerHold} {
		if h.notStarted != nil && time.Now().Before(h.at) {
			errs = append(errs, *h.notStarted)
		}
	}
	if p.Failures != nil {
		for _, c := range clients {
			// A CLI nobody uses here has nobody to tell (Willem, CL-1079 question 4).
			if c.State != "ready" && c.State != "usage_held" {
				continue
			}
			if f, ok := p.Failures.Repeated(c.Name); ok {
				errs = append(errs, updateError(c.Name, f))
			}
		}
	}
	// Per project: a provider's own policy reaches the app per step, as a refusal's reason strict (CLR-446).
	hosts := p.hostPolicy()
	r := cinderline.Report{RunnerVersion: l.c.Version(), Clients: clients, Environments: Environments, Errors: errs, RefusedConnections: refused, ModelProviders: providers, FreeProviders: free, ProviderModels: p.Models.Get(openRouter), StrictHosts: hosts.Policy == config.HostsStrict, HostPolicy: hosts.Policy}
	if p.Config.HasRepository() {
		// No error: config.json's repository is one forge.Kind reads.
		r.Forge, _ = forge.Kind(l.forge, p.Config.Repository)
	} else {
		r.Repository = new(bool) // false, and no forge (decision 2026-12-20-no-repository)
	}
	r.McpServers, r.McpServerCredentialsStored = l.served(), l.stored
	r.McpServerSignIns = append([]cinderline.McpServerSignIn{}, l.signInAnswers[:min(len(l.signInAnswers), cinderline.MaxMcpServers)]...) // never nil
	if p.Update != nil {
		u := p.Update()
		r.Update = &u
	}
	return r
}

// hold makes each ready client of clients usage_held while its
// subscription's window is at or over its limit, so the app offers no issue
// with an agent of that client and runs the others (decisions
// 2026-12-05-claude-usage-limits, option C, and
// 2026-12-08-codex-usage-limits), or while a turn hit the subscription's
// own limit (decision 2026-12-24-limit-hold); runs already going carry on. A client
// with accesses has its ready sign-in held back the same way, and its key
// never: its State stays the client's in the runner's own order, for an
// app that reads no accesses (decision 2026-12-14-key-and-sign-in-at-once).
// A model at its own weekly limit leaves the state as it is: the client and
// its sign-in each name their held models. It logs once when a client's hold
// starts and once when it ends, and when its held models change.
func (l *loop) hold(clients []cinderline.ReportClient) {
	p := l.p
	if l.held == nil {
		l.held, l.heldModels = map[string]bool{}, map[string][]cinderline.HeldModel{}
	}
	now := time.Now()
	heldOf := func(h Hold) *cinderline.ClientHeld {
		return &cinderline.ClientHeld{Window: h.Name, Utilization: min(int(math.Round(h.Utilization*100)), 100), Limit: h.Limit, ResetsAt: h.ResetsAt.UTC().Format(time.RFC3339)}
	}
	for name, s := range p.Subscriptions {
		i := slices.IndexFunc(clients, func(c cinderline.ReportClient) bool { return c.Name == name })
		var h Hold
		held := false
		var models []cinderline.HeldModel
		if account := p.accounts[name]; i >= 0 && clients[i].State == "ready" && account != "" {
			h, held = s.held(account, now)
			models = s.heldModels(account, now)
			clients[i].HeldModels = models
		}
		if held {
			clients[i].State, clients[i].Held = "usage_held", heldOf(h)
		}
		if account := p.accesses[name][cinderline.AccessSignin].account; i >= 0 && clients[i].Accesses != nil && clients[i].Accesses.Signin != nil && clients[i].Accesses.Signin.State == "ready" && account != "" {
			signin := cinderline.AccessState{State: "ready", HeldModels: s.heldModels(account, now)}
			if sh, ok := s.held(account, now); ok {
				signin.State, signin.Held = "usage_held", heldOf(sh)
				if !held {
					h, held = sh, true
				}
			}
			a := *clients[i].Accesses // a copy: the detection's is shared
			a.Signin = &signin
			clients[i].Accesses = &a
			if models == nil {
				models = signin.HeldModels
			}
		}
		switch {
		case held && !l.held[name]:
			p.Log.Info("no new runs of a client: a subscription window is at its limit", "project", p.Config.Key, "client", name, "window", h.Name, "utilization", heldOf(h).Utilization, "limit", h.Limit, "resets_at", h.ResetsAt)
		case !held && l.held[name]:
			p.Log.Info("runs of a client start again: no subscription window is at its limit", "project", p.Config.Key, "client", name)
		}
		l.held[name] = held
		if !slices.Equal(models, l.heldModels[name]) {
			p.Log.Info("the models held at their own weekly limit changed", "project", p.Config.Key, "client", name, "held", models)
		}
		l.heldModels[name] = models
	}
}

// runningRefs are the runs in flight and the runs whose report waits in the
// outbox, the team's first.
func (l *loop) runningRefs() []string {
	refs := append(l.teamRefs(), l.managerRefs()...)
	for _, ref := range l.c.Queued() {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// teamRefs are the team's runs in flight, by slot; never nil.
func (l *loop) teamRefs() []string { return refsIn(l.running) }

// managerRefs are the Project Manager's runs in flight, by slot; never nil.
func (l *loop) managerRefs() []string { return refsIn(l.managers[:]) }

// refsIn are the runs in slots that are not free, a slice of its own.
func refsIn(slots []string) []string {
	return slices.DeleteFunc(append([]string{}, slots...), func(ref string) bool { return ref == "" })
}

// teamRoom is how many more team runs may start: the slots less the runs
// in flight, which after a reload to fewer slots may be in slots above them.
// Below the slots one is free while there is room.
func (l *loop) teamRoom() int { return l.slots - len(l.teamRefs()) }

// restarting says the drain is for an update (Project.Restarted).
func (l *loop) restarting() bool { return l.p.Update != nil && l.p.Update().Restarting }

// teamBusy says a team run is in flight.
func (l *loop) teamBusy() bool { return len(l.teamRefs()) > 0 }

// holds says a run in any slot, or the upkeep pass in flight, works on ref.
func (l *loop) holds(ref string) bool {
	return ref != "" && (slices.Contains(l.managers[:], ref) || slices.Contains(l.running, ref) || slices.Contains(l.upkeepRefs, ref))
}

// idle says the runner can start a team run now: a team slot is free and
// client detection has a result, so the report names the clients.
func (l *loop) idle() bool {
	return l.teamRoom() > 0 && !l.draining && l.dockerOK && l.p.hasClients() && !time.Now().Before(l.teamHold.at)
}

// managerIdle says a Project Manager run can start now: one of its slots is
// free. The team's runs and an upkeep pass work in their own clones and do
// not block the manager's (CLR-194).
func (l *loop) managerIdle() bool {
	return len(l.managerRefs()) < maxManagers && !l.draining && l.dockerOK && l.p.hasClients() && !time.Now().Before(l.managerHold.at)
}

// room is how many of the project's runs fit in the memory budget now, for
// a poll with a free slot when free. Without a budget there is no limit. A
// poll with a free slot and no room waits for memory: it is logged once,
// when it starts to wait, and shown in the status until a poll has room or
// no free slot.
func (l *loop) room(free bool) int {
	p := l.p
	if p.Budget == nil {
		return math.MaxInt
	}
	memory := p.runMemory()
	room, err := 0, error(nil)
	if free {
		room, err = p.Budget.room(l.ctx, memory)
	}
	waits := free && room == 0
	if waits && !l.waits {
		size, reserved := p.Budget.Status()
		switch {
		case err != nil:
			p.Log.Warn("waits for memory: Docker's memory is not known", "project", p.Config.Key, "err", err)
		default:
			p.Log.Info("waits for memory", "project", p.Config.Key, "run", config.GiB(memory), "budget", config.GiB(size), "reserved", config.GiB(reserved))
		}
	}
	l.waits = waits
	p.setStatus(func(s *localapi.ProjectStatus) { s.RunMemory, s.WaitsForMemory = memory, waits })
	return room
}

// reserve holds the memory of the run of ref in the slot as its job starts,
// and says whether it fits: another slot may have taken the room since the
// poll, and then the job is left for a later poll.
func (l *loop) reserve(slot int, ref string) bool {
	p := l.p
	if p.Budget == nil {
		return true
	}
	ok, _ := p.Budget.reserve(l.ctx, p.slot(slot), p.runMemory())
	if !ok {
		p.Log.Info("job left for a later poll: another run took the memory since the poll", "project", p.Config.Key, "issue", ref, "manager", slot <= managerSlot)
	}
	return ok
}

// logFull logs a provider the poll reports without a free place, once
// each time it gets there.
func (l *loop) logFull(places []cinderline.ProviderPlace) {
	full := map[string]bool{}
	for _, pl := range places {
		if pl.Free > 0 {
			continue
		}
		full[pl.Provider] = true
		if !l.full[pl.Provider] {
			l.p.Log.Info("no free place on model provider: the app starts no run on it", "project", l.p.Config.Key, "provider", pl.Provider)
		}
	}
	l.full = full
}

// release frees the slot's memory in the budget.
func (p *Project) release(slot int) {
	if p.Budget != nil {
		p.Budget.release(p.slot(slot))
	}
}

// startJobs starts jobs in the free slots, in order. Those past the slots
// are offers left for a later poll.
func (l *loop) startJobs(proj cinderline.Project, jobs []cinderline.Job, free []int, places []cinderline.ProviderPlace) {
	for _, jb := range jobs {
		if len(free) == 0 {
			return
		}
		if l.holds(jb.Issue.Ref) {
			continue
		}
		if !l.reserve(free[0], jb.Issue.Ref) {
			return // every run takes the same memory: once one does not fit, none does
		}
		l.start(proj, jb, free[0], places)
		free = free[1:]
	}
}

// start runs the job in its slot, in its own goroutine. The ref is running
// at once, so no poll can miss it, and a job that names a provider of the
// poll's places is in play on it at once.
func (l *loop) start(proj cinderline.Project, jb cinderline.Job, slot int, places []cinderline.ProviderPlace) {
	ref, manager, began := jb.Issue.Ref, slot <= managerSlot, time.Now()
	if i := slices.IndexFunc(l.p.Providers, func(pr config.Provider) bool { return pr.Name == jb.Provider }); i >= 0 &&
		slices.ContainsFunc(places, func(pl cinderline.ProviderPlace) bool { return pl.Provider == jb.Provider }) {
		pr := l.p.Providers[i]
		p := l.p // the ask keeps the project version the run starts with
		run := p.slot(slot)
		home := ""
		if len(pr.Servers()) > 1 {
			home = p.ownServer(ref, pr) // the ticket returns to its own server (CLR-443)
		}
		s, why := p.Turns.enter(run, pr, home)
		logs := func(s config.Server, why string) {
			p.Log.Info("run gets a server", "project", p.Config.Key, "issue", ref, "provider", pr.Name, "server", s.BaseURL, "why", why)
		}
		if len(pr.Servers()) > 1 {
			// The server is asked once before the run's first turn, beside
			// the loop, so a server being asked delays no poll; the turn
			// waits for that ask (decision 2026-12-16-provider-servers).
			ch := p.Turns.beginAsk(run, pr)
			ctx := l.ctx
			go func() {
				defer p.Turns.askDone(run, pr, ch)
				s, why = p.askServer(ctx, ref, run, pr, s, why, ch)
				logs(s, why)
			}()
		} else {
			logs(s, why)
		}
	}
	n := slot + 1 // for the log, from 1 in each kind
	if manager {
		n = -slot
		l.managers[managerSlot-slot] = ref
		refs := l.managerRefs()
		l.p.setStatus(func(s *localapi.ProjectStatus) { s.Managers = refs })
	} else {
		l.running[slot] = ref
		refs := l.teamRefs()
		l.p.setStatus(func(s *localapi.ProjectStatus) { s.Issues = refs })
	}
	l.p.Log.Info("run started", "project", l.p.Config.Key, "issue", ref, "manager", manager, "slot", n)
	if b := l.p.Budget; b != nil {
		if size := b.Size(); l.p.runMemory() > size {
			l.p.Log.Warn("run needs more memory than the whole budget, so it runs alone", "project", l.p.Config.Key, "issue", ref, "run", config.GiB(l.p.runMemory()), "budget", config.GiB(size))
		}
	}
	p := l.p // the run keeps the version it starts with, also after a reload
	go func() {
		started, err := p.run(l.ctx, l.c, proj, jb, slot)
		l.runDone <- ended{ref: ref, slot: slot, began: began, started: started, err: err}
	}()
}

// ended records how a run ended. One that did not start holds off
// the next job, longer each time, and is reported while it does; one that
// starts after it ends that.
func (l *loop) ended(e ended) {
	p := l.p
	l.lastTidy = time.Time{}
	p.release(e.slot)
	if p.Turns != nil {
		p.Turns.leave(p.slot(e.slot), p.Providers) // wakes every project's loop when that frees a limited place
	}
	h := &l.teamHold
	if e.slot <= managerSlot {
		h = &l.managerHold
		l.managers[managerSlot-e.slot] = ""
		refs := l.managerRefs()
		p.setStatus(func(s *localapi.ProjectStatus) { s.Managers = refs })
	} else {
		l.running[e.slot] = ""
		refs := l.teamRefs()
		p.setStatus(func(s *localapi.ProjectStatus) { s.Issues = refs })
	}
	switch {
	case e.err != nil:
		h.wait = min(max(2*h.wait, minStartWait), maxStartWait)
		h.since = time.Now()
		h.at = h.since.Add(h.wait)
		msg := notStartedMessage(e.err)
		h.notStarted = &cinderline.ReportError{Kind: cinderline.KindNotStarted, Issue: e.ref, Message: msg, MessageCode: "not_started", MessageValues: map[string]any{"error": msg}}
		p.Log.Warn("run did not start", "project", p.Config.Key, "issue", e.ref, "err", e.err, "retry_in", h.wait)
	case e.started:
		if !e.began.Before(h.since) {
			// A run of another slot that began before the failure does not end its hold.
			*h = startHold{}
		}
		p.Log.Info("run ended", "project", p.Config.Key, "issue", e.ref)
	}
}

// startUpkeep runs one upkeep pass in its own goroutine, on the items no
// run works on; the others wait for a later pass.
func (l *loop) startUpkeep(proj cinderline.Project, items []cinderline.ReviewItem) {
	items = slices.DeleteFunc(slices.Clone(items), func(it cinderline.ReviewItem) bool { return l.holds(it.Ref) })
	l.upkeep, l.upkeepRefs = true, nil
	l.p.setUpkeep(true)
	for _, it := range items {
		l.upkeepRefs = append(l.upkeepRefs, it.Ref)
	}
	p := l.p
	go func() { l.upkeepDone <- p.upkeep(l.ctx, proj, items) }()
}

// highestTicket answers the question the app asks after a restore: the
// highest ticket number in the repository, in branch names and commit titles
// (decision 2026-12-31-highest-ticket-number). It is nil when the search
// failed; the app asks again.
func (p *Project) highestTicket(ctx context.Context, proj cinderline.Project, q cinderline.HighestTicketQuestion) *cinderline.HighestTicketNumber {
	var base string
	var n int64
	fg, err := p.Forge(proj.Forge)
	if err == nil {
		base, err = baseBranch(ctx, proj, fg)
	}
	if err == nil {
		n, err = p.Workspace.HighestTicket(ctx, base, q.Keys)
	}
	if err != nil {
		if ctx.Err() == nil {
			p.Log.Warn("highest ticket number not found", "project", p.Config.Key, "err", err, "retry_in", searchEvery)
		}
		return nil
	}
	p.Log.Info("highest ticket number searched after a restore", "project", p.Config.Key, "number", n)
	if n == 0 {
		return &cinderline.HighestTicketNumber{ID: q.ID} // none
	}
	return &cinderline.HighestTicketNumber{ID: q.ID, Number: &n}
}

// takeForge makes kind, the forge the app names, the project's own forge,
// in config.json too, once: the app stops naming it (decision
// 2026-12-08-runner-owns-repository). A failed save only logs; the next
// process takes it over again while the app still names it.
func (l *loop) takeForge(kind string) {
	l.forge = kind
	if l.p.TakeForge == nil {
		return
	}
	if err := l.p.TakeForge(kind); err != nil {
		l.p.Log.Warn("forge Cinderline names not saved in config.json", "project", l.p.Config.Key, "forge", kind, "err", err)
		return
	}
	l.p.Log.Info("forge Cinderline names saved in config.json", "project", l.p.Config.Key, "forge", kind)
}

// notStartedMessage is the report's message for a run that did not start:
// the error's first line, with a failed command's argv shortened to what it
// ran, and the end of the lines after it, where git's or docker's own reason
// is (CLR-219). It is redacted before it is cut, so a cut can't leave part of
// a secret, and fits the contract's limit; the log keeps the whole error.
func notStartedMessage(err error) string { return errorText(err, cinderline.MaxErrorMessage) }

// errorText is notStartedMessage's text of err, of at most limit characters.
func errorText(err error, limit int) string {
	msg := err.Error()
	var ce *workspace.CommandError
	if errors.As(err, &ce) {
		msg = strings.Replace(msg, strings.Join(ce.Argv, " "), ce.Command(), 1)
	}
	head, rest, _ := strings.Cut(strings.TrimSpace(redact.String(msg)), "\n")
	h := []rune(head)
	if rest == "" {
		return string(h[:min(len(h), limit)])
	}
	h = h[:min(len(h), limit/2)]
	r := []rune(rest)
	if room := limit - len(h) - 1; len(r) > room {
		r = append([]rune("…"), r[len(r)-room+1:]...)
	}
	return string(h) + "\n" + string(r)
}

// addresses are an IP address with its port, or two as "a->b", as Go and
// docker name them in a network error.
var addresses = func() *regexp.Regexp {
	const one = `(?:[0-9]{1,3}(?:\.[0-9]{1,3}){3}|\[[0-9A-Za-z:.%]+\]):[0-9]+`
	return regexp.MustCompile(`(?: on)? ` + one + `(?:->` + one + `)?`)
}()

// updateError is the report's error for client, whose updates keep failing
// as f says (decision 2026-12-22-cli-updates-per-vendor). f's error loses its
// addresses: a local port or a vendor's next address would make it another
// text at each update, and the app reload its pages.
func updateError(client string, f tools.Failure) cinderline.ReportError {
	why := ""
	if f.Err != nil {
		// Room for the sentence around it: over the limit the code would not go.
		why = addresses.ReplaceAllString(errorText(f.Err, cinderline.MaxErrorMessage-300), "")
	}
	stays := "stays at " + f.Live
	if f.Live == "" {
		stays = "has no version of it yet"
	}
	var code, msg string
	switch {
	case f.Version == "":
		code, msg = "cli_release_unread", fmt.Sprintf("The runner could not read %s's latest release, so it %s: %s", client, stays, why)
	case f.Err == nil:
		code, msg = "cli_release_failed_check", fmt.Sprintf("%s %s failed the runner's check, so the runner %s", client, f.Version, stays)
	default:
		code, msg = "cli_release_unchecked", fmt.Sprintf("The runner could not check %s %s, so it %s: %s", client, f.Version, stays, why)
	}
	values := text.Values{"client": client, "version": f.Version, "live": f.Live, "error": why}
	return cinderline.ReportError{Kind: cinderline.KindCLIUpdate, Message: msg, MessageCode: code, MessageValues: values}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
