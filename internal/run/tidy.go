package run

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// held lists the issues the project keeps a session note or a clone of, for
// the poll's held, oldest note first, a clone without a note before them,
// so the ones the app's limit leaves out wait for a later tidy. It returns
// the clones with unpushed commits too. ok is false when the clones could
// not be listed: then nothing may be deleted.
func (p *Project) held(ctx context.Context) (refs []string, stranded []workspace.Clone, ok bool) {
	entries, err := os.ReadDir(PausedDir(p.State, p.Config))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.Log.Warn("session notes not read", "project", p.Config.Key, "err", err)
	}
	for _, e := range entries {
		if ref, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			refs = append(refs, ref)
		}
	}
	if p.Workspace != nil {
		dirs, err := p.Workspace.List(ctx)
		if err == nil && p.Config.HasRepository() { // a folder without a repository holds no commits
			stranded, err = p.Workspace.Stranded(ctx)
		}
		if err != nil {
			p.Log.Warn("clones not listed, nothing tidied", "project", p.Config.Key, "err", err)
			return nil, nil, false
		}
		for _, dir := range dirs {
			if ref := path.Base(dir); !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	age := map[string]time.Time{} // zero: no note
	for _, ref := range refs {
		n, _ := p.readNote(ref)
		age[ref] = n.Time
	}
	slices.SortStableFunc(refs, func(a, b string) int { return age[a].Compare(age[b]) })
	return refs, stranded, true
}

// ownClone reports whether c is on its own issue's branch. The agent picks
// its clone's branch (CLR-204), so only a clone whose folder names the
// issue of its branch may be pushed to that branch.
func ownClone(c workspace.Clone) bool {
	return c.Branch == name.Name+"/"+path.Base(c.Dir)
}

// tidy pushes the stranded clones and then does what the app answered for
// each held issue: drop deletes its clone, session files and note, expire
// deletes a clone without a note at once and applies keep_sessions_for and
// then min_free_disk to a session, oldest first, and keep leaves it. Work
// in a clone is committed and pushed before it is deleted, and a clone
// whose work cannot be pushed stays. Only refs in asked are touched: the
// app's answer never names a path. Every failure only logs. A push here has
// no job, so its CI files must be as on the base (app decision
// 2026-11-29-ci-files-push-guard). A stranded clone whose branch's pull
// request is merged or closed, or whose state cannot be read, is not
// pushed: a merged branch is never pushed again, as the review upkeep
// holds it (decision 2026-12-17-unchanged-publish-unstrands).
func (p *Project) tidy(ctx context.Context, proj cinderline.Project, asked []string, items []cinderline.HeldItem, stranded []workspace.Clone) {
	var fg forge.Forge // set by base; the guard reads the pull request's state from it
	// Asked once, and only when a stranded clone is pushed or a clone's work is kept before it goes.
	base := sync.OnceValue(func() (b string) {
		var err error
		fg, err = p.Forge(proj.Forge)
		if err == nil {
			b, err = baseBranch(ctx, proj, fg)
		}
		if err != nil {
			p.Log.Warn("base branch not known, so no work left in a clone is pushed", "project", p.Config.Key, "err", err)
		}
		return b
	})
	if len(stranded) > 0 {
		base()
	}
	for _, c := range stranded {
		ref := path.Base(c.Dir)
		if n, _ := p.readNote(ref); n.Manager {
			continue // a Project Manager's clone is never pushed, only deleted (CLR-194)
		}
		if !ownClone(c) {
			p.Log.Warn("stranded branch not pushed: the clone is not on its own issue's branch", "project", p.Config.Key, "issue", ref, "branch", c.Branch)
			continue
		}
		if fg == nil {
			p.Log.Warn("stranded branch not pushed: the forge is not known", "project", p.Config.Key, "issue", ref)
			continue
		}
		state, err := fg.MergeState(ctx, c.Branch, base(), false)
		if err != nil {
			p.Log.Warn("pull request not checked, stranded branch not pushed", "project", p.Config.Key, "issue", ref, "err", err)
			continue
		}
		if s := state.State; s != "" && s != forge.MergePending && s != forge.MergeFailed {
			p.Log.Info("stranded branch not pushed: its pull request is merged or closed", "project", p.Config.Key, "issue", ref, "branch", c.Branch, "state", s)
			continue
		}
		if _, err := p.push(ctx, c.Dir, c.Branch, base(), ""); err != nil {
			p.Log.Warn("stranded branch not pushed", "project", p.Config.Key, "issue", ref, "err", err)
			continue
		}
		p.Log.Info("stranded branch pushed", "project", p.Config.Key, "issue", ref, "branch", c.Branch)
	}

	type kept struct {
		ref string
		n   Note
	}
	var idle []kept
	for _, it := range items {
		if !slices.Contains(asked, it.Ref) {
			continue
		}
		n, noted := p.readNote(it.Ref)
		n.Dir = cmp.Or(n.Dir, workspace.RunsPath+"/"+it.Ref)
		switch it.Session {
		case "drop":
			p.remove(ctx, it.Ref, n, "issue closed", base)
		case "expire":
			switch {
			case !noted:
				p.remove(ctx, it.Ref, n, "no session resumes the clone", base)
			case n.Pruned != "" || len(n.sessions()) == 0:
				// Nothing to expire: a pruned note waits for the next run.
			case p.KeepFor > 0 && time.Since(n.Time) > p.KeepFor:
				p.remove(ctx, it.Ref, n, prunedAge, base)
			default:
				idle = append(idle, kept{it.Ref, n})
			}
		case "keep":
		default:
			p.Log.Warn("held answer not understood", "project", p.Config.Key, "issue", it.Ref, "session", it.Session)
		}
	}
	if p.MinFree <= 0 || p.Workspace == nil || len(idle) == 0 {
		return
	}
	slices.SortFunc(idle, func(a, b kept) int { return a.n.Time.Compare(b.n.Time) })
	free, err := p.Workspace.Free(ctx)
	for ; err == nil && free < p.MinFree && len(idle) > 0; idle = idle[1:] {
		p.remove(ctx, idle[0].ref, idle[0].n, prunedDisk, base)
		free, err = p.Workspace.Free(ctx)
	}
	switch {
	case err != nil:
		p.Log.Warn("free disk space not checked", "project", p.Config.Key, "err", err)
	case free < p.MinFree:
		p.Log.Warn("free disk space below min_free_disk, with no kept session left to delete", "project", p.Config.Key, "free_bytes", free, "min_free_bytes", p.MinFree)
	}
}

// removeClone deletes the manager run's attachments folder and compose
// volumes at the run's end, and its clone unless the manager's note keeps a
// session: the next run of the conversation refreshes that clone in place
// (CLR-411, decision 2026-12-09-manager-clone-per-conversation), and tidy
// deletes it with the note. Without such a note the clone goes, as tidy
// would take it for a team's and push what it holds (CLR-194). A failure
// only logs; tidy drops the volumes again with the manager's note.
func (p *Project) removeClone(ctx context.Context, j *job) {
	if p.Workspace == nil {
		return
	}
	if n, _ := p.readNote(j.ref); j.dir != "" && (!n.Manager || n.Session == "") {
		if err := p.Workspace.Remove(ctx, j.dir); err != nil {
			p.Log.Warn("manager clone not removed", "project", p.Config.Key, "issue", j.ref, "err", err)
		}
		if j.ownState {
			p.forget(ctx, j.ref) // no note or clone is left for tidy to find the folder by
		}
	}
	if err := p.dropAttachments(ctx, j.ref); err != nil {
		p.Log.Warn("manager attachments not removed", "project", p.Config.Key, "issue", j.ref, "err", err)
	}
	if err := p.Env.Drop(ctx, j.ref); err != nil {
		p.Log.Warn("manager compose volumes not removed", "project", p.Config.Key, "issue", j.ref, "err", err)
	}
}

// remove deletes ref's clone, once its work is kept, its client session
// files and its note, in that order, so a failure leaves the note for the
// next tidy; its attachments and outbox folders go too, but a failure there
// only logs. why is logged; for a session pruned by the limits it replaces
// the note, so the next run says why it starts fresh. base names what a
// push of its unpushed work is guarded against, asked only when needed.
func (p *Project) remove(ctx context.Context, ref string, n Note, why string, base func() string) {
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	if n.Dir != "" && p.Workspace != nil {
		// A folder of a project without a repository is a cache: nothing in it is kept (decision 2026-12-20-no-repository).
		if !n.Manager && p.Config.HasRepository() {
			if err := p.keepWork(ctx, ref, "", ref+": work left in the clone", base(), ""); err != nil {
				log.Warn("clone not deleted", "err", err)
				return
			}
		}
		// The issue's service state goes with its clone (decision 2026-12-09-compose-volumes-per-issue);
		// recovery does not remove it, so a failure keeps both for the next tidy.
		if err := p.Env.Drop(ctx, ref); err != nil {
			log.Warn("clone not deleted: its compose volumes were not removed", "err", err)
			return
		}
		if err := p.Workspace.Remove(ctx, n.Dir); err != nil {
			log.Warn("clone not deleted", "err", err)
			return
		}
	}
	// Each run has its own folders (CLR-194): a removed issue's must not linger.
	// One that cannot be deleted does not keep the session and the note
	// (CLR-610). No later tidy finds it then, so the log names it.
	if err := p.dropAttachments(ctx, ref); err != nil {
		log.Warn("attachments or outbox folder not removed and not tried again, delete what is left by hand",
			"attachments", attachmentsDir(p.State, p.Config, ref), "outbox", outboxDir(p.State, p.Config, ref), "err", err)
	}
	if !p.forget(ctx, ref, n.sessions()...) {
		return
	}
	if why == prunedAge || why == prunedDisk {
		p.saveNote(ref, Note{Pruned: why})
	} else {
		p.dropNote(ref)
	}
	log.Info("session deleted", "reason", why)
}

// A cached skill bundle unused this long goes, as does a download left
// this long: a run's download ends within minutes.
const (
	bundleUnused = 30 * 24 * time.Hour
	bundleOrphan = 24 * time.Hour
)

// tidyBundles removes from the machine's skill bundle cache each bundle
// not used for bundleUnused and each temporary file older than
// bundleOrphan. Every project's tidy may do it; a failure only logs.
func (p *Project) tidyBundles() {
	dir := bundleDir(p.State)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.Log.Warn("skill bundle cache not read", "err", err)
	}
	for _, e := range entries {
		limit := bundleUnused
		switch {
		case strings.HasSuffix(e.Name(), bundleTemp):
			limit = bundleOrphan
		case !strings.HasSuffix(e.Name(), ".zip"):
			continue
		}
		if fi, err := e.Info(); err != nil || time.Since(fi.ModTime()) < limit {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			p.Log.Warn("cached skill bundle not removed", "file", e.Name(), "err", err)
		}
	}
}
