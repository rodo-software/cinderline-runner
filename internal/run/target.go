package run

import (
	"context"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// An open pull request whose target is not the project's base branch, such
// as after that base changed, is left alone: no base merged into its branch
// and no merge asked for, or the new base's unreleased work would land on
// the old one. The app hands it to a person (decision
// 2026-12-24-pull-request-with-another-target).

// The tries to cancel the merge scheduled on such a pull request.
const (
	cancelAttempts = 3
	cancelBackoff  = 5 * time.Second
)

// otherTarget says whether target, a pull request's, is another branch than
// base; not when the forge named none.
func otherTarget(target, base string) bool { return target != "" && target != base }

// baseChanged is the reason of a pull request left alone for its target,
// with its code and values.
func baseChanged(target, base string) (*string, string, text.Values) {
	return ptr("The pull request targets " + target + ", but the project's base branch is " + base + ". The runner does not update or merge it. Change the pull request's target to " + base + " on the forge, or merge or close it by hand."),
		"base_changed", text.Values{"target": target, "base": base}
}

// findOther is the open pull request of ref's branch when it targets another
// branch than base (other). Then it also cancels the merge the forge may
// have scheduled on it, which would still go into that branch, and keeps the
// merge owed, so the upkeep asks for it once the target is the base again. A
// cancel that keeps failing is only logged: a person hears of the pull
// request either way.
func (p *Project) findOther(ctx context.Context, fg forge.Forge, ref, base string) (pr forge.PullRequest, other bool, err error) {
	pr, found, err := fg.FindPullRequest(ctx, name.Name+"/"+ref, base)
	if err != nil || !found || !otherTarget(pr.Target, base) {
		return pr, false, err
	}
	log := p.Log.With("project", p.Config.Key, "issue", ref, "pull_request", pr.URL, "target", pr.Target, "base", base)
	log.Info("pull request left alone: it targets another branch than the base")
	p.setOwed(ref, true)
	for attempt := 1; ; attempt++ {
		if err = fg.CancelMerge(ctx, pr); err == nil {
			return pr, true, nil
		}
		if attempt == cancelAttempts || forge.Permanent(err) {
			log.Warn("scheduled merge not cancelled, the forge may still merge the pull request", "err", err)
			return pr, true, nil
		}
		if err := sleep(ctx, cancelBackoff); err != nil {
			return pr, true, err
		}
	}
}

// mergeBase merges the base into the run's clone as updateBranch does,
// unless the branch's open pull request targets another branch.
func (p *Project) mergeBase(ctx context.Context, j *job) (*conflict, error) {
	if _, other, err := p.findOther(ctx, j.fg, j.ref, j.base); err != nil || other {
		return nil, err
	}
	return updateBranch(ctx, p.Workspace, j.ref, j.dir, j.base, leadAuthor(j.team), j.isolate)
}
