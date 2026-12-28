package run

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// sleep waits d or until ctx is done; a variable so tests need not wait.
var sleep = forge.Sleep

// nextWaits are the waits between the tries of a next call the app did not answer.
var nextWaits = []time.Duration{2 * time.Second, 8 * time.Second}

// errStopped is the cause of a turn the poll's stop ended.
var errStopped = errors.New("stopped by Cinderline")

// removeLimit bounds all that a run removes at its end, so a stop ends also
// while Docker hangs (CLR-581); it comes on top of the turn's own cleanup, so
// it is shorter. A variable so tests need not wait.
var removeLimit = 30 * time.Second

// job is a run's fixed facts for its steps.
type job struct {
	ref, title, body string // the issue's; body is untrusted
	slot             string // the run's slot, as the budget and the provider places name it (Project.slot)
	branch, base     string
	ciAllowed        string // the job's ci_files_allowed, for every push of the run
	start            string // the commit a push_only publish compares with: the job's start_commit, else the one this run created the branch from (app decision 2026-12-13-agent-comparisons)
	isolate          bool   // the job's isolate_branches: the clone holds no other branch and its containers get no repo volume (decision 2026-12-15-comparison-entries point 7)
	ownState         bool   // its turns' client state is in the issue's own folder: an entry's or a judge's, or of a session that is there (decision 2026-12-22-own-client-state)
	dir              string
	team             cinderline.Team // the lead first
	check            string          // the project's check command at the run's start; a check step's own wins
	idle             time.Duration   // the project's idle limit for a turn
	mergeWait        time.Duration   // the project's wait for a merge the publish step asked for
	fg               forge.Forge
	ws               cinderline.RunWorkspace
	skills           []client.SkillMount // the skill packages loaded, for the turns of each agent that gets them (agentSkills)
	library          string              // the host folder of the library skills written, for every turn; "": none
	librarySkills    []string            // the names of the library skills in library
	tools            *tools.Mount        // the tools mount from the run's prepare, for every turn; nil: the CLI's
	// compose is the compose file from the run's prepare, for every turn and
	// check, so settings changed meanwhile wait for the next run (CLR-525);
	// nil: the default environment.
	compose *environment.Compose
	// connections are the connections loaded for the run, with their
	// credentials, for the gateway of every agent turn, never the check (CLR-479).
	connections []environment.Connection
	// manager is a run in a Project Manager slot: it reads a fresh clone
	// of the base, never commits or pushes, and refuses a check, publish or
	// resolve step (CLR-194).
	manager bool
	// transcript is the run's transcript and tstep its step in flight, for
	// the code that does the step to write to; nil writes nothing.
	transcript *transcript.Run
	tstep      *transcript.Step
	// hosts is the host policy of the step in flight (hostPolicy).
	hosts config.HostLevel
	// clock times the step in flight, for its report; the code that does
	// the step times its parts on it.
	clock stepClock
}

func (j *job) isTeam() bool { return len(j.team.Agents) > 1 }

// session is a client session the run can resume: an agent's on an issue,
// with its usage total so far for a client that reports one (Codex); nil:
// none yet. A session belongs to its client, cl; model is its last turn's.
type session struct {
	issue, agent, id, origin string
	cl, model                string
	total                    *client.Usage
}

// continued records a turn that continued the session as id, with the
// session's usage total if the turn reported one. A new id is a new session,
// whose total starts at zero.
func (s *session) continued(id string, total *client.Usage) {
	if id != s.id {
		s.total = nil
	}
	s.id, s.origin = id, "turn"
	if total != nil {
		s.total = total
	}
}

// held is what a run holds between its steps, in memory only: on the run's
// issue the lead's session and one per other agent that had a turn there
// (CLR-430), the last turn's on a sub-issue, and each issue's last report
// and agent, for a check.
type held struct {
	lead    session
	others  []session // in the order of their first turn
	sub     session
	reports map[string]string
	agents  map[string]string
	// servers are the servers of the issue's turns so far, by provider
	// (CLR-443): the issue returns to them, kept in its note.
	servers map[string]string
}

// all are the sessions the run may hold, the lead's first.
func (h *held) all() []*session {
	out := []*session{&h.lead}
	for i := range h.others {
		out = append(out, &h.others[i])
	}
	return append(out, &h.sub)
}

// sessions are the sessions for next, the lead's first.
func (h *held) sessions() []cinderline.Session {
	out := []cinderline.Session{}
	for _, s := range h.all() {
		if s.id != "" {
			out = append(out, cinderline.Session{Issue: s.issue, Agent: s.agent, Origin: s.origin})
		}
	}
	return out
}

// session is the session the run holds for agent on issue; its id is "": none.
func (h *held) session(issue, agent string) session {
	for _, s := range h.all() {
		if s.issue == issue && s.agent == agent {
			return *s
		}
	}
	return session{}
}

// kept reports whether the run holds a session on its issue, for its note.
func (h *held) kept() bool { return h.lead.id != "" || len(h.others) > 0 }

// own is agent's session on the run's issue, added when it has none.
func (h *held) own(agent string) *session {
	if agent == h.lead.agent {
		return &h.lead
	}
	for i := range h.others {
		if h.others[i].agent == agent {
			return &h.others[i]
		}
	}
	h.others = append(h.others, session{issue: h.lead.issue, agent: agent})
	return &h.others[len(h.others)-1]
}

// turned records a turn of agent on issue that ended in session id, with the
// session's usage total if the client reports one. A turn on the run's issue
// ends the hold of the sub-issue's session; one without a session changes
// none on the run's issue.
func (h *held) turned(issue, agent, id, report string, total *client.Usage) {
	switch {
	case issue == h.lead.issue:
		h.sub = session{}
		if id != "" {
			h.own(agent).continued(id, total)
		}
	case id != "":
		if h.sub.issue != issue || h.sub.agent != agent {
			h.sub = session{issue: issue, agent: agent}
		}
		h.sub.continued(id, total)
	default:
		h.sub = session{}
	}
	h.agents[issue] = agent
	if report != "" {
		h.reports[issue] = report
	}
}

// ranOn records that session id, if the run holds it, last ran on client cl
// and model. "": a turn that left no session, which changes none.
func (h *held) ranOn(id, cl, model string) {
	for _, s := range h.all() {
		if id != "" && s.id == id {
			s.cl, s.model = cl, model
		}
	}
}

// server records that the issue's turn last ran on provider's server at
// url, for the note: the issue's next run returns to it (CLR-443).
func (h *held) server(provider, url string) {
	if h.servers == nil {
		h.servers = map[string]string{}
	}
	h.servers[provider] = url
}

// malformed is a step the runner cannot do: it ends the run with an unasked stop.
func malformed(c *cinderline.Client, kind, why string) error {
	return fmt.Errorf("runner %s cannot do the %q step Cinderline asked for: %s; update the runner", c.Version(), kind, why)
}

