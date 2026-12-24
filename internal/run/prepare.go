package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// baseBranch is the branch runs start from and pull requests target: the
// project's base branch, else the forge's default branch.
func baseBranch(ctx context.Context, proj cinderline.Project, fg forge.Forge) (string, error) {
	if proj.BaseBranch != "" {
		return proj.BaseBranch, nil
	}
	b, err := fg.DefaultBranch(ctx)
	if err == nil && b == "" {
		err = errors.New("the forge names none")
	}
	if err != nil {
		return "", fmt.Errorf("could not find the repository's default branch; set a base branch on the project in Cinderline (%w)", err)
	}
	return b, nil
}

// extraRepositories fetches the project's extra repositories for run ref and returns
// those the run can read, and a note for each one that failed: the run
// goes on without it.
func (p *Project) extraRepositories(ctx context.Context, ref string) (ok []config.ExtraRepository, notes []wsNote) {
	if p.fetchExtras == nil || len(p.Config.ExtraRepositories) == 0 {
		return nil, nil
	}
	failed := map[string]error{}
	var repos []workspace.Extra
	for _, r := range p.Config.ExtraRepositories {
		token, _, err := p.Secrets.Get(p.Config, secrets.ExtraGitToken(r.URL))
		if err != nil {
			failed[r.Name()] = err
			continue
		}
		repos = append(repos, workspace.Extra{Name: r.Name(), URL: r.URL, Ref: r.Ref, Token: token})
	}
	maps.Copy(failed, p.fetchExtras(ctx, ref, workspace.ExtraPath, repos))
	for _, r := range p.Config.ExtraRepositories {
		if err := failed[r.Name()]; err != nil {
			p.Log.Warn("extra repository not fetched", "project", p.Config.Key, "issue", ref, "repository", r.URL, "err", err)
			notes = append(notes, noted("extra_repository_not_fetched", map[string]any{"url": stripURL(r.URL)},
				"Extra repository "+stripURL(r.URL)+" not fetched; the run goes on without it"))
			continue
		}
		ok = append(ok, r)
	}
	return ok, notes
}

// Linked is a project this project's agents may read, with the folders of
// its repositories this run fetched under workspace.LinkedPath, as KEY/name.
type Linked struct {
	Key   string
	Paths []string
}

// linkedProjects fetches the repositories of the linked projects that are
// added on this runner: each one's own repository at its base branch and
// its extra repositories, each with the token stored for its URL. A linked
// project not added here, or a repository that fails, gets a note and the
// run goes on without it.
func (p *Project) linkedProjects(ctx context.Context, ref string, linked []cinderline.LinkedProject) (links []Linked, notes []wsNote) {
	if p.fetchExtras == nil {
		return nil, nil
	}
	links = make([]Linked, len(linked))
	var repos []workspace.Extra
	failed := map[string]error{}
	urls := map[string]string{} // by folder, for the notes
	for i, l := range linked {
		links[i] = Linked{Key: l.Key}
		j := slices.IndexFunc(p.Others, func(o config.Project) bool {
			// A token is for one workspace, so a link is in this project's.
			return o.Key == l.Key && o.Workspace == p.Config.Workspace && strings.TrimRight(o.URL, "/") == strings.TrimRight(p.Config.URL, "/")
		})
		if j < 0 {
			p.Log.Info("linked project not added on this runner", "project", p.Config.Key, "issue", ref, "linked", l.Key)
			notes = append(notes, noted("linked_project_not_added", map[string]any{"project": l.Key, "command": name.Name},
				"Linked project "+l.Key+" is not added on this runner, so the run goes on without its code; `"+name.Name+" add` it to give runs its code"))
			continue
		}
		b := p.Others[j]
		names := map[string]bool{}
		own := b.ExtraRepositories // a linked project without a repository has only these
		if b.HasRepository() {
			own = append([]config.ExtraRepository{{URL: b.Repository, Ref: l.BaseBranch}}, own...)
		}
		for k, r := range own {
			folder := l.Key + "/" + r.Name()
			kind := secrets.ExtraGitToken(r.URL)
			if k == 0 && b.HasRepository() {
				kind = secrets.GitToken
			}
			if names[r.Name()] {
				// The one already listed keeps the folder.
				notes = append(notes, noted("linked_repository_same_name", map[string]any{"url": stripURL(r.URL), "project": l.Key},
					"Repository "+stripURL(r.URL)+" of linked project "+l.Key+" not fetched: another of its repositories has the same name"))
				continue
			}
			names[r.Name()] = true
			links[i].Paths = append(links[i].Paths, folder)
			urls[folder] = r.URL
			err := r.CheckRefAndName()
			token := ""
			if err == nil {
				token, _, err = p.Secrets.Get(b, kind)
			}
			if err != nil {
				failed[folder] = err
				continue
			}
			repos = append(repos, workspace.Extra{Name: folder, URL: r.URL, Ref: r.Ref, Token: token})
		}
	}
	maps.Copy(failed, p.fetchExtras(ctx, ref, workspace.LinkedPath, repos))
	for i := range links {
		links[i].Paths = slices.DeleteFunc(links[i].Paths, func(folder string) bool {
			err := failed[folder]
			if err != nil {
				p.Log.Warn("linked repository not fetched", "project", p.Config.Key, "issue", ref, "repository", urls[folder], "err", err)
				notes = append(notes, noted("linked_repository_not_fetched", map[string]any{"url": stripURL(urls[folder]), "project": links[i].Key},
					"Repository "+stripURL(urls[folder])+" of linked project "+links[i].Key+" not fetched; the run goes on without it"))
			}
			return err != nil
		})
	}
	return links, notes
}

