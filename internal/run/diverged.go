package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// A branch the forge refused as non-fast-forward (app decision
// 2026-12-02-diverged-branch-choices): the project holds the fact, in
// memory only, and lists it on every poll; the app keeps it on the issue
// and offers the issue no job until a person chose what to keep.

// push is Workspace.Push of a branch cinderline/<ref> that keeps ref's
// fact: a refusal holds it and a push that went clears it. While it holds,
// the branch is pushed again only once the forge's head moved, never on a
// timer alone; until then the push fails with the fact.
func (p *Project) push(ctx context.Context, dir, branch, base, allowed string) ([]workspace.Secret, error) {
	ref := strings.TrimPrefix(branch, name.Name+"/")
	if d := p.divergedOf(ref); d != nil {
		head, err := p.Workspace.ForgeHead(ctx, branch)
		if err != nil {
			return nil, err
		}
		if head == d.Forge {
			return nil, text.Wrap(d, "push_failed", text.Values{"branch": branch, "error": d.Error()})
		}
	}
	found, err := p.Workspace.Push(ctx, dir, branch, base, allowed)
	p.keepDiverged(ref, err)
	return found, err
}

// keepDiverged holds ref's fact when err is one, and clears it after a push
// that went; any other failure leaves it as it was.
func (p *Project) keepDiverged(ref string, err error) {
	var d *workspace.DivergedError
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case errors.As(err, &d):
		if p.diverged == nil {
			p.diverged = map[string]*workspace.DivergedError{}
		}
		p.diverged[ref] = d
	case err == nil:
		delete(p.diverged, ref)
	}
}

// divergedOf is ref's fact; nil: none.
func (p *Project) divergedOf(ref string) *workspace.DivergedError {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.diverged[ref]
}

// divergedFacts are the facts the project holds now, for the poll, by
// issue; never nil.
func (p *Project) divergedFacts() []cinderline.BranchDiverged {
	p.mu.Lock()
	defer p.mu.Unlock()
	facts := []cinderline.BranchDiverged{}
	for _, ref := range slices.Sorted(maps.Keys(p.diverged)) {
		d := p.diverged[ref]
		facts = append(facts, cinderline.BranchDiverged{Issue: ref, Branch: d.Branch, Local: d.Local, Forge: d.Forge,
			LocalOnly: divergedCommits(d.LocalOnly), ForgeOnly: divergedCommits(d.ForgeOnly), ConflictMarkers: d.Markers})
	}
	return facts
}

func divergedCommits(cs []workspace.Commit) []cinderline.DivergedCommit {
	out := []cinderline.DivergedCommit{}
	for _, c := range cs {
		out = append(out, cinderline.DivergedCommit{SHA: c.SHA, Subject: c.Subject, Same: c.Same})
	}
	return out
}

// choose carries out a person's choice for ref's diverged branch in its
// clone, for a fact the project holds, while the forge's head is still the
// commit they saw; else the push it tries reports the fact again.
// keep_runner forces the clone's head over that commit; keep_forge pushes
// the head to a rescue branch first and, once that went and the side
// branches are saved, deletes the clone, so the next one starts from the
// forge's head; combine merges the forge's branch in and pushes, or returns
// the conflict for the merge and resolve steps. Without a fact or a clone there is nothing to choose between.
// With isolate, an entry of a comparison, combine fetches its own branch
// only (decision 2026-12-15-comparison-entries point 7).
func (p *Project) choose(ctx context.Context, ref, author, base, allowed string, isolate bool, ch cinderline.DivergedChoice) (*conflict, error) {
	switch ch.Choice {
	case "keep_runner", "keep_forge", "combine":
	default:
		return nil, fmt.Errorf("the choice %q for the diverged branch is unknown to this runner; update the runner", ch.Choice)
	}
	dir, branch := workspace.RunsPath+"/"+ref, name.Name+"/"+ref
	fact := p.divergedOf(ref)
	if fact == nil {
		return nil, nil
	}
	if ok, err := p.Workspace.Exists(ctx, dir); !ok || err != nil {
		return nil, err
	}
	if _, err := p.Workspace.Commit(ctx, dir, author, ref+": work left in the clone"); err != nil {
		return nil, err
	}
	log := p.Log.With("project", p.Config.Key, "issue", ref, "choice", ch.Choice, "forge", ch.Forge)
	if ch.Choice == "keep_runner" {
		// The lease is the check that the forge is still at ch.Forge.
		_, err := p.Workspace.PushTo(ctx, dir, branch, base, allowed, branch, ch.Forge)
		p.keepDiverged(ref, err)
		if err == nil {
			log.Info("diverged branch: the runner's pushed over the forge's")
		}
		return nil, err
	}
	if head, err := p.Workspace.ForgeHead(ctx, branch); err != nil {
		return nil, err
	} else if head != ch.Forge {
		_, err := p.Workspace.Push(ctx, dir, branch, base, allowed)
		p.keepDiverged(ref, err)
		return nil, err
	}
	if ch.Choice == "combine" {
		cf, err := updateBranch(ctx, p.Workspace, ref, dir, branch, author, isolate)
		if err != nil {
			return nil, err
		}
		if cf != nil {
			cf.last.Merged = &branch // so the app's resolve prompt merges it, not the base
			return cf, nil
		}
		_, err = p.Workspace.PushTo(ctx, dir, branch, base, allowed, branch, "")
		p.keepDiverged(ref, err)
		if err == nil {
			log.Info("diverged branch: the forge's merged in and pushed")
		}
		return nil, err
	}
	// Named after the head the person saw, as the app's confirm names it.
	rescue := name.Name + "/rescue/" + ref + "-" + fact.Local[:min(len(fact.Local), 7)]
	if _, err := p.Workspace.PushTo(ctx, dir, branch, base, allowed, rescue, ""); err != nil {
		return nil, err
	}
	if err := p.saveBranches(ctx, ref, dir); err != nil {
		return nil, err
	}
	if err := p.Workspace.Remove(ctx, dir); err != nil {
		return nil, err
	}
	p.keepDiverged(ref, nil)
	log.Info("diverged branch: the forge's kept, the runner's pushed to a rescue branch", "rescue", rescue)
	return nil, nil
}