// run claims, prepares and does one job in the slot, following next until
// done. It claims the job before it prepares, with a first call that only
// claims (CL-805), and reports the prepare to the app: a prepare that drops
// the job gives it back, one that failed ends the run. It reports started
// false when the run did not start: nothing was claimed, or the job was given
// back; err then says why, or is nil when the app took the job back (a 409
// or a 423 on the claim) or the run gave it back. Its transcript begins with
// the job taken, its first step the prepare (CLR-445).
func (p *Project) run(ctx context.Context, c *cinderline.Client, proj cinderline.Project, jb cinderline.Job, slot int) (started bool, err error) {
	began := now() // the job is taken; its prepare may wait behind another slot's
	ref := jb.Issue.Ref
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	var tr *transcript.Run
	if p.Transcripts != nil {
		tr = p.Transcripts.Begin(p.Config.ID(), ref, began)
		if p.DiscardTranscripts {
			defer tr.Discard() // after steps, whose last step has ended
		}
	}
	prep := tr.Step("prepare", transcript.Start{Manager: slot <= managerSlot})
	defer func() {
		if r := recover(); r != nil {
			log.Error("panic", "stack", string(debug.Stack()))
			prep.End("failed", fmt.Sprintf("panic: %v", r)) // nothing once it ended
			if !started {
				err = fmt.Errorf("panic: %v", r)
			}
		}
	}()
	fg, base, err := p.checkJob(ctx, proj, jb)
	if err != nil {
		prep.End(stepEnd(ctx, nil, err))
		return false, err
	}
	state, err := p.claim(ctx, c, ref, base)
	var taken *cinderline.ConflictError
	switch {
	case ctx.Err() != nil:
		prep.End("stopped", "")
		return false, nil
	case errors.As(err, &taken) || cinderline.AnotherInstance(err):
		// A 423: another instance of the runner is active on the token (decision 2026-12-05-one-active-runner).
		log.Info("job taken back, dropped", "err", err)
		prep.End("not_started", err.Error())
		return false, nil
	case err != nil:
		prep.End("failed", err.Error())
		return false, err // not claimed, or claimed with an answer the runner cannot follow
	}
	started = true // claimed: the app follows the run from here
	req := cinderline.NextRequest{ID: rand.Text(), State: &state, Sessions: []cinderline.Session{},
		Last: &cinderline.LastStep{Step: "prepare", Issue: ref, Outcome: "prepared"}}
	var j *job
	defer func() { // also after a plain stop or a failed prepare
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeLimit)
		defer cancel()
		// A manager run never commits or pushes: its clone is only read.
		if j != nil && j.manager {
			p.removeClone(clean, j)
		}
		if p.removeExtras != nil && (len(p.Config.ExtraRepositories) > 0 || len(proj.LinkedProjects) > 0) {
			if err := p.removeExtras(clean, ref); err != nil {
				log.Warn("the run's extra and linked repositories not removed; the runner's next start does", "err", err)
			}
		}
	}()
	j, cf, h, err := p.prepareRun(ctx, c, proj, jb, slot, fg, base, prep.Out)
	if err != nil {
		req.Workspace = runWorkspace(p.issueBranch(ref), base, nil, nil, nil, nil)
		req.Workspace.SetupSeconds = ptr(seconds(now().Sub(began)))
		return p.notPrepared(ctx, c, ref, jb, req, prep, err)
	}
	j.library, j.librarySkills, j.ws.LibrarySkills = p.writeLibrarySkills(ctx, c, j.ref, jb.LibrarySkills, j.skills)
	defer p.dropLibrarySkills(j.ref)
	// Every agent turn gets them, so the strictest agent's host policy decides, as for skills (CLR-446).
	j.connections, j.ws.McpServers = p.runConnections(ref, jb.McpServers, proj.McpServers, p.hostPolicy(jb.Team.Agents...))
	j.ws.SetupSeconds = ptr(seconds(now().Sub(began)))
	prep.End("ok", "")
	j.transcript = tr
	req.Workspace = j.ws
	if cf != nil {
		req.Last = &cf.last // the merge's conflict instead of the prepare
	}
	return p.steps(ctx, c, j, cf, h, req)
}

// claim sends the run's first call, which only claims the job (CL-805), and
// returns the state of its prepare answer.
func (p *Project) claim(ctx context.Context, c *cinderline.Client, ref, base string) (string, error) {
	ws := runWorkspace(p.issueBranch(ref), base, nil, nil, nil, nil)
	ws.Prepared = ptr(false)
	ans, err := p.next(ctx, c, ref, cinderline.NextRequest{ID: rand.Text(), Sessions: []cinderline.Session{}, Workspace: ws})
	if err == nil && ans.Step.Kind != "prepare" {
		err = malformed(c, ans.Step.Kind, "the claim's answer is prepare")
	}
	return ans.State, err
}

// notPrepared reports a prepare that ended in err: a job the run gives back,
// for too little memory or a diverged branch without a person's choice for
// its forge commit, or a failure, which the app blocks the issue with. The
// app answers done; the run held no session yet, so none changes.
func (p *Project) notPrepared(ctx context.Context, c *cinderline.Client, ref string, jb cinderline.Job, req cinderline.NextRequest, prep *transcript.Step, err error) (started bool, _ error) {
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	d := (*workspace.DivergedError)(nil)
	switch {
	case ctx.Err() != nil:
		prep.End("stopped", "")
		return true, nil // a plain stop: the app blocks the issue after the restart
	case errors.Is(err, errNoMemory):
		// The next poll offers no slot it does not fit.
		log.Info("job given back: the base's compose file makes the run larger than the memory left", "err", err)
		req.Last.Outcome = "no_memory"
	case errors.As(err, &d) && (jb.DivergedChoice == nil || jb.DivergedChoice.Forge != d.Forge):
		// The next poll reports the fact; the app offers the issue no job
		// until a person chose for this forge commit. A choice refused on
		// the same forge commit fails the run instead.
		log.Info("job given back: its branch diverged from the forge's", "err", err)
		req.Last.Outcome = "diverged"
	default:
		log.Error("run not prepared", "err", err)
		req.Last.Outcome, started = "failed", true
		setError(req.Last, err)
		req.Last.Error = ptr(notStartedMessage(err)) // a command's argv shortened, as the poll's not_started had it (CLR-219)
	}
	if started {
		prep.End("failed", err.Error())
	} else {
		prep.End("not_started", err.Error())
	}
	ans, nerr := p.next(ctx, c, ref, req)
	switch {
	case cinderline.Undelivered(nerr):
		log.Warn("prepare's report not delivered, queued", "err", nerr)
		c.Queue(ref, req)
	case nerr != nil:
		log.Error("next refused the prepare's report", "err", nerr)
	case ans.Step.Kind != "done":
		log.Warn("run ended after its prepare", "kind", ans.Step.Kind)
	}
	return started, nil
}