// wsNote is a workspace note: its English text, and its code and values
// from which the app makes the sentence in the reader's language (CL-521).
type wsNote struct {
	text string
	code cinderline.NoteCode
}

func noted(code string, values map[string]any, text string) wsNote {
	return wsNote{text, cinderline.NoteCode{Code: code, Values: values}}
}

// runWorkspace is the facts of the run's clone and mounts for next.
func runWorkspace(branch, base string, extras []config.ExtraRepository, links []Linked, notes []wsNote, skills []cinderline.SkillState) cinderline.RunWorkspace {
	w := cinderline.RunWorkspace{Branch: branch, Base: base, ExtraRepositories: []cinderline.WorkspaceRepository{}, LinkedProjects: []cinderline.WorkspaceLink{}, Notes: []string{}, Skills: skills}
	for _, n := range notes {
		w.Notes, w.NoteCodes = append(w.Notes, n.text), append(w.NoteCodes, &n.code)
	}
	for _, r := range extras {
		w.ExtraRepositories = append(w.ExtraRepositories, cinderline.WorkspaceRepository{Path: workspace.ExtraPath + "/" + r.Name(), URL: stripURL(r.URL)})
	}
	for _, l := range links {
		w.LinkedProjects = append(w.LinkedProjects, cinderline.WorkspaceLink{Key: l.Key, Paths: append([]string{}, l.Paths...)})
	}
	return w
}

// checkJob checks what the run needs before it claims the job, and returns
// its forge and base branch: an error means the run did not start and
// nothing was claimed. A project without a repository has neither.
func (p *Project) checkJob(ctx context.Context, proj cinderline.Project, jb cinderline.Job) (forge.Forge, string, error) {
	// The ref becomes a branch, a folder and a file name.
	if !workspace.IssueRef.MatchString(jb.Issue.Ref) {
		return nil, "", fmt.Errorf("%q is not an issue reference", jb.Issue.Ref)
	}
	if len(jb.Team.Agents) == 0 {
		return nil, "", errors.New("the workflow has no agents")
	}
	if lead := jb.Team.Agents[0]; p.Clients[lead.Client] == nil {
		return nil, "", fmt.Errorf("agent %s runs on %s, which this runner does not run", lead.Name, lead.Client)
	}
	if !p.Config.HasRepository() {
		// Before the claim, so the issue is not left In progress (decision 2026-12-20-no-repository).
		switch {
		case proj.Environment == "docker":
			return nil, "", errNoRepositoryCompose
		case jb.StartCommit != "" || len(jb.Entries) > 0:
			return nil, "", errNoRepositoryComparison
		}
		return nil, "", nil
	}
	fg, err := p.Forge(proj.Forge)
	if err != nil {
		return nil, "", err
	}
	base, err := baseBranch(ctx, proj, fg)
	return fg, base, err
}

