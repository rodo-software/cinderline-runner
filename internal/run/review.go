package run

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// headChecks are the failed checks of one head commit.
type headChecks struct {
	head   string
	checks []cinderline.FailedCheck
}

// pullRequestState is a forge's merge state as the poll's review facts name it.
var pullRequestState = map[forge.MergeState]string{
	"":                 "none",
	forge.MergePending: "open",
	forge.MergeFailed:  "failed",
	forge.MergeMerged:  "merged",
	forge.MergeClosed:  "closed",
}

// upkeep keeps the Review branches the app listed current, one pass, and
// returns what it found for the next poll. An item whose open pull request
// targets another branch than the base is only reported (findOther). Per
// other item it pushes a stranded clone first, and opens the pull request when there is none, also when no
// clone was stranded but the forge has the branch (CLR-462); merges the
// base into a branch that is behind and pushes it, or records the files
// and their reason when that merge conflicts (aborted, nothing pushed);
// asks the forge to merge again when the item allows it and the branch was
// updated, as a forge drops a scheduled merge when the head gets new
// commits, or the forge had not taken the merge as the pull request was not
// mergeable and now says it is (CLR-552); and records where the pull
// request stands, with the failed checks of a head whose CI failed and
// finished, read once per head, else as open. An item that fails is logged
// and left out; a failure of the whole pass only logs.
func (p *Project) upkeep(ctx context.Context, proj cinderline.Project, items []cinderline.ReviewItem) (facts []cinderline.ReviewFact) {
	facts = []cinderline.ReviewFact{}
	defer func() {
		if r := recover(); r != nil {
			p.Log.Error("panic in the review upkeep", "project", p.Config.Key, "err", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	if len(items) == 0 || p.Workspace == nil {
		return facts
	}
	fail := func(err error) []cinderline.ReviewFact {
		if ctx.Err() == nil {
			p.Log.Warn("review branches not kept current", "project", p.Config.Key, "err", err)
		}
		return facts
	}
	fg, err := p.Forge(proj.Forge)
	if err != nil {
		return fail(err)
	}
	base, err := baseBranch(ctx, proj, fg)
	if err != nil {
		return fail(err)
	}
	stranded, err := p.Workspace.Stranded(ctx)
	if err != nil {
		return fail(err) // unknown, so no clone may be replaced
	}
	// One fetch says which branches are behind; only those get a clone.
	behind, err := p.Workspace.Behind(ctx, base)
	if err != nil {
		return fail(err)
	}
	// Only the listed issues keep their checks.
	known, unreadable := p.reviewChecks, p.unreadable
	p.reviewChecks, p.unreadable = map[string]headChecks{}, map[string]string{}
	for _, it := range items {
		if c, ok := known[it.Ref]; ok {
			p.reviewChecks[it.Ref] = c
		}
		if e, ok := unreadable[it.Ref]; ok {
			p.unreadable[it.Ref] = e
		}
	}
	for _, it := range items {
		// The ref becomes a branch and a folder.
		if !workspace.IssueRef.MatchString(it.Ref) {
			continue
		}
		if f, ok := p.keepCurrent(ctx, fg, base, it, stranded, behind); ok {
			facts = append(facts, f)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return facts
}

// keepCurrent does one item of upkeep; ok is false when it could not tell
// where the pull request stands.
func (p *Project) keepCurrent(ctx context.Context, fg forge.Forge, base string, it cinderline.ReviewItem, stranded []workspace.Clone, behind []string) (cinderline.ReviewFact, bool) {
	log := p.Log.With("project", p.Config.Key, "issue", it.Ref)
	branch := name.Name + "/" + it.Ref
	fact := cinderline.ReviewFact{Ref: it.Ref, Conflicts: []string{}}
	// shortcut: one forge request per Review issue and pass, no cache of
	// pull requests that stay the same; keep one if a forge's rate limit bites.
	pull, err := fg.MergeState(ctx, branch, base, false)
	if err != nil {
		level := slog.LevelWarn
		if forge.Permanent(err) {
			// Warned once, then at Debug until the answer changes (CLR-366).
			if p.unreadable[it.Ref] == err.Error() {
				level = slog.LevelDebug
			}
			p.unreadable[it.Ref] = err.Error()
		}
		log.Log(ctx, level, "pull request not checked", "err", err)
		return fact, false
	}
	delete(p.unreadable, it.Ref)
	fact.PullRequestURL = pull.URL
	state, pushed := pull.State, false
	open := state == forge.MergePending || state == forge.MergeFailed
	if open && otherTarget(pull.Target, base) {
		pr, other, err := p.findOther(ctx, fg, it.Ref, base)
		if err != nil || !other { // !other: changed since the read above
			log.Warn("pull request with another target not read again, the next pass does", "err", err)
			return fact, false
		}
		fact.PullRequest = unsettled(state)
		fact.Reason, fact.ReasonCode, fact.ReasonValues = baseChanged(pr.Target, base)
		return fact, true
	}
	if ch := it.DivergedChoice; ch != nil && p.divergedOf(it.Ref) != nil {
		// A person's choice for the diverged branch (app decision
		// 2026-12-02-diverged-branch-choices) replaces the stranded push.
		cf, err := p.choose(ctx, it.Ref, "", base, it.CIFilesAllowed, false, *ch) // review items are no entries: the app leaves out an entry not adopted
		if err != nil || cf != nil {
			if err != nil {
				log.Warn("choice for the diverged branch not carried out", "choice", ch.Choice, "err", err)
			} else {
				// With the reason, the app sends the issue back to To do, where a run resolves it.
				log.Info("choice for the diverged branch conflicts", "choice", ch.Choice, "conflicts", cf.files)
				fact.Conflicts = cf.files
				fact.Reason, fact.ReasonCode, fact.ReasonValues = conflictReason(cf.with, cf.files)
			}
			fact.PullRequest = unsettled(state)
			return fact, true
		}
		pushed, stranded = true, nil
	}
	// openPullRequest opens the branch's pull request and moves the item to
	// open, or leaves the state alone when the forge refuses.
	openPullRequest := func() {
		pr, err := fg.OpenPullRequest(ctx, forge.PullRequestInput{Branch: branch, Base: base, Title: pullRequestTitle(it.Ref, it.Title), Body: pullRequestBody(it.Ref, "")})
		if err != nil {
			log.Warn("pull request not opened", "err", err)
		} else {
			log.Info("pull request opened", "pull_request", pr.URL)
			state, open = forge.MergePending, true
			fact.PullRequestURL = pr.URL
		}
	}
	i := slices.IndexFunc(stranded, func(c workspace.Clone) bool {
		return c.Branch == branch && ownClone(c)
	})
	if i >= 0 && (open || state == "") {
		if _, err := p.push(ctx, stranded[i].Dir, branch, base, it.CIFilesAllowed); err != nil {
			// The unpushed work must not be replaced by a fresh clone.
			log.Warn("stranded branch not pushed", "err", err)
			fact.PullRequest = unsettled(state)
			return fact, true
		}
		log.Info("stranded branch pushed", "branch", branch)
		pushed = true
		if state == "" {
			openPullRequest()
		}
	}
	// A branch on the forge without a pull request gets one here too, even
	// when this pass pushed no stranded clone: tidying pushes stranded
	// clones before the pass and opens none, and a failed OpenPullRequest is
	// tried again only here (CLR-462).
	if state == "" && i < 0 {
		if head, err := p.Workspace.ForgeHead(ctx, branch); err != nil {
			log.Warn("branch not checked on the forge", "err", err)
		} else if head != "" {
			openPullRequest()
		}
	}
	ask := false
	if open && slices.Contains(behind, branch) {
		updated, conflicts, err := p.updateReviewBranch(ctx, it, branch, base)
		pushed = pushed || updated
		switch {
		case err != nil:
			log.Warn("branch not updated", "err", err)
		case len(conflicts) > 0:
			log.Info("behind the base with conflicts", "base", base, "conflicts", conflicts)
			fact.Conflicts = conflicts
			fact.Reason, fact.ReasonCode, fact.ReasonValues = conflictReason(base, conflicts)
		default:
			ask = updated
		}
	} else if state == forge.MergePending && it.Merge {
		// Asking while the forge says it cannot merge gets the same 405 after
		// a minute of retries, so it waits until the forge says otherwise.
		if pull.Unmergeable {
			log.Debug("not mergeable, merge asked for once it is", "pull_request", pull.URL)
			p.setOwed(it.Ref, true)
		} else {
			ask = p.owes(it.Ref)
		}
	}
	if ask && it.Merge && p.requestReviewMerge(ctx, fg, it, branch, base, &fact) {
		pushed = true
	}
	fact.PullRequest = pullRequestState[state]
	switch {
	case state != forge.MergeFailed || len(fact.Conflicts) > 0: // conflicts have their reason
	case pull.Running || pushed:
		// Not while a check still runs, so one fact holds every failure;
		// and not after this pass pushed, as the failure is then the old head's.
		fact.PullRequest = unsettled(state)
	default:
		c, ok := p.reviewChecks[it.Ref]
		if !ok || c.head != pull.Head {
			c = headChecks{pull.Head, failedChecks(ctx, fg, log, pull.Failed)}
			p.reviewChecks[it.Ref] = c
		}
		fact.Checks = c.checks
	}
	return fact, true
}

// requestReviewMerge asks the forge to merge it's current branch. When the
// pull request is not mergeable (forge.NotMergeable), the base may have
// moved since: a conflict goes on fact, and a base merged in and pushed
// (pushed) has the merge asked for once more. Current and still not
// mergeable, the merge stays owed to a later pass (CLR-552).
func (p *Project) requestReviewMerge(ctx context.Context, fg forge.Forge, it cinderline.ReviewItem, branch, base string, fact *cinderline.ReviewFact) (pushed bool) {
	log := p.Log.With("project", p.Config.Key, "issue", it.Ref)
	pr, found, err := fg.FindPullRequest(ctx, branch, base)
	if err != nil {
		log.Warn("merge not asked for", "err", err)
	}
	if err != nil || !found || otherTarget(pr.Target, base) { // the next pass reports another target
		return false
	}
	log = log.With("pull_request", pr.URL)
	// Not now: right after the push CI may not have started (decision 2026-12-04-github-merge-right-after-push).
	err = fg.RequestMerge(ctx, pr, false)
	if forge.NotMergeable(err) {
		p.setOwed(it.Ref, true)
		updated, conflicts, uerr := p.updateReviewBranch(ctx, it, branch, base)
		switch {
		case uerr != nil:
			log.Warn("not mergeable, and the branch not updated", "err", uerr)
		case len(conflicts) > 0:
			log.Info("not mergeable: the base moved and conflicts", "base", base, "conflicts", conflicts, "err", err)
			fact.Conflicts = conflicts
			fact.Reason, fact.ReasonCode, fact.ReasonValues = conflictReason(base, conflicts)
			return false
		case updated:
			log.Info("not mergeable: the base moved, merged in and pushed", "base", base, "err", err)
			pushed = true
			err = fg.RequestMerge(ctx, pr, false)
		default:
			log.Info("not mergeable: current with the base, so the forge's own check is slow or failed", "base", base, "err", err)
		}
	}
	switch {
	case err == nil:
		log.Info("merge asked for")
		p.setOwed(it.Ref, false)
	case forge.NotMergeable(err):
		log.Warn("merge not taken: the pull request is not mergeable yet, a later pass asks again", "err", err)
	default:
		log.Warn("merge not asked for", "err", err)
		fact.Reason, fact.ReasonCode, fact.ReasonValues = refusedMerge(err)
	}
	return pushed
}

// unsettled is the fact's pull_request for state when it sends no checks:
// open for failed, as failed without checks or a reason is a merge problem
// without its cause (CLR-351).
func unsettled(state forge.MergeState) string {
	if state == forge.MergeFailed {
		state = forge.MergePending
	}
	return pullRequestState[state]
}

// updateReviewBranch merges base into the branch in a fresh clone and pushes
// it, unless it is merged or current already; a conflicted merge is aborted
// and its files returned. The work of a clone it replaces is kept first.
func (p *Project) updateReviewBranch(ctx context.Context, it cinderline.ReviewItem, branch, base string) (updated bool, conflicts []string, err error) {
	ws, ref := p.Workspace, it.Ref
	if err := p.keepWork(ctx, ref, "", ref+": "+it.Title, base, it.CIFilesAllowed); err != nil {
		return false, nil, err
	}
	dir, _, err := ws.Prepare(ctx, branch, base, "", false)
	if err != nil {
		return false, nil, err
	}
	if merged, err := ws.IsAncestor(ctx, dir, "HEAD", base); merged || err != nil {
		return false, nil, err
	}
	if current, err := ws.IsAncestor(ctx, dir, base, "HEAD"); current || err != nil {
		return false, nil, err
	}
	cf, err := updateBranch(ctx, ws, ref, dir, base, "", false)
	if err != nil || cf != nil {
		var files []string
		if cf != nil {
			files = cf.files
		}
		return false, files, err
	}
	// Never the base branch: the target is always the issue's own.
	if _, err := p.push(ctx, dir, branch, base, it.CIFilesAllowed); err != nil {
		return false, nil, err
	}
	p.Log.Info("base merged in", "project", p.Config.Key, "issue", ref, "base", base, "branch", branch)
	return true, nil, nil
}

// mergeChecks reads where the pull request of each ref the app listed
// stands, and nothing else: these issues may be Blocked, so no push, no
// pull request opened, no base merged, no merge asked for and no logs read
// (app decision 2026-12-10-check-merge-status). An open or failed one also
// says, from MergeState's answer only, whether a check still runs, the
// failed checks by name and what the forge says about merging it, or that
// it targets another branch than the base: a conflict with that branch
// would have an agent merge the base in. A ref whose state cannot be read is logged and answered unknown with the reason
// (app decision 2026-12-20-merge-check-notes); one that is no issue ref,
// and every ref once ctx is done, is left out: the runner is stopping.
func (p *Project) mergeChecks(ctx context.Context, proj cinderline.Project, refs []string) []cinderline.MergeCheckFact {
	facts := []cinderline.MergeCheckFact{}
	if len(refs) == 0 {
		return facts
	}
	// The ref becomes a branch name.
	refs = slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !workspace.IssueRef.MatchString(ref) })
	fg, err := p.Forge(proj.Forge)
	if err != nil {
		if ctx.Err() != nil {
			return facts
		}
		p.Log.Warn("merge status not checked", "project", p.Config.Key, "err", err)
		for _, ref := range refs {
			facts = append(facts, unreadCheck(ref, "The runner has no forge for this project: ", "no_forge", err))
		}
		return facts
	}
	base, baseErr := baseBranch(ctx, proj, fg)
	for _, ref := range refs {
		var pull forge.PullState
		err := baseErr
		if err == nil {
			pull, err = fg.MergeState(ctx, name.Name+"/"+ref, base, true)
		}
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			p.Log.Warn("merge status not checked", "project", p.Config.Key, "issue", ref, "err", err)
			facts = append(facts, unreadCheck(ref, "The runner could not read the pull request on the forge: ", "merge_state_unread", err))
			continue
		}
		fact := cinderline.MergeCheckFact{Ref: ref, PullRequest: pullRequestState[pull.State]}
		if pull.State == forge.MergePending || pull.State == forge.MergeFailed {
			fact.Running = pull.Running
			for _, c := range pull.Failed {
				if pull.State == forge.MergeFailed { // checks go with failed only
					// Names only: the client takes the first 20 and clips them.
					fact.Checks = append(fact.Checks, cinderline.FailedCheck{Name: c.Name})
				}
			}
			fact.Reason, fact.ReasonCode, fact.ReasonValues = mergeReason(pull)
			if otherTarget(pull.Target, base) {
				fact.Reason, fact.ReasonCode, fact.ReasonValues = baseChanged(pull.Target, base)
			}
		}
		facts = append(facts, fact)
	}
	return facts
}

// watchChecks is mergeChecks for the refs the app watches, which no person
// asked about: with try it also tries the base merge of each whose forge
// says it conflicts or cannot be merged, and a conflict with its files
// replaces the forge's reason (app decision
// 2026-12-22-watched-merge-problems). A trial that merges cleanly or fails
// leaves the fact as the forge gave it. It pushes nothing, opens nothing and
// asks for no merge.
func (p *Project) watchChecks(ctx context.Context, proj cinderline.Project, refs []string, try bool) (facts []cinderline.MergeCheckFact) {
	defer func() {
		if r := recover(); r != nil {
			p.Log.Error("panic in the watched merge checks", "project", p.Config.Key, "err", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	facts = p.mergeChecks(ctx, proj, refs)
	fg, err := p.Forge(proj.Forge)
	if !try || err != nil { // without a forge every fact is unknown
		return facts
	}
	base := ""
	for i := range facts {
		f := &facts[i]
		if f.ReasonCode != "merge_check_conflicts" && f.ReasonCode != "merge_check_unmergeable" {
			continue
		}
		log := p.Log.With("project", p.Config.Key, "issue", f.Ref)
		var files []string
		var err error
		if base == "" {
			base, err = baseBranch(ctx, proj, fg)
		}
		if err == nil {
			files, err = p.Workspace.Conflicts(ctx, name.Name+"/"+f.Ref, base)
		}
		switch {
		case ctx.Err() != nil:
			return facts
		case err != nil:
			log.Warn("base merge not tried for a watched merge problem", "err", err)
		case len(files) > 0:
			log.Info("watched merge problem: conflicts with the base", "base", base, "conflicts", files)
			f.Conflicts = files
			f.Reason, f.ReasonCode, f.ReasonValues = conflictReason(base, files)
		}
	}
	return facts
}

// mergeReason is what the forge says about merging the open pull request,
// the most telling first; none when it says nothing (app decision
// 2026-12-20-merge-check-notes).
func mergeReason(pull forge.PullState) (*string, string, text.Values) {
	switch {
	case pull.Conflict:
		return ptr("It conflicts with its base."), "merge_check_conflicts", nil
	case pull.Unmergeable:
		return ptr("The forge says it cannot be merged as it is."), "merge_check_unmergeable", nil
	case pull.MergeStatus != "":
		return ptr("The forge's merge status is " + pull.MergeStatus + "."), "merge_check_status", text.Values{"status": pull.MergeStatus}
	case pull.Unscheduled != "":
		return ptr("The forge has no merge of it scheduled."), "merge_check_not_scheduled", nil
	}
	return nil, "", nil
}

// unreadCheck is ref's merge check answered unknown, its reason the
// sentence of code with err as its error value. The client redacts it,
// removes its URLs and clips it.
func unreadCheck(ref, sentence, code string, err error) cinderline.MergeCheckFact {
	return cinderline.MergeCheckFact{Ref: ref, PullRequest: "unknown", Reason: ptr(sentence + err.Error()), ReasonCode: code, ReasonValues: text.Values{"error": err.Error()}}
}

// cancelMergesFor bounds one poll's cancelMerges, which the loop waits on:
// a runner silent for two minutes counts as offline, or for about four in a
// quiet project.
const cancelMergesFor = 30 * time.Second

// cancelMerges cancels the merge scheduled on the open pull request of each
// ref the app listed, and nothing else: no pull request closed, no push, no
// base merged (app decision 2026-12-22-cancel-scheduled-merges). It returns
// the refs with none scheduled any more: cancelled, none found, or no open
// pull request. One that failed, or that cancelMergesFor left no time for,
// is left out, and the app lists it again. As it does so at every poll, a
// failure that stays the same is warned about once, then logged at Debug.
func (p *Project) cancelMerges(ctx context.Context, proj cinderline.Project, refs []string) []string {
	done := []string{}
	// Only the listed refs keep their error.
	known := p.uncancelled
	p.uncancelled = map[string]string{}
	if len(refs) == 0 {
		return done
	}
	limited, cancel := context.WithTimeout(ctx, cancelMergesFor)
	defer cancel()
	fg, forgeErr := p.Forge(proj.Forge)
	for _, ref := range refs {
		// The ref becomes a branch name.
		if !workspace.IssueRef.MatchString(ref) {
			continue
		}
		if e, ok := known[ref]; ok {
			p.uncancelled[ref] = e
		}
		if limited.Err() != nil {
			continue // stopping, or out of time
		}
		log := p.Log.With("project", p.Config.Key, "issue", ref)
		var pr forge.PullRequest
		found, err := false, forgeErr
		if err == nil {
			pr, found, err = fg.FindPullRequest(limited, name.Name+"/"+ref, proj.BaseBranch)
		}
		if err == nil && found {
			err = fg.CancelMerge(limited, pr)
		}
		switch {
		case err == nil:
			delete(p.uncancelled, ref)
			log.Info("no merge scheduled on the forge any more", "pull_request", pr.URL)
			done = append(done, ref)
		case ctx.Err() == nil:
			level := slog.LevelWarn
			if p.uncancelled[ref] == err.Error() {
				level = slog.LevelDebug
			}
			p.uncancelled[ref] = err.Error()
			log.Log(ctx, level, "scheduled merge not cancelled", "err", err)
		}
	}
	return done
}