// steps asks next at every step boundary and does the step it gets, until
// done. It holds no policy: it sends facts and echoes state.
func (p *Project) steps(ctx context.Context, c *cinderline.Client, j *job, cf *conflict, h *held, req cinderline.NextRequest) (started bool, err error) {
	log := p.Log.With("project", p.Config.Key, "issue", j.ref)
	pending := cf    // the reported conflict a resolve step may still get
	failing := false // the last request was the runner's own stop
	for first := true; ; first = false {
		req.ID = rand.Text()
		req.Sessions = h.sessions()
		ans, err := p.next(ctx, c, j.ref, req)
		switch {
		case ctx.Err() != nil:
			return true, nil // a plain stop: the app blocks the issue after the restart
		case err == nil:
		case first:
			// No turn ran yet, so the sessions are kept as they were and nothing is pushed.
			log.Warn("the prepare's report not delivered, run ended", "err", err)
			p.keepResumed(j, h)
			if cinderline.Undelivered(err) {
				c.Queue(j.ref, req)
			}
			return true, nil
		case cinderline.Undelivered(err):
			log.Warn("next step not reached, run paused and its report queued", "err", err)
			p.pause(ctx, j, h)
			c.Queue(j.ref, req)
			return true, nil
		default:
			log.Error("next refused the report, run paused", "err", err)
			p.pause(ctx, j, h)
			return true, nil
		}
		req.State, req.Last = &ans.State, nil
		req.Workspace.SetupSeconds, req.Workspace.Start = nil, nil // the first request's only
		step := ans.Step
		log.Info("step", "kind", step.Kind, "reason", step.Reason)

		if step.Kind == "done" && (step.Session == "paused" || step.Session == "kept") {
			if first {
				p.keepResumed(j, h) // the answer to the prepare, such as a person moved the issue: no turn ran
			} else {
				p.keepSessions(j, h, step.Session)
			}
			return true, nil
		}
		if failing && step.Kind != "stop" {
			log.Warn("run ended after the runner's own stop", "kind", step.Kind)
			p.keepSessions(j, h, "paused")
			return true, nil
		}
		last, err := p.step(ctx, c, j, h, step, &pending)
		if ctx.Err() != nil {
			return true, nil
		}
		if err != nil {
			log.Error("run stopped by the runner", "err", err)
			stop := p.stop(ctx, j, false)
			setError(&stop, err)
			// The whole step the app asked for, the failed one included.
			stop.Time = &cinderline.StepTime{Seconds: seconds(now().Sub(j.clock.start))}
			last, failing = &stop, true
		}
		req.Last = last
		if j.isTeam() && h.kept() {
			// After every step, so a restart during the sub-issues resumes the orchestrator.
			p.saveNote(j.ref, p.note(j, h, "paused"))
		}
	}
}

// step does one step and returns its facts. An error, a panic too, is the
// runner's own failure, as is a step it does not know.
func (p *Project) step(ctx context.Context, c *cinderline.Client, j *job, h *held, step cinderline.Step, pending **conflict) (last *cinderline.LastStep, err error) {
	// The clock and the transcript take the step at the same points, so the
	// runner's page and Cinderline agree.
	j.clock = stepClock{start: now()}
	j.hosts = p.hostPolicy()
	if a, ok := entry(j, step); ok && (step.Kind == "run" || step.Kind == "resolve") {
		j.hosts = p.hostPolicy(a)
	}
	j.tstep = j.transcript.Step(step.Kind, stepStart(j, step))
	defer func() { // after the recovery below, which sets err
		took := j.clock.time()
		if last != nil {
			last.Time = took
		}
		outcome, errText := stepEnd(ctx, last, err)
		more := []any{"time", took} // the report's own numbers, for the debug MCP server (CLR-359)
		if last != nil && last.Usage != nil && last.Usage.ServedModel != nil {
			more = append(more, "served_model", *last.Usage.ServedModel)
		}
		j.tstep.End(outcome, errText, more...)
	}()
	defer func() {
		if r := recover(); r != nil {
			p.Log.Error("panic", "project", p.Config.Key, "issue", j.ref, "stack", string(debug.Stack()))
			last, err = nil, fmt.Errorf("panic: %v", r)
		}
	}()
	cf := *pending
	*pending = nil
	if j.manager && step.Kind != "run" && step.Kind != "stop" {
		return nil, malformed(c, step.Kind, "a Project Manager run is never checked, published or merged")
	}
	if !p.Config.HasRepository() && step.Kind != "run" && step.Kind != "stop" {
		return nil, malformed(c, step.Kind, "a project without a repository is never checked, published or merged")
	}
	if step.Kind == "run" || step.Kind == "resolve" || step.Kind == "check" {
		p.takeRefused(j.ref, nil, false) // what an earlier step left is not this one's
		p.takeOpened(j.ref)
		defer func() {
			if last != nil {
				last.Refused = p.takeRefused(j.ref, step.AllowHosts, j.hosts.Policy == config.HostsStrict)
				for _, r := range last.Refused {
					j.tstep.Refused(r.Host, r.Reason, deref(r.Method), deref(r.URL))
				}
			}
			opened := p.takeOpened(j.ref)
			for _, h := range opened {
				j.tstep.Opened(h)
			}
			if last != nil {
				last.Opened = opened
			}
		}()
	}
	switch step.Kind {
	case "run":
		return p.runStep(ctx, c, j, h, step)
	case "resolve":
		if cf == nil {
			return nil, malformed(c, step.Kind, "no conflict was reported")
		}
		last, err = p.resolveStep(ctx, c, j, h, step, cf)
		if err == nil && last.Outcome != "finished" {
			*pending = cf // the agent's next lineup entry may get it too (CL-766)
		}
		return last, err
	case "check":
		return p.checkStep(ctx, c, j, h, step)
	case "publish":
		return p.publishStep(ctx, j, step, pending)
	case "stop":
		last := p.stop(ctx, j, false)
		return &last, nil
	}
	return nil, malformed(c, step.Kind, "unknown kind or session "+step.Session)
}

// stepStart is what a step's transcript starts with: for a turn, the agent
// the step names with its client and model on the team.
func stepStart(j *job, step cinderline.Step) transcript.Start {
	st := transcript.Start{Manager: j.manager}
	if step.Kind == "run" || step.Kind == "resolve" || step.Kind == "check" {
		st.HostPolicy = j.hosts.String()
	}
	if step.Kind == "run" || step.Kind == "resolve" {
		st.Agent = step.Agent
		if a, ok := entry(j, step); ok {
			st.Client, st.Model = a.Client, deref(a.Model)
		}
	}
	return st
}