// A project without a repository has no forge, no compose file, which is
// read from the repository's base branch, and no commit a comparison starts
// from (decision 2026-12-20-no-repository).
var (
	errNoRepository           = errors.New("the project has no repository, so no forge")
	errNoRepositoryCompose    = errors.New("the project has no repository, so no docker environment: its compose file is read from the repository's base branch")
	errNoRepositoryComparison = errors.New("the project has no repository, so no comparison: an entry starts from a commit and a judge reads the entries' branches")
)

// issueBranch is the branch of ref's run; "": none, without a repository.
func (p *Project) issueBranch(ref string) string {
	if !p.Config.HasRepository() {
		return ""
	}
	return name.Name + "/" + ref
}

// prepareRun prepares the run's environment and clone. What it could not
// prepare but the run can do without goes into the workspace's notes; an
// error ends the run before its first step. A manager run (CLR-194) reads a clone
// of the base, its earlier one refreshed in place (CLR-411), or a judge's
// checkout of a comparison's entries: it does not keep an earlier clone's
// work or merge the base into it, though it may resume its session. say
// gets a line of what it does now, for the run's prepare step (CLR-445).
func (p *Project) prepareRun(ctx context.Context, c *cinderline.Client, proj cinderline.Project, jb cinderline.Job, slot int, fg forge.Forge, base string, say func(string)) (*job, *conflict, *held, error) {
	ref, team, manager, repo := jb.Issue.Ref, jb.Team, slot == managerSlot, p.Config.HasRepository()
	lead := team.Agents[0]
	var err error
	// Before anything reads the base: an empty repository has none yet.
	if repo {
		if pushed, err := p.Workspace.InitBase(ctx, base); err != nil {
			return nil, nil, nil, err
		} else if pushed {
			p.Log.Info("empty repository: pushed an initial commit to the base", "project", p.Config.Key, "issue", ref, "base", base)
		}
	}
	if !p.prepMu.TryLock() {
		say("waiting for another run's preparation")
		p.prepMu.Lock()
	}
	defer p.prepMu.Unlock()
	compose := composeOf(proj, base)
	var mount *tools.Mount
	if p.prepare != nil {
		say("preparing the environment")
		memory, m, err := p.prepare(ctx, compose, say)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("the run's environment could not be prepared: %w", err)
		}
		if err := p.fit(ctx, slot, memory); err != nil {
			return nil, nil, nil, err
		}
		mount = &m
	}
	j := &job{
		ref: ref, title: jb.Issue.Title, body: jb.Issue.Body, slot: p.slot(slot), branch: p.issueBranch(ref), base: base,
		// Without a repository there is no repo volume to mount: the folder is isolated.
		ciAllowed: jb.CIFilesAllowed, start: jb.StartCommit, isolate: jb.IsolateBranches || !repo, ownState: jb.IsolateBranches || len(jb.Entries) > 0, team: team, check: proj.CheckCommand, idle: time.Duration(max(proj.IdleMinutes, 0)) * time.Minute, mergeWait: mergeWait(proj), fg: fg, manager: manager, tools: mount, compose: compose,
	}
	if len(p.Config.ExtraRepositories) > 0 {
		say("fetching the extra repositories")
	}
	extras, notes := p.extraRepositories(ctx, ref)
	if len(proj.LinkedProjects) > 0 {
		say("fetching the linked projects' repositories")
	}
	// Fetched on every run, so a resume and a follow-up read fresh code too.
	links, more := p.linkedProjects(ctx, ref, proj.LinkedProjects)
	notes = append(notes, more...)
	if mount != nil {
		// Every agent container gets the tools mount's flags; the run's own
		// copies ride along, only one this run fetched something into.
		if len(extras) > 0 {
			mount.Args = append(mount.Args, workspace.ExtraMount(p.Config.ID(), ref, workspace.ExtraPath)...)
		}
		if slices.ContainsFunc(links, func(l Linked) bool { return len(l.Paths) > 0 }) {
			mount.Args = append(mount.Args, workspace.ExtraMount(p.Config.ID(), ref, workspace.LinkedPath)...)
		}
	}
	var skills []cinderline.SkillState
	// Every turn of the run gets the packages, so a strict provider of any agent of the team refuses them (CLR-446).
	j.skills, skills = p.skillPackages(ctx, c, ref, jb.Skills, p.hostPolicy(team.Agents...))
	h := &held{reports: map[string]string{}, agents: map[string]string{}}
	h.lead = session{issue: ref, agent: lead.Name}
	if manager {
		// The manager's clone is read-only and brought to the base on every
		// run: only its session may be resumed, never what the clone holds.
		// Without a repository its folder is the conversation's own, kept as
		// it is, and its session resumes only with it (decision 2026-12-20-no-repository).
		n, ok := p.managerResume(j, lead.Client)
		if !repo {
			j.dir = workspace.RunsPath + "/" + ref
			kept, err := p.Workspace.Folder(ctx, j.dir, ok)
			if err != nil {
				return nil, nil, nil, err
			}
			ok = ok && kept
		}
		if ok {
			j.ownState = n.OwnState
			h.lead.id, h.lead.origin, h.lead.total = n.Session, n.Origin, n.Total
			h.lead.cl, h.lead.model = n.Client, cmp.Or(n.Model, deref(lead.Model))
			h.servers = n.Servers // the ticket's own servers go on in its note (CLR-443)
		}
		if err := p.resetAttachments(ref); err != nil {
			return nil, nil, nil, err
		}
		switch {
		case !repo: // nothing to refresh
		case len(jb.Entries) == 0:
			say("refreshing the clone to " + base)
			j.dir, err = p.Workspace.Refresh(ctx, j.branch, base)
		default:
			// A judge reads the entries blind, so its clone holds them under
			// neutral names only, and its containers get no repo volume
			// (decision 2026-12-15-comparison-entries point 8).
			j.isolate = true
			entries := make([]workspace.Entry, len(jb.Entries))
			for i, e := range jb.Entries {
				entries[i] = workspace.Entry{Name: e.Name, Branch: e.Branch}
			}
			say(fmt.Sprintf("checking out %s with the %d entries", jb.StartCommit, len(entries)))
			j.dir, err = p.Workspace.Judge(ctx, j.branch, jb.StartCommit, entries)
		}
		if err != nil {
			return nil, nil, nil, err
		}
		// Noted at once, so tidying never pushes the clone, even after a crash.
		p.saveNote(ref, p.note(j, h, cmp.Or(h.lead.origin, "paused")))
		j.ws = runWorkspace(j.branch, base, extras, links, notes, skills)
		return j, nil, h, nil
	}
	var chosen *conflict // a combine's conflict, for the run's merge and resolve steps
	if ch := jb.DivergedChoice; ch != nil {
		say("applying the choice for the diverged branch")
		if chosen, err = p.choose(ctx, ref, leadAuthor(team), base, j.ciAllowed, j.isolate, *ch); err != nil {
			return nil, nil, nil, err
		}
	}
	// The ticket's own servers, while its note names a session (CLR-443),
	// taken before resume, which drops a solo run's note.
	h.servers = p.noteServers(ref)
	n, resumed, more, err := p.resume(ctx, j, chosen != nil)
	if err != nil {
		return nil, nil, nil, err
	}
	if chosen != nil {
		p.keepDiverged(ref, nil) // the run resolves it, then pushes as any run does
	}
	notes = append(notes, more...)
	// A run's attachments come from its steps; another run's files must not linger.
	if err := p.resetAttachments(ref); err != nil {
		return nil, nil, nil, err
	}
	var from string // the full hash Prepare started a new branch from
	switch {
	case resumed:
		say("continuing the earlier session's clone")
		j.ownState = n.OwnState // an adopted entry's sessions stay in its own folder
		j.dir, h.lead.id, h.lead.origin, h.lead.total = n.Dir, n.Session, n.Origin, n.Total
		h.lead.cl, h.lead.model = n.Client, cmp.Or(n.Model, deref(lead.Model))
		for _, o := range n.Others {
			h.others = append(h.others, session{issue: ref, agent: o.Agent, id: o.Session, origin: n.Origin, cl: o.Client, model: o.Model, total: o.Total})
		}
	case chosen != nil:
		j.dir = workspace.RunsPath + "/" + ref // its conflict is in this clone
	case !repo:
		say("preparing an empty folder")
		j.dir = workspace.RunsPath + "/" + ref
		if _, err := p.Workspace.Folder(ctx, j.dir, false); err != nil {
			return nil, nil, nil, err
		}
	default:
		if err := p.keepWork(ctx, ref, leadAuthor(team), ref+": "+j.title, base, j.ciAllowed); err != nil {
			return nil, nil, nil, err
		}
		say("preparing the clone of " + j.branch + " from " + cmp.Or(jb.StartCommit, base))
		if j.dir, from, err = p.Workspace.Prepare(ctx, j.branch, base, jb.StartCommit, j.isolate); err != nil {
			return nil, nil, nil, err
		}
		if from != "" {
			say("new branch " + j.branch + " at " + from)
		} else {
			say(j.branch + " continues the forge's branch")
		}
	}
	j.ws = runWorkspace(j.branch, base, extras, links, notes, skills)
	if from != "" {
		j.start, j.ws.Start = from, &from // the job's start_commit in full, or the base's tip
	}
	// A branch with a start commit holds only its own work, so the base is
	// never merged in (app decision 2026-12-13-agent-comparisons); nor into
	// a branch just made from the base's tip, which could only add base
	// commits newer than the start this run reports.
	if chosen != nil || jb.StartCommit != "" || from != "" || !repo {
		return j, chosen, h, nil
	}
	say("merging " + base + " into " + j.branch)
	return j, p.catchUp(ctx, j), h, nil
}