// entry is the agent a run or resolve step names, on the lineup entry the
// step carries, or as the job's team names it when it carries none (CL-766);
// ok false: the agent is not on the team.
func entry(j *job, step cinderline.Step) (a cinderline.TeamAgent, ok bool) {
	i := slices.IndexFunc(j.team.Agents, func(a cinderline.TeamAgent) bool { return a.Name == step.Agent })
	if i < 0 {
		return a, false
	}
	a = j.team.Agents[i]
	if step.Client != "" {
		a.Client, a.Model, a.Effort = step.Client, step.Model, step.Effort
	}
	return a, true
}

// stepEnd is a step's transcript outcome: stopped when the poll's stop
// ended its turn or check or the run's ctx ended, ok with its facts and no
// error, else failed with the error.
func stepEnd(ctx context.Context, last *cinderline.LastStep, err error) (outcome, errText string) {
	switch {
	case ctx.Err() != nil || last != nil && last.Outcome == "stopped":
		return "stopped", ""
	case err == nil && last != nil:
		return "ok", ""
	case err == nil:
		return "failed", ""
	}
	return "failed", err.Error()
}

// next asks the app for the next step, again after nextWaits while it does not answer.
func (p *Project) next(ctx context.Context, c *cinderline.Client, ref string, req cinderline.NextRequest) (cinderline.NextAnswer, error) {
	for i := 0; ; i++ {
		ans, err := c.Next(ctx, ref, req)
		if err == nil || i == len(nextWaits) || !cinderline.Unavailable(err) {
			return ans, err
		}
		if err := sleep(ctx, nextWaits[i]); err != nil {
			return ans, err
		}
	}
}

// note is the note of the sessions the run holds on its issue.
func (p *Project) note(j *job, h *held, origin string) Note {
	n := Note{Dir: j.dir, Session: h.lead.id, Total: h.lead.total, Client: cmp.Or(h.lead.cl, j.team.Agents[0].Client), Model: h.lead.model, Origin: origin, Manager: j.manager, OwnState: j.ownState, Servers: h.servers}
	for _, s := range h.others {
		n.Others = append(n.Others, NoteSession{Agent: s.agent, Session: s.id, Client: s.cl, Model: s.model, Total: s.total})
	}
	return n
}

// keepSessions keeps the sessions the run holds on its issue under origin,
// or drops the note when there are none.
func (p *Project) keepSessions(j *job, h *held, origin string) {
	if !h.kept() || j.dir == "" {
		p.dropNote(j.ref)
		return
	}
	p.saveNote(j.ref, p.note(j, h, origin))
}

// keepResumed puts back the note of a run that did not start.
func (p *Project) keepResumed(j *job, h *held) {
	if h.kept() {
		p.saveNote(j.ref, p.note(j, h, h.lead.origin))
	}
}

// pause ends a run the app does not follow: the work is pushed, unless its
// pull request is merged, and the sessions on the run's issue kept as paused.
func (p *Project) pause(ctx context.Context, j *job, h *held) {
	if s := p.stop(ctx, j, true); s.Outcome != "pushed" && s.Error != nil { // nothing to push is no failure
		p.Log.Warn("work not pushed", "project", p.Config.Key, "issue", j.ref, "err", deref(s.Error))
	}
	p.keepSessions(j, h, "paused")
}

// stop commits and pushes what the clone holds. A secret the runner knows
// in its commits is the outcome secret, CI files no person allowed the
// outcome ci_files: nothing is pushed and the clone stays as it is. A manager run's clone is read-only: it is neither
// committed nor pushed, and the stop reports not_pushed (CLR-194), as does
// a run of a project without a repository, whose folder is no clone
// (decision 2026-12-20-no-repository). With skipMerged, a pause's, work
// whose pull request is merged is not pushed, as that makes the branch the
// forge deleted again (CLR-603). A stop the app hears of has no outcome for
// that: its note says the work is on the branch or waits in the clone.
func (p *Project) stop(ctx context.Context, j *job, skipMerged bool) cinderline.LastStep {
	last := cinderline.LastStep{Step: "stop", Issue: j.ref}
	if j.manager || !p.Config.HasRepository() {
		last.Outcome = "not_pushed" // not even what its agent changed
		return last
	}
	var found []workspace.Secret
	_, err := p.Workspace.Commit(ctx, j.dir, leadAuthor(j.team), j.ref+": "+j.title)
	if err == nil && skipMerged { // after the commit, so work since the merge is still pushed
		if url, head := p.mergedPullRequest(ctx, j); url != "" {
			p.Log.Info("pull request merged already, nothing to push", "project", p.Config.Key, "issue", j.ref, "pull_request", url)
			last.Outcome, last.Commit = "not_pushed", &head
			return last
		}
	}
	if err == nil {
		found, err = p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed)
	}
	if head, herr := p.Workspace.Head(ctx, j.dir); herr == nil {
		last.Commit = &head
	}
	last.Outcome, last.Secrets = "pushed", stepSecrets(found)
	var ci *workspace.CIFilesError
	switch {
	case errors.Is(err, workspace.ErrSecret):
		last.Outcome = "secret"
		setError(&last, err)
	case errors.As(err, &ci):
		last.Outcome, last.Commit, last.CIFiles = "ci_files", &ci.Commit, ci.Paths
		setError(&last, err)
	case err != nil:
		last.Outcome = "not_pushed"
		setError(&last, err)
	}
	return last
}

// setError sets last's error to err's text, with its code and values
// (text.Of): the app makes the sentence from those, the text is its fallback.
func setError(last *cinderline.LastStep, err error) {
	c := text.Of(err)
	last.Error, last.ErrorCode, last.ErrorValues = ptr(err.Error()), c.Code, c.Values
}

// stepSecrets is what the push scan found, for a step's report.
func stepSecrets(found []workspace.Secret) []cinderline.StepSecret {
	var out []cinderline.StepSecret
	for _, f := range found {
		s := cinderline.StepSecret{Kind: f.Kind, Commit: f.Commit, Known: f.Known}
		if f.Path != "" {
			s.Path = &f.Path
		}
		out = append(out, s)
	}
	return out
}

// subRef is what follows the parent's ref in a sub-issue's.
var subRef = regexp.MustCompile(`^(\.[0-9]+)+$`)

// inTree reports whether issue is ref or one of its sub-issues. A step's
// issue becomes an attachment's and a commit message's, so nothing else passes.
func inTree(ref, issue string) bool {
	rest, ok := strings.CutPrefix(issue, ref)
	return ok && (rest == "" || subRef.MatchString(rest))
}

// runStep does a run step: the team's named agent works on the run's issue
// or one of its sub-issues. What it left on a sub-issue is committed as
// "<ref>: <title>" and pushed before the next request, so a lost clone never
// loses it.
func (p *Project) runStep(ctx context.Context, c *cinderline.Client, j *job, h *held, step cinderline.Step) (*cinderline.LastStep, error) {
	if step.Issue == nil || !inTree(j.ref, step.Issue.Ref) {
		return nil, malformed(c, step.Kind, "its issue is not "+j.ref+" or one of its sub-issues")
	}
	issue := step.Issue.Ref
	// Without a repository no git runs, so changed is left out (decision 2026-12-20-no-repository).
	repo := p.Config.HasRepository()
	var head string
	var headErr error
	if repo {
		head, headErr = p.Workspace.Head(ctx, j.dir)
	}
	last, err := p.agentTurn(ctx, c, j, h, step, issue)
	if err == nil && last.Outcome != "not_started" {
		// Before the sub-issue's commit below, so that commit never counts.
		// Not known (a git error) is left out: the app counts it as changed.
		if repo {
			changed, cerr := p.Workspace.Changed(ctx, j.dir, head)
			if cerr = cmp.Or(headErr, cerr); cerr == nil {
				last.Changed = &changed
			} else {
				p.Log.Warn("turn's changes not known", "project", p.Config.Key, "issue", issue, "err", cerr)
			}
		}
		// Before the next request, so the app hears of the step and of the files
		// the agent left it with together (CL-648).
		p.sendOutbox(ctx, c, j.ref, issue)
	}
	if err != nil || issue == j.ref || last.Outcome == "not_started" || j.manager || !repo {
		return last, err
	}
	if _, err := p.Workspace.Commit(ctx, j.dir, gitAuthor(j.team, step.Agent), issue+": "+step.Issue.Title); err != nil {
		// As the failed push below: an error here would drop the turn's usage and
		// facts (CLR-531). The next commit takes the work along or reports the problem.
		p.Log.Warn("commit failed", "project", p.Config.Key, "issue", issue, "err", err)
		return last, nil
	}
	// A failed push only logs; the final push reports a lasting problem.
	if _, err := p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed); err != nil {
		p.Log.Warn("push failed", "project", p.Config.Key, "issue", issue, "err", err)
	}
	return last, nil
}

// resolveStep has the named agent resolve cf, the conflict last reported.
// The runner checks the result itself: finished is a merge it verified; any
// other outcome, and not_verified, is undone, so a half-resolved merge is
// never pushed. A turn that did not start ran no container, so there is
// nothing to undo. Only verifyMerge decides: the agent's final message is
// never read (decision 2026-11-30-runner-verifies-merge).
func (p *Project) resolveStep(ctx context.Context, c *cinderline.Client, j *job, h *held, step cinderline.Step, cf *conflict) (*cinderline.LastStep, error) {
	log := p.Log.With("project", p.Config.Key, "issue", j.ref)
	last, err := p.agentTurn(ctx, c, j, h, step, j.ref)
	if err != nil || last.Outcome == "not_started" {
		return last, err
	}
	if last.Outcome == "finished" {
		ok, verr := verifyMerge(ctx, p.Workspace, j.dir, cf.with, cf.head, cf.files)
		if ok {
			log.Info("merge resolved", "base", cf.with)
			return last, nil
		}
		why := "the runner could not verify the merge with " + cf.with + ", so it undid it"
		last.ErrorCode, last.ErrorValues = "merge_not_verified", text.Values{"base": cf.with}
		if verr != nil {
			why += " (" + verr.Error() + ")"
			last.ErrorCode, last.ErrorValues = "merge_not_verified_error", text.Values{"base": cf.with, "error": verr.Error()}
		}
		last.Outcome, last.Error = "not_verified", &why
	}
	if err := p.Workspace.Reset(ctx, j.dir, cf.head); err != nil {
		return last, err
	}
	log.Info("merge not resolved, undone", "base", cf.with, "conflicts", cf.files)
	return last, nil
}