// managerResume returns the note of the manager's kept session, if it can
// be resumed: a session of this client. The clone it named need not be
// there and is never continued: the run reads its clone refreshed to the base.
func (p *Project) managerResume(j *job, cl string) (Note, bool) {
	n, ok := p.readNote(j.ref)
	if !ok || n.Pruned != "" || n.Session == "" || n.Client != cl || !n.Manager || j.ownState && !n.OwnState {
		return Note{}, false
	}
	return n, true
}

// resume returns the note of the sessions the run continues, if it can:
// those on the clients their agents have now, in a clone that is still
// there. A kept session's clone is first fast-forwarded to the remote
// branch, unless chosen: a combine that conflicted left the branch still
// diverged, so the fast-forward cannot go and the run resolves the conflict
// in the clone (CLR-463). What it had to drop gets a note for the workspace.
// A solo run's note is removed, so a crash during it starts fresh; a team's
// stays. A clone that could not be checked is an error, not a clone that is
// gone, and keeps the note for the next run (CLR-607).
func (p *Project) resume(ctx context.Context, j *job, chosen bool) (_ Note, _ bool, _ []wsNote, err error) {
	ref := j.ref
	if !j.isTeam() {
		defer func() {
			if err == nil {
				p.dropNote(ref)
			}
		}()
	}
	n, ok := p.readNote(ref)
	switch {
	case !ok:
		return Note{}, false, nil, nil
	case n.Pruned != "":
		p.dropNote(ref)
		return Note{}, false, []wsNote{noted(prunedCodes[n.Pruned], map[string]any{"ref": ref},
			"The agent's earlier session on "+ref+" was deleted because "+n.Pruned+", so this run starts a fresh session")}, nil
	}
	if n = n.on(j.team); len(n.sessions()) == 0 {
		return Note{}, false, nil, nil
	}
	if j.ownState && !n.OwnState {
		// Sessions from before CLR-516, on the volume the entry no longer sees.
		p.dropNote(ref)
		p.forget(ctx, ref, n.sessions()...)
		return Note{}, false, nil, nil
	}
	exists := p.Workspace.Exists
	if !p.Config.HasRepository() {
		// A folder, not a clone, with no remote branch to catch up with.
		exists = func(ctx context.Context, dir string) (bool, error) { return p.Workspace.Folder(ctx, dir, true) }
	}
	if ok, err := exists(ctx, n.Dir); err != nil {
		return Note{}, false, nil, fmt.Errorf("the clone of the issue's earlier session could not be checked, so the session is kept: %w", err)
	} else if !ok {
		return Note{}, false, nil, nil
	}
	// A combine that conflicted (chosen) leaves the branch diverged, so the
	// fast-forward could only fail and drop the session (CLR-463).
	if n.Origin != "kept" || chosen || !p.Config.HasRepository() {
		return n, true, nil, nil
	}
	if err := p.Workspace.FastForward(ctx, n.Dir, j.branch, j.isolate); err != nil {
		p.Log.Warn("kept session dropped: its clone is not up to date", "project", p.Config.Key, "issue", ref, "err", err)
		p.dropNote(ref)
		p.forget(ctx, ref, n.sessions()...)
		return Note{}, false, []wsNote{noted("session_not_continued", map[string]any{"ref": ref, "branch": j.branch},
			"The agent's earlier session on "+ref+" could not be continued: its clone could not be brought up to date with the remote branch "+j.branch+"; this run starts a fresh session")}, nil
	}
	return n, true, nil, nil
}