// agentTurn runs the turn of a run or resolve step on issue: the named agent
// with the step's prompt and token, in a new session or the one the run
// holds. A turn it cannot start is the not_started outcome; an error is the
// runner's own failure.
func (p *Project) agentTurn(ctx context.Context, c *cinderline.Client, j *job, h *held, step cinderline.Step, issue string) (*cinderline.LastStep, error) {
	last := &cinderline.LastStep{Step: step.Kind, Issue: issue, Agent: ptr(step.Agent)}
	notStarted := func(err error) (*cinderline.LastStep, error) {
		p.Log.Warn("turn not started", "project", p.Config.Key, "issue", issue, "err", err)
		last.Outcome = "not_started"
		setError(last, err)
		return last, nil
	}
	turn := client.Turn{Dir: j.dir, Isolated: j.isolate, OwnState: j.ownState, Attachments: attachmentsDir(p.State, p.Config, j.ref), Prompt: step.Prompt, MaxTurns: j.team.MaxTurns, MaxMinutes: j.team.MaxMinutes, Library: j.library, LibrarySkills: j.librarySkills, Idle: j.idle, Allow: p.allowHosts(issue, step.AllowHosts, j.hosts), OpenHosts: j.hosts.Policy == config.HostsLog, Tools: j.tools, Compose: j.compose}
	var prev *client.Usage // the resumed session's usage total before the turn
	var s session          // the session resumed
	switch step.Session {
	case "new":
	case "resume":
		s = h.session(issue, step.Agent)
		if turn.SessionID, prev = s.id, s.total; turn.SessionID == "" {
			return nil, malformed(c, step.Kind, "it resumes a session the runner does not hold")
		}
	default:
		return nil, malformed(c, step.Kind, "unknown session "+step.Session)
	}
	agent, ok := entry(j, step)
	switch {
	case !ok:
		return notStarted(text.Wrap(fmt.Errorf("agent %s is not in workflow %s", step.Agent, j.team.Name), "not_on_team", text.Values{"agent": step.Agent, "team": j.team.Name}))
	case p.Clients[agent.Client] == nil:
		return notStarted(text.Wrap(fmt.Errorf("agent %s runs on %s, which this runner does not run", step.Agent, agent.Client), "client_not_run", text.Values{"agent": step.Agent, "client": agent.Client}))
	case strings.TrimSpace(step.Prompt) == "":
		return notStarted(text.Wrap(errors.New("the step has no prompt"), "no_prompt", nil))
	}
	// The client on the access the step names, or in the runner's own order
	// (decision 2026-12-14-key-and-sign-in-at-once).
	on := onAccess{p.Clients[agent.Client], p.credKinds[agent.Client], p.accounts[agent.Client]}
	if step.Access != nil {
		a, ok := p.accesses[agent.Client][*step.Access]
		if !ok {
			// Never the other access: it bills another account. No code for it
			// in the contract yet, so the app shows this text.
			return notStarted(fmt.Errorf("agent %s runs on the %s of %s, which this runner does not have", step.Agent, accessName(*step.Access), agent.Client))
		}
		on = a
	}
	turn.Skills = agentSkills(j.skills, agent)
	turn.Model, turn.Effort, turn.Author = deref(agent.Model), deref(agent.Effort), gitAuthor(j.team, agent.Name)
	// The turn's own host policy: the gateway refuses what it would not let this agent reach.
	turn.Gateway = p.turnGateway(j.hosts.Policy == config.HostsStrict, j.connections)
	if turn.SessionID != "" {
		p.resumeOn(&turn, &prev, s, agent, step.Client != "", issue)
	}
	if step.Token != nil {
		redact.Add("agent token", *step.Token)
		turn.Token = *step.Token
	}
	turn.RepositoryInstructions = step.RepositoryInstructions
	if step.Attachments != nil {
		downloaded := lap(&j.clock.setup)
		err := p.stepAttachments(ctx, c, j.ref, step.Attachments)
		downloaded()
		if err != nil {
			return notStarted(err)
		}
	}
	// A run step's turn gets a writable outbox, empty so what a last turn
	// left is not sent twice (CL-648); a resolve step has no files to send.
	// A failed emptying only logs: what stays is in a folder the agent made
	// as another uid, and only files directly in the outbox are ever sent.
	if step.Kind == "run" {
		if err := p.resetOutbox(ctx, j.ref); err != nil {
			p.Log.Warn("outbox not emptied", "project", p.Config.Key, "issue", issue, "err", err)
		}
		turn.Outbox = outboxDir(p.State, p.Config, j.ref)
	}

	turn.OnLine = j.tstep.Out
	j.tstep.Prompt(turn.Prompt)

	// The wait for the provider is part of the step, so the poll's stop ends it too.
	tctx, end := p.stoppable(ctx, j.ref)
	started := time.Now()
	res, err := func() (client.Result, error) {
		if pr, ok := p.turnProvider(agent); ok && p.Turns != nil {
			// The ask before the run's first turn: a server asked where the
			// job put the run in play may still be answering, and the turn
			// waits for that ask (decision 2026-12-16-provider-servers).
			p.Turns.awaitAsk(tctx, j.slot, pr)
			home := ""
			if len(pr.Servers()) > 1 {
				// The ticket's own server, from its note at prepare, which
				// may already be dropped: a solo run's note is (CLR-443).
				home = h.servers[pr.Name]
			}
			s, why := p.Turns.enter(j.slot, pr, home)
			if why != "" && len(pr.Servers()) > 1 {
				s, why = p.askServer(tctx, issue, j.slot, pr, s, why, nil)
			}
			if why != "" {
				p.Log.Info("run gets a server", "project", p.Config.Key, "issue", issue, "provider", pr.Name, "server", s.BaseURL, "why", why)
			}
			h.server(pr.Name, s.BaseURL)
			// The key of the config version the run started with, read once
			// at NewProject (CLR-457), not the keychain's: removing a server
			// must not send another server's key to it.
			turn.Server = &client.Provider{BaseURL: s.BaseURL, Key: p.serverKeys[serverID{pr.Name, s.BaseURL}]}
			waited := false
			waiting := func() {
				p.Log.Info("turn waits for its model provider", "project", p.Config.Key, "issue", issue, "agent", agent.Name, "provider", pr.Name, "server", s.BaseURL, "max_agents", s.MaxAgents)
				p.setWaiting(j.ref, pr.Name)
				waited = true
			}
			placed := lap(&j.clock.wait)
			err := p.Turns.take(tctx, pr.Name, s, waiting)
			if waited {
				placed()
				p.setWaiting(j.ref, "") // with a place, or ended by the stop or ctx
			}
			if err != nil {
				return client.Result{}, err
			}
			defer p.Turns.done(pr.Name, s.BaseURL)
		}
		p.Log.Info("turn started", "project", p.Config.Key, "issue", issue, "agent", agent.Name, "session", turn.SessionID)
		// Setup until the container starts; all of the turn, if it never did.
		turn.OnStart = lap(&j.clock.setup)
		defer turn.OnStart()
		return on.cl.Run(tctx, turn)
	}()
	stopped := end()
	if agent.Client == "claude" {
		p.sawWindows("claude", on.account, res.Windows, started)
	}
	j.clock.commandSeconds = res.CommandSeconds
	for _, cm := range res.Commands {
		j.clock.commands = append(j.clock.commands, cinderline.StepCommand{Tool: cm.Tool, Text: cm.Text, Seconds: cm.Seconds, Background: cm.Background})
	}
	if ctx.Err() != nil {
		return last, ctx.Err()
	}
	if errors.Is(err, client.ErrNotStarted) {
		return notStarted(err)
	}
	res.SessionID = cmp.Or(res.SessionID, turn.SessionID)
	var total *client.Usage
	if res.UsageTotal && res.Usage != nil {
		// The app adds up usage per turn: send what the turn added to the
		// session's total (Willem on CLR-232, decision 2026-11-24-codex-usage-difference).
		total = res.Usage
		if prev != nil && res.SessionID == turn.SessionID {
			u := total.Since(*prev)
			res.Usage = &u
		}
	}
	h.turned(issue, agent.Name, res.SessionID, res.Report, total)
	h.ranOn(res.SessionID, agent.Client, turn.Model)
	last.Usage = usage(issue, agent.Name, turn.Model, res.ServedModel, res.Usage, res.Tools)
	if last.Usage != nil && step.Access != nil {
		last.Usage.Access = ptr(*step.Access) // one of the two: p.accesses has no other
	}
	if res.Report != "" {
		last.Report = ptr(res.Report)
	}
	sub, label := p.subscription(agent.Client, on.account)
	var oom *environment.OutOfMemoryError
	switch {
	case err == nil:
		last.Outcome = "finished"
		if sub != nil {
			sub.served(on.account, label, turn.Model, started)
		}
		p.Log.Info("turn finished", "project", p.Config.Key, "issue", issue, "session", res.SessionID)
		if last.Usage == nil {
			// Every client reports usage on a finished turn: without it the app records no cost (CLR-399).
			p.Log.Warn("turn finished without usage", "project", p.Config.Key, "issue", issue, "agent", agent.Name, "client", agent.Client, "has_report", res.Report != "")
		}
		return last, nil
	case stopped:
		last.Outcome = "stopped"
	case errors.Is(err, environment.ErrIdle):
		last.Outcome = "idle"
	case res.SignedOut && step.Kind == "run" && on.place != "":
		// The client's sign-in or key was refused: the same credential
		// fails the same turn again, so it is reported as its own outcome
		// and the app ends the run without a retry (app decision
		// 2026-12-11-signed-out-outcome). A resolve step does not take it,
		// and a client whose credential the runner never found has no place
		// to name, so both stay failed.
		last.Outcome = "signed_out"
		last.Client = ptr(agent.Client)
		last.Credential = ptr(on.place)
	case step.Kind == "run" && res.HitUsageLimit:
		last.Outcome = "usage_limit"
		if res.RateLimit != nil {
			// "": an API key; it has no sign-in of its own (claudeAccount).
			p.Log.Info("turn stopped at a usage limit", "project", p.Config.Key, "issue", issue, "sign_in", cmp.Or(on.account, "api key"), "rate_limit", res.RateLimit)
		}
		if !res.ResetsAt.IsZero() {
			last.ResetsAt = ptr(res.ResetsAt.UTC().Format(time.RFC3339))
		}
		if l := res.RateLimit.Limit(); l != "" {
			last.Limit = &l
			// Stored before the outcome is sent: the app offers the issue
			// again at the next poll that has the client ready and the
			// model not held (CL-1177, CL-1179).
			last.Held = sub != nil && sub.hitLimit(on.account, label, l, turn.Model, res.ResetsAt, started)
		}
	case res.HitTurnLimit:
		last.Outcome = "turn_limit"
	case errors.Is(err, environment.ErrTimeout):
		last.Outcome = "time_limit"
	case step.Kind == "run" && errors.As(err, &oom): // resolve does not take it (app decision 2026-11-24-out-of-memory-outcome)
		last.Outcome, last.MemoryLimit = "out_of_memory", &oom.Limit
	default:
		last.Outcome = "failed"
		if step.Kind == "run" && agent.Client == "codex" && on.place != "" && sub != nil {
			p.codexLimit(ctx, last, on, started)
		}
	}
	p.Log.Warn("turn ended", "project", p.Config.Key, "issue", issue, "outcome", last.Outcome, "err", err)
	setError(last, err)
	// No output tail for a refused sign-in: the app's note is its own text.
	if res.Tail != "" && last.Outcome != "signed_out" {
		last.Tail = ptr(res.Tail)
	}
	return last, nil
}

// windowsLimit bounds the read of a failed Codex turn's windows, which its
// report waits for; a variable so tests are quick.
var windowsLimit = time.Minute

// codexLimit makes last, the run step of a Codex turn on the sign-in on that
// started at started and failed, a usage_limit when that sign-in's windows,
// read again, have a full one; Codex's error text is not read for it
// (decision 2026-12-24-codex-limit-hold). When no hold is set last stays
// failed, also when the sign-in changed during the turn: the app's retry
// then runs on the new one.
func (p *Project) codexLimit(ctx context.Context, last *cinderline.LastStep, on onAccess, started time.Time) {
	log := p.Log.With("project", p.Config.Key, "issue", last.Issue, "sign_in", on.account)
	ctx, cancel := context.WithTimeout(ctx, windowsLimit)
	defer cancel()
	w, err := p.codexWindows(ctx, on.cl)
	if err != nil || w == nil {
		log.Warn("codex windows not read after a failed turn", "err", err)
		return
	}
	p.sawWindows("codex", on.account, w, started)
	var limit string
	var resets time.Time // of the full window that resets last
	for _, l := range []struct {
		name   string
		window *client.Window
	}{{"session", w.FiveHour}, {"week", w.SevenDay}} {
		if l.window == nil {
			continue
		}
		log.Info("codex window after a failed turn", "limit", l.name, "percent", l.window.Utilization*100, "resets_at", l.window.ResetsAt)
		if l.window.Utilization >= 1 && l.window.ResetsAt.After(resets) {
			limit, resets = l.name, l.window.ResetsAt
		}
	}
	sub, label := p.subscription("codex", on.account)
	if !sub.hitLimit(on.account, label, limit, "", resets, started) {
		return
	}
	last.Outcome, last.Limit, last.Held = "usage_limit", &limit, true
	last.ResetsAt = ptr(resets.UTC().Format(time.RFC3339))
}

// accessName is access as an error names it.
func accessName(access string) string {
	switch access {
	case cinderline.AccessSignin:
		return "sign-in"
	case cinderline.AccessKey:
		return "API key"
	}
	return "access " + strconv.Quote(access)
}

// resumeOn decides whether turn resumes session s on agent's entry, or
// starts a new session, and logs which. A session belongs to its client, so
// another client's starts a new one; on another model of the same client,
// only for a step that names an entry, it resumes where the client runs a
// resumed session on the turn's model (CL-766).
func (p *Project) resumeOn(turn *client.Turn, prev **client.Usage, s session, agent cinderline.TeamAgent, named bool, issue string) {
	log := p.Log.With("project", p.Config.Key, "issue", issue, "agent", agent.Name, "session", s.id, "client", agent.Client, "model", turn.Model)
	why := ""
	switch {
	case s.cl != "" && s.cl != agent.Client:
		why = "the session is " + s.cl + "'s"
	case !named || s.model == turn.Model:
		return
	case client.KeepsModelOnResume(agent.Client):
		why = "the client keeps a resumed session's model " + cmp.Or(s.model, "(its default)")
	default:
		log.Info("session resumed on another model", "was", s.model)
		return
	}
	log.Info("new session started in place of the one the step resumes", "why", why)
	turn.SessionID, *prev = "", nil
}

// turnProvider is the runner's provider agent's turns go to: an OpenCode
// agent's model "<provider>/<model id>", read as OpenCode reads it.
// OpenRouter and the other clients' providers are not the runner's.
func (p *Project) turnProvider(agent cinderline.TeamAgent) (config.Provider, bool) {
	n, _, ok := strings.Cut(deref(agent.Model), "/")
	if agent.Client != "opencode" || !ok {
		return config.Provider{}, false
	}
	i := slices.IndexFunc(p.Providers, func(pr config.Provider) bool { return pr.Name == n })
	if i < 0 {
		return config.Provider{}, false
	}
	return p.Providers[i], true
}

// stoppable is ctx for a step of run ref that the poll's stop may end: a
// turn, a check, a publish. The step calls end when it is done; end reports
// whether a stop came. A stop between steps is ignored. Two runs may have a
// step in flight at once, so the cancels are per run (CLR-194).
func (p *Project) stoppable(ctx context.Context, ref string) (sctx context.Context, end func() bool) {
	sctx, cancel := context.WithCancelCause(ctx)
	p.setTurn(ref, cancel)
	return sctx, func() bool {
		p.setTurn(ref, nil)
		cancel(nil)
		return stopped(sctx)
	}
}

// stopped reports whether the poll's stop ended ctx from stoppable.
func stopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errStopped) }

// setTurn records the cancel of the step in flight of run ref; nil: none.
func (p *Project) setTurn(ref string, cancel context.CancelCauseFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cancel == nil {
		delete(p.stopRuns, ref)
		return
	}
	if p.stopRuns == nil {
		p.stopRuns = map[string]context.CancelCauseFunc{}
	}
	p.stopRuns[ref] = cancel
}