// keepWork commits what the issue's clone at RunsPath/<ref> holds and
// pushes its branch when it has commits no remote branch has, before the
// clone is replaced or deleted: uncommitted or unpushed work is never lost.
// The push is guarded against base with allowed, as Workspace.Push. Work that
// is all in base is not pushed when the forge has no such branch: that would
// make a merged pull request's deleted branch again (decision
// 2026-12-17-unchanged-publish-unstrands). Side branches are saved last
// (saveBranches). A clone that is not there is no error; an error keeps the
// clone.
func (p *Project) keepWork(ctx context.Context, ref, author, message, base, allowed string) error {
	dir, branch := workspace.RunsPath+"/"+ref, name.Name+"/"+ref
	if ok, err := p.Workspace.Exists(ctx, dir); !ok || err != nil {
		return err
	}
	if _, err := p.Workspace.Commit(ctx, dir, author, message); err != nil {
		return fmt.Errorf("the issue's clone could not be committed, so it is kept: %w", err)
	}
	clones, err := p.Workspace.Stranded(ctx)
	if err != nil {
		return err // unknown, so the clone may not be replaced
	}
	for _, c := range clones {
		switch {
		case c.Dir != dir:
		case c.Branch != branch:
			// Any other branch or a detached HEAD holds work the issue's
			// branch push never reaches (CLR-458).
			on := cmp.Or(c.Branch, "a detached HEAD")
			return fmt.Errorf("the issue's clone has unpushed commits on %s, not %s, so it is kept", on, branch)
		default:
			in, err := p.Workspace.InBase(ctx, dir, base)
			if err != nil {
				return fmt.Errorf("the issue's clone could not be compared with %s, so it is kept: %w", base, err)
			}
			if in {
				// A branch still on the forge may hold work that these commits
				// take back, so only a deleted one is left alone.
				head, err := p.Workspace.ForgeHead(ctx, branch)
				if err != nil {
					return fmt.Errorf("the forge's branch could not be read, so the issue's clone is kept: %w", err)
				}
				if head == "" {
					p.Log.Info("unpushed work not pushed: the base has it all", "project", p.Config.Key, "issue", ref, "branch", branch)
					continue
				}
			}
			if _, err := p.push(ctx, dir, branch, base, allowed); err != nil {
				return fmt.Errorf("the issue's clone has unpushed commits, kept: %w", err)
			}
			p.Log.Info("unpushed work pushed", "project", p.Config.Key, "issue", ref, "branch", branch)
		}
	}
	return p.saveBranches(ctx, ref, dir)
}