// setWaiting records that run ref's turn waits for a place on provider;
// "": it no longer does. The poll reports it as waiting (CLR-254), and the
// loop polls at once so the app hears it before poll_after. CLR-254 keeps
// that to a signal the loop already selects on, placesFreed, and wake wakes
// every project's loop, so the other projects poll once for nothing.
func (p *Project) setWaiting(ref, provider string) {
	p.mu.Lock()
	if provider == "" {
		delete(p.waits, ref)
	} else {
		if p.waits == nil {
			p.waits = map[string]string{}
		}
		p.waits[ref] = provider
	}
	p.mu.Unlock()
	p.Turns.wake()
}

// waitingRuns are the runs whose turn waits for a place on a provider, by
// ref; nil: none.
func (p *Project) waitingRuns() []cinderline.WaitingRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []cinderline.WaitingRun
	for _, ref := range slices.Sorted(maps.Keys(p.waits)) {
		out = append(out, cinderline.WaitingRun{Ref: ref, Provider: p.waits[ref]})
	}
	return out
}

// stopTurn ends the step in flight of run ref, if any, as stopped.
func (p *Project) stopTurn(ref string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cancel := p.stopRuns[ref]; cancel != nil {
		p.Log.Info("step stopped by Cinderline", "project", p.Config.Key, "issue", ref)
		cancel(errStopped)
	}
}

// usage is one turn's usage on issue with its tool calls by name and the
// model its output named, served ("": none, so none is sent); nil without
// usage, which drops the tool calls too: the app counts them with the usage
// entry (decision 2026-11-24-tool-use-counts).
func usage(issue, agent, model, served string, u *client.Usage, tools map[string]int) *cinderline.Usage {
	if u == nil {
		return nil
	}
	e := cinderline.Usage{
		Issue: issue, Agent: agent,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
		CostUSD: u.CostUSD,
	}
	if model != "" {
		e.Model = &model
	}
	if served != "" {
		e.ServedModel = &served
	}
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		e.Tools = append(e.Tools, cinderline.ToolCalls{Name: name, Calls: tools[name]})
	}
	return &e
}

// checkStep commits and pushes the clone, then runs the project's check
// command in it. The check passed, failed, was stopped by the poll's stop,
// or did not start. Its facts are
// the last turn's on the step's issue: the agent whose work it checks and
// its report.
func (p *Project) checkStep(ctx context.Context, c *cinderline.Client, j *job, h *held, step cinderline.Step) (*cinderline.LastStep, error) {
	if step.Issue == nil || !inTree(j.ref, step.Issue.Ref) {
		return nil, malformed(c, step.Kind, "its issue is not "+j.ref+" or one of its sub-issues")
	}
	issue, title := step.Issue.Ref, step.Issue.Title
	agent := cmp.Or(h.agents[issue], j.team.Agents[0].Name)
	last := &cinderline.LastStep{Step: "check", Issue: issue, Agent: &agent}
	if r := h.reports[issue]; r != "" {
		last.Report = ptr(r)
	}
	fail := func(err error) (*cinderline.LastStep, error) {
		last.Outcome = "not_started"
		setError(last, err)
		return last, nil
	}
	// The step's command is the project's when the app sent it; an app from
	// before CL-605 leaves it out (decision 2026-12-05-check-command-on-the-step).
	check := cmp.Or(step.CheckCommand, j.check)
	if check == "" {
		return fail(text.Wrap(errors.New("the project has no check command"), "no_check_command", nil))
	}
	// The work is pushed before the check can stop anything.
	if _, err := p.Workspace.Commit(ctx, j.dir, gitAuthor(j.team, agent), issue+": "+title); err != nil {
		return fail(err)
	}
	if _, err := p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed); err != nil {
		p.Log.Warn("push failed", "project", p.Config.Key, "issue", issue, "err", err)
	}
	cctx, end := p.stoppable(ctx, j.ref)
	ready := lap(&j.clock.setup) // until the container starts; all of the check, if it never did
	failed, tail, err := p.runCheck(cctx, j.dir, j.isolate, j.compose, check, j.team.MaxMinutes, p.allowHosts(issue, step.AllowHosts, j.hosts), j.hosts.Policy == config.HostsLog, p.changeFacts(cctx, j.dir, j.base), j.tstep.Out, ready)
	ready()
	var oom *environment.OutOfMemoryError
	switch {
	case ctx.Err() != nil:
		end()
		return last, ctx.Err()
	case end():
		last.Outcome = "stopped"
	case err != nil:
		return fail(err)
	case errors.As(failed, &oom):
		last.Outcome, last.MemoryLimit, last.Tail = "out_of_memory", &oom.Limit, ptr(tail)
	case failed != nil:
		last.Outcome, last.Tail = "failed", ptr(tail)
	default:
		last.Outcome = "passed"
	}
	p.Log.Info("check", "project", p.Config.Key, "issue", issue, "outcome", last.Outcome)
	return last, nil
}

// stepAttachments empties the attachments folder and downloads the step's
// files into it. A name must already be one safe file name, unique
// regardless of case, and each file must belong to ref's tree: the app's
// answer never makes a path.
func (p *Project) stepAttachments(ctx context.Context, c *cinderline.Client, ref string, files []cinderline.StepAttachment) error {
	taken := map[string]bool{}
	for _, f := range files {
		lower := strings.ToLower(f.Name) // macOS and Windows hosts ignore case
		if f.Name == "" || fileName(f.ID, f.Name) != f.Name || taken[lower] {
			return fmt.Errorf("attachment name %q is not one safe, unique file name", f.Name)
		}
		if !inTree(ref, f.Issue) {
			return fmt.Errorf("attachment %d is of %s, outside %s", f.ID, f.Issue, ref)
		}
		taken[lower] = true
	}
	if err := p.resetAttachments(ref); err != nil {
		return err
	}
	dir := attachmentsDir(p.State, p.Config, ref)
	for _, f := range files {
		if err := c.DownloadAttachment(ctx, f.Issue, f.ID, filepath.Join(dir, f.Name)); err != nil {
			return fmt.Errorf("attachment %s of %s: %w", f.Name, f.Issue, err)
		}
	}
	return nil
}

// gitAuthor is agent's git identity: the name the app gives its token,
// "<team> / <agent>" cut to 100 characters.
func gitAuthor(team cinderline.Team, agent string) string {
	r := []rune(team.Name + " / " + agent)
	return string(r[:min(len(r), 100)])
}

// leadAuthor is the lead agent's git identity, for the commits the runner makes itself.
func leadAuthor(team cinderline.Team) string {
	if len(team.Agents) == 0 {
		return ""
	}
	return gitAuthor(team, team.Agents[0].Name)
}