// saveBranches saves the side branches of ref's clone at dir that hold work
// of their own in the runner's copy of the repository, before the clone goes.
// They do not keep the clone: that would block the issue's next run until a
// person removes them (Willem, answer A on CLR-502; decision
// 2026-12-22-side-branches-saved). An error keeps it.
func (p *Project) saveBranches(ctx context.Context, ref, dir string) error {
	saved, err := p.Workspace.SaveBranches(ctx, dir)
	if err != nil {
		return fmt.Errorf("the side branches of the issue's clone could not be saved, so it is kept: %w", err)
	}
	if len(saved) > 0 {
		p.Log.Info("side branches saved in the runner's copy of the repository", "project", p.Config.Key, "issue", ref, "refs", saved)
	}
	return nil
}

// catchUp merges the base into continued work before the first step
// (mergeBase). What a paused turn left is committed first. It returns a
// conflict for the run's first request; an error only logs: publish tries
// again.
func (p *Project) catchUp(ctx context.Context, j *job) *conflict {
	log := p.Log.With("project", p.Config.Key, "issue", j.ref)
	if _, err := p.Workspace.Commit(ctx, j.dir, leadAuthor(j.team), j.ref+": "+j.title); err != nil {
		log.Warn("base not merged in", "err", err)
		return nil
	}
	cf, err := p.mergeBase(ctx, j)
	switch {
	case err != nil:
		log.Warn("base not merged in", "err", err)
	case cf != nil:
		log.Info("base not merged in", "base", j.base, "conflicts", cf.files)
	}
	return cf
}
