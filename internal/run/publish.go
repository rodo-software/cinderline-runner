package run

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// The publish step's retries of the base merge, push and pull request.
const (
	publishAttempts = 5
	publishBackoff  = 30 * time.Second
)

// The publish step's wait for a merge it asked for.
const (
	mergeEvery       = 15 * time.Second
	defaultMergeWait = 15 * time.Minute // when the project names none
	// unprotectedWait is the wait after the push before the first look when
	// the forge merges nothing by itself, so CI has started (decision
	// 2026-12-04-github-merge-without-protection; the planner's number).
	unprotectedWait = 30 * time.Second
)

// publishStep commits, merges the base in, pushes, opens or finds the pull
// request, gives one it found the step's description, if any, and, when
// asked, asks the forge to merge it and waits. A pull
// request the forge already merged with the clone's head, whose files are
// all in the base, is reported as published and merged, without a base
// merge or push (CLR-393, CLR-425). With resolve_conflicts a conflicting
// base merge is reported as a merge step first. A branch whose open pull
// request targets another branch than the base is only pushed, and the
// reason says so (findOther). The base merge, push and pull request are
// tried publishAttempts times. A stop from the poll at any time during the step lets the push and
// the pull request finish. Before the merge is asked for, it then is not
// asked for and merge stays null; once asked, it is not waited for and
// merge is pending: asked, not seen yet (decisions of 2026-11-17).
//
// With push_only, an entry of a comparison, it only commits and pushes,
// unless the branch has the start commit's files, and reports the compare
// page and the diff from the start commit instead of a pull request (app
// decision 2026-12-13-agent-comparisons).
func (p *Project) publishStep(ctx context.Context, j *job, step cinderline.Step, pending **conflict) (*cinderline.LastStep, error) {
	log := p.Log.With("project", p.Config.Key, "issue", j.ref)
	author := leadAuthor(j.team)
	title := pullRequestTitle(j.ref, j.title)
	if _, err := p.Workspace.Commit(ctx, j.dir, author, title); err != nil {
		return nil, err
	}
	var diff *workspace.Diff
	if step.PushOnly {
		unchanged, d, err := p.sinceStart(ctx, j)
		if err != nil {
			return nil, err
		}
		if unchanged {
			return &cinderline.LastStep{Step: "publish", Issue: j.ref, Outcome: "unchanged", Commit: p.head(ctx, j)}, nil
		}
		diff = d
	} else if url, head := p.mergedPullRequest(ctx, j); url != "" {
		// Merged during the run, such as on the push before the check: a base
		// merge would only add a commit the branch does not need (CLR-393).
		log.Info("pull request merged already, nothing to publish", "pull_request", url)
		last := &cinderline.LastStep{Step: "publish", Issue: j.ref, Outcome: "published", PullRequest: &url, Commit: &head}
		if step.Merge {
			last.Merge = ptr(string(forge.MergeMerged)) // else null: the contract's "not asked"
		}
		return last, nil
	}
	if step.ResolveConflicts && !step.PushOnly {
		cf, err := p.mergeBase(ctx, j)
		if err != nil {
			log.Warn("base not merged in, publish tries again", "err", err)
		}
		if cf != nil {
			*pending = cf
			return &cf.last, nil
		}
	}
	sctx, end := p.stoppable(ctx, j.ref) // only the merge and its wait use it
	defer end()
	last := &cinderline.LastStep{Step: "publish", Issue: j.ref}
	var pr forge.PullRequest
	var conflicts []string
	var unchanged bool
	var found []workspace.Secret
	for attempt, wait := 1, publishBackoff; ; attempt, wait = attempt+1, wait*2 {
		var err error
		if conflicts, unchanged, pr, found, err = p.attempt(ctx, j, title, step); err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, workspace.ErrSecret) {
			// Not tried again: the scan would find the same commits. The
			// clone stays as it is (decision 2026-11-17-open-questions-answered).
			log.Warn("push stopped by the secret scan", "err", err)
			last.Outcome, last.Secrets = "secret", stepSecrets(found)
			setError(last, err)
			last.Commit = p.head(ctx, j)
			return last, nil
		}
		if ci := (*workspace.CIFilesError)(nil); errors.As(err, &ci) {
			// Not tried again either: the guard would find the same files
			// (app decision 2026-11-29-ci-files-push-guard).
			log.Warn("push stopped by the CI files guard", "err", err)
			last.Outcome, last.Secrets = "ci_files", stepSecrets(found)
			setError(last, err)
			last.Commit, last.CIFiles = &ci.Commit, ci.Paths
			return last, nil
		}
		// Not tried again: the forge refuses the push until it moves or a
		// person chooses (app decision 2026-12-02-diverged-branch-choices),
		// and a clone off the issue's branch stays there (CLR-574).
		if attempt == publishAttempts || errors.As(err, new(*workspace.DivergedError)) || errors.As(err, new(*workspace.OffBranchError)) {
			last.Outcome = "failed"
			setError(last, err)
			last.Commit = p.head(ctx, j)
			return last, nil
		}
		log.Warn("publish failed, trying again", "attempt", attempt, "retry_in", wait, "err", err)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
	last.Commit, last.Secrets = p.head(ctx, j), stepSecrets(found)
	if unchanged {
		last.Outcome = "unchanged"
		return last, nil
	}
	last.Outcome = "published"
	if step.PushOnly {
		if diff != nil {
			last.CompareURL = ptr(j.fg.CompareURL(diff.Start, j.branch))
			last.Diff = &cinderline.Diff{Files: diff.Files, Insertions: diff.Insertions, Deletions: diff.Deletions, Commits: diff.Commits}
		}
		return last, nil
	}
	last.PullRequest, last.Conflicts = &pr.URL, conflicts
	if otherTarget(pr.Target, j.base) {
		if step.Merge {
			last.Merge = ptr("failed")
		}
		last.Reason, last.ReasonCode, last.ReasonValues = baseChanged(pr.Target, j.base)
		return last, nil
	}
	if step.Description != "" && pr.AlreadyOpen {
		// Over a person's own edits, and never failing the publish (decision
		// 2026-12-22-open-pull-request-descriptions).
		if err := j.fg.SetBody(ctx, pr, pullRequestBody(j.ref, step.Description)); err != nil {
			log.Warn("description of the open pull request not updated", "pull_request", pr.URL, "err", err)
		}
	}
	if !step.Merge {
		return last, nil
	}
	if stopped(sctx) {
		log.Info("stopped during the publish, merge not asked for", "pull_request", pr.URL)
		return last, nil
	}
	if len(conflicts) > 0 {
		last.Merge = ptr("failed") // a conflicted pull request cannot merge
		// The files only (CLR-245): the merge agent's report went to the app as its resolve step's report.
		last.Reason, last.ReasonCode, last.ReasonValues = conflictReason(j.base, conflicts)
		return last, nil
	}
	var direct *forge.PullRequest // the pull request the runner merges itself once its checks passed
	// The wait counts from here, over the ask, the unprotected wait and
	// every look, so a slow forge cannot hold the project past its merge
	// wait (CLR-465).
	deadline := now().Add(j.mergeWait)
	err := j.fg.RequestMerge(ctx, pr, false)
	if forge.NotMergeable(err) {
		cf, updated := p.updateUnmergeable(ctx, j, last, pr, err)
		if cf != nil {
			last.Merge, last.Conflicts = ptr("failed"), cf.files
			last.Reason, last.ReasonCode, last.ReasonValues = conflictReason(j.base, cf.files)
			return last, nil
		}
		if updated && !stopped(sctx) {
			err = j.fg.RequestMerge(ctx, pr, false)
		}
	}
	if forge.NotMergeable(err) {
		// Pending without a reason: the app moves the issue to Review, whose
		// upkeep asks again (CLR-552).
		log.Warn("merge not taken: the pull request is not mergeable yet, the review upkeep asks again", "pull_request", pr.URL, "commit", deref(last.Commit), "err", err)
		p.setOwed(j.ref, true)
		last.Merge = ptr(string(forge.MergePending))
		return last, nil
	}
	if errors.Is(err, forge.ErrNoAutoMerge) {
		log.Info("the forge does not merge by itself, the runner merges once the checks passed", "pull_request", pr.URL)
		direct = &pr
	} else if err != nil {
		mergeRefused(last, pr.URL, err)
		return last, nil
	}
	log.Info("waiting for the merge", "pull_request", pr.URL)
	merged := lap(&j.clock.mergeWait)
	state, refused, err := p.awaitMerge(sctx, j.fg, j.branch, j.base, deref(last.Commit), deadline, direct)
	merged()
	if stopped(sctx) {
		log.Info("stopped during the publish, merge not waited for", "pull_request", pr.URL)
		last.Merge = ptr(string(forge.MergePending))
		return last, nil
	}
	if forge.Permanent(err) {
		// An error, not a reason: the app sends a reason back to the agent,
		// who cannot fix the forge's permissions (CLR-366).
		log.Warn("merge status not readable, merge not waited for", "pull_request", pr.URL, "err", err)
		r, v := forge.Refusal(err)
		last.Merge, last.Error = ptr(string(forge.MergePending)), ptr("The runner cannot read the pull request's merge status: "+r)
		last.ErrorCode, last.ErrorValues = "merge_status_unreadable", text.Values{"status": v["status"], "error": r}
		return last, nil
	}
	if err != nil {
		return nil, err
	}
	if refused != nil {
		mergeRefused(last, pr.URL, refused)
		return last, nil
	}
	last.Merge = ptr(string(state.State))
	switch {
	case state.State == forge.MergeFailed:
		log.Info("CI failed", "pull_request", pr.URL, "checks", len(state.Failed))
		last.Checks = failedChecks(sctx, j.fg, log, state.Failed)
	case state.Unscheduled != "":
		// At the limit, the forge gave up on the merge it was meant to do
		// (CLR-245).
		last.Reason = ptr("The forge dropped the scheduled merge without merging: " + state.Unscheduled)
		last.ReasonCode, last.ReasonValues = state.UnscheduledCode.Code, state.UnscheduledCode.Values
	}
	return last, nil
}

// updateUnmergeable finds out why the forge says that pr, whose head
// publishStep just pushed, is not mergeable, and logs it: it conflicts with
// the base, which moved since (cf), it was behind it, so the base is merged
// in and pushed (updated), or neither, and the cause is the forge's own
// check. A failure on the way only logs: the review upkeep pushes the clone
// and tries again.
func (p *Project) updateUnmergeable(ctx context.Context, j *job, last *cinderline.LastStep, pr forge.PullRequest, refusal error) (cf *conflict, updated bool) {
	log := p.Log.With("project", p.Config.Key, "issue", j.ref, "pull_request", pr.URL, "base", j.base, "commit", deref(last.Commit))
	cf, err := updateBranch(ctx, p.Workspace, j.ref, j.dir, j.base, leadAuthor(j.team), j.isolate)
	if cf != nil {
		log.Info("not mergeable: the base moved and conflicts", "conflicts", cf.files, "err", refusal)
		return cf, false
	}
	var head string
	if err == nil {
		head, err = p.Workspace.Head(ctx, j.dir)
	}
	if err == nil && head == deref(last.Commit) {
		log.Info("not mergeable: current with the base, so the forge's own check is slow or failed", "err", refusal)
		return nil, false
	}
	if err == nil {
		_, err = p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed)
	}
	if err != nil {
		log.Warn("not mergeable, and the base not merged in", "err", err)
		return nil, false
	}
	log.Info("not mergeable: the base moved, merged in and pushed", "head", head, "err", refusal)
	last.Commit = &head
	return nil, true
}

// setOwed sets whether ref's merge is still to be asked for.
func (p *Project) setOwed(ref string, owed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !owed {
		delete(p.owed, ref)
		return
	}
	if p.owed == nil {
		p.owed = map[string]bool{}
	}
	p.owed[ref] = true
}

// owes says whether ref's merge is still to be asked for.
func (p *Project) owes(ref string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owed[ref]
}

// mergedPullRequest is the page of the branch's newest pull request, and
// the clone's head, when the forge merged that pull request with the
// clone's head as its own and the base holds all of the clone's files; ""
// when not, or when any of it cannot be read, which leaves the publish, or
// a pause's push, as before. The forge's head alone proves nothing: Forgejo
// reports a merged pull request's head as that of the live branch of its
// name, which the push before the check made again with new work (CLR-425).
func (p *Project) mergedPullRequest(ctx context.Context, j *job) (url, head string) {
	head, err := p.Workspace.Head(ctx, j.dir)
	if err != nil {
		return "", ""
	}
	s, err := j.fg.MergeState(ctx, j.branch, j.base, false)
	if err != nil {
		p.Log.Warn("merge status not read before the push", "project", p.Config.Key, "issue", j.ref, "err", err)
		return "", ""
	}
	if s.State != forge.MergeMerged || s.Head == "" || !sameCommit(s.Head, head) {
		return "", ""
	}
	in, err := p.Workspace.InBase(ctx, j.dir, j.base)
	if err != nil {
		p.Log.Warn("base not compared before the push", "project", p.Config.Key, "issue", j.ref, "err", err)
	}
	if !in {
		return "", ""
	}
	return s.URL, head
}

// sinceStart reports whether the clone's last commit has the start
// commit's files, and the diff from it; without a start, the base's files
// as a publish compares them, and no diff.
func (p *Project) sinceStart(ctx context.Context, j *job) (bool, *workspace.Diff, error) {
	if j.start == "" {
		same, err := p.Workspace.SameTree(ctx, j.dir, j.base)
		return same, nil, err
	}
	d, err := p.Workspace.Diff(ctx, j.dir, j.start)
	return d.Files == 0, &d, err
}

// attempt is one try of the publish: the base merge, the check whether the
// branch's files differ from the base's, the push and the pull request;
// with push_only, or for a pull request with another target (findOther),
// the push only. An unchanged branch goes back to the head
// from before the base merge: the merge commit it just made is in no remote
// branch, and the next tidy would push the branch back to the forge
// (decision 2026-12-17-unchanged-publish-unstrands).
func (p *Project) attempt(ctx context.Context, j *job, title string, step cinderline.Step) (conflicts []string, unchanged bool, pr forge.PullRequest, found []workspace.Secret, err error) {
	if step.PushOnly {
		found, err = p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed)
		return nil, false, pr, found, err
	}
	// Before OpenPullRequest too: a forge takes one pull request per target,
	// so it would open a second one.
	pr, other, lookup := p.findOther(ctx, j.fg, j.ref, j.base)
	if other || lookup != nil {
		// Not known counts as another: the work is pushed, without the base.
		found, err = p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed)
		return nil, false, pr, found, cmp.Or(err, lookup)
	}
	var head string
	if head, err = p.Workspace.Head(ctx, j.dir); err != nil {
		return nil, false, pr, nil, err
	}
	// Branch protection may block outdated pull requests.
	if conflicts, err = p.Workspace.MergeBase(ctx, j.dir, j.base, leadAuthor(j.team), j.isolate); err != nil {
		return nil, false, pr, nil, err
	}
	// Files, not history: a squash or rebase merge never makes the branch an
	// ancestor of the base (CLR-367).
	if unchanged, err = p.Workspace.SameTree(ctx, j.dir, j.base); err != nil {
		return conflicts, unchanged, pr, nil, err
	}
	if unchanged {
		if err := p.Workspace.Reset(ctx, j.dir, head); err != nil {
			return nil, false, pr, nil, err
		}
		return conflicts, true, pr, nil, nil
	}
	// Built here from the ref, never passed in, so the push can never target the base.
	if found, err = p.push(ctx, j.dir, j.branch, j.base, j.ciAllowed); err != nil {
		return nil, false, pr, found, err
	}
	pr, err = j.fg.OpenPullRequest(ctx, forge.PullRequestInput{Branch: j.branch, Base: j.base, Title: title, Body: pullRequestBody(j.ref, cmp.Or(step.Description, j.body))})
	return conflicts, false, pr, found, err
}

// awaitMerge polls the branch's pull request every mergeEvery until it is
// merged or closed, or its CI failed on head, the commit the run pushed
// ("": unknown, any head), and no other check of it still runs, so one
// report holds every failure; a failure on another head is an earlier
// push's (CLR-201). Once the clock passes deadline — the wait's limit from
// when the merge was asked for, so the time the forge itself takes in the
// ask and in a poll counts (CLR-465) — it is failed when CI failed on
// head, else pending. A failed poll is logged and tried again, except a
// permanent one (forge.Permanent), which ends the wait as err.
//
// With direct, the forge merges nothing by itself: awaitMerge first waits
// unprotectedWait, so CI has started, and asks the forge to merge direct
// once head is pending with no check running or failed and nothing
// scheduled. refused is the forge's refusal of that merge, not tried again.
func (p *Project) awaitMerge(ctx context.Context, fg forge.Forge, branch, base, head string, deadline time.Time, direct *forge.PullRequest) (state forge.PullState, refused, err error) {
	if direct != nil {
		if err := sleep(ctx, unprotectedWait); err != nil {
			return forge.PullState{}, nil, err
		}
	}
	for {
		state, err := fg.MergeState(ctx, branch, base, false)
		failed := err == nil && state.State == forge.MergeFailed && sameCommit(state.Head, head)
		switch {
		case ctx.Err() != nil:
			return forge.PullState{}, nil, ctx.Err()
		case forge.Permanent(err):
			return forge.PullState{}, nil, err // a retry gets the same answer (CLR-366)
		case err != nil:
			p.Log.Warn("merge not checked, trying again", "project", p.Config.Key, "branch", branch, "err", err)
		case state.State == forge.MergeMerged || state.State == forge.MergeClosed:
			return state, nil, nil
		case failed && !state.Running:
			return state, nil, nil
		case direct != nil && state.Unscheduled != "" && sameCommit(state.Head, head):
			direct.Head = state.Head // not a newer push, whose checks nobody saw: GitHub refuses that one (CLR-598)
			err := fg.RequestMerge(ctx, *direct, true)
			switch {
			case err == nil:
				direct = nil
				continue // merged: look again now
			case ctx.Err() != nil:
				return forge.PullState{}, nil, ctx.Err()
			case !errors.Is(err, forge.ErrNoAutoMerge): // else the forge has not seen yet that it can merge
				return state, err, nil
			}
		}
		if !now().Before(deadline) {
			if failed {
				return state, nil, nil
			}
			// The forge's words on the merge it has dropped, when it has
			// any (CLR-245).
			return forge.PullState{State: forge.MergePending, Unscheduled: state.Unscheduled, UnscheduledCode: state.UnscheduledCode}, nil, nil
		}
		if err := sleep(ctx, mergeEvery); err != nil {
			return forge.PullState{}, nil, err
		}
	}
}

// mergeWait is proj's wait for a merge the publish step asked for; an
// app that names none (before CL-723) gets defaultMergeWait.
func mergeWait(proj cinderline.Project) time.Duration {
	if proj.MergeWaitMinutes <= 0 {
		return defaultMergeWait
	}
	return time.Duration(proj.MergeWaitMinutes) * time.Minute
}

// sameCommit says whether the forge's head is the commit pushed; pushed ""
// is unknown and taken as any head. Bitbucket names a head by a short hash.
func sameCommit(head, pushed string) bool {
	return pushed == "" || (head != "" && strings.HasPrefix(pushed, head))
}

// failedChecks is the forge's failed checks as the app takes them, the
// first cinderline.MaxChecks, each with forge.Log: the end of its log, else
// the forge's words on it. A log that cannot be read is logged, never
// failing the step (CLR-201).
func failedChecks(ctx context.Context, fg forge.Forge, log *slog.Logger, failed []forge.Check) []cinderline.FailedCheck {
	out := []cinderline.FailedCheck{}
	for _, c := range failed[:min(len(failed), cinderline.MaxChecks)] {
		l, code, err := forge.Log(ctx, fg, c)
		if err != nil && ctx.Err() == nil {
			log.Warn("CI log not read, the check is sent with the forge's text", "check", c.Name, "err", err)
		}
		out = append(out, cinderline.FailedCheck{Name: c.Name, Description: c.Description, URL: c.URL, Log: l,
			DescriptionCode: c.DescriptionCode.Code, DescriptionValues: c.DescriptionCode.Values, LogCode: code.Code, LogValues: code.Values})
	}
	return out
}

// mergeRefused reports on last that asking the forge to merge the pull
// request at url failed with err.
func mergeRefused(last *cinderline.LastStep, url string, err error) {
	last.Merge, last.Error = ptr("failed"), ptr("asking the forge to merge "+url+" failed: "+err.Error())
	last.ErrorCode, last.ErrorValues = "merge_request_failed", text.Values{"error": err.Error()}
	last.Reason, last.ReasonCode, last.ReasonValues = refusedMerge(err)
}

// refusedMerge is the reason of a merge the forge refused, in its own
// words, with its code and values; nil when err is no refusal (CLR-245).
func refusedMerge(err error) (*string, string, text.Values) {
	r, v := forge.Refusal(err)
	if r == "" {
		return nil, "", nil
	}
	return ptr("The forge refused to merge the pull request: " + r), "merge_refused", v
}

// conflictReason is the reason of a merge of with into the branch that
// conflicted in files, with its code and values.
func conflictReason(with string, files []string) (*string, string, text.Values) {
	f := strings.Join(files, ", ")
	return ptr("Merging the base branch " + with + " into the branch conflicts in: " + f), "base_conflicts", text.Values{"base": with, "files": f}
}

// head is the clone's commit; nil when unknown.
func (p *Project) head(ctx context.Context, j *job) *string {
	if h, err := p.Workspace.Head(ctx, j.dir); err == nil {
		return &h
	}
	return nil
}

// pullRequestTitle is the title of the issue's pull request.
func pullRequestTitle(ref, title string) string { return redact.String(ref + ": " + title) }

// pullRequestBody is the body of the issue's pull request; body is the pull
// request description or else the issue's text, both untrusted (decision
// 2026-12-22-pull-request-descriptions).
func pullRequestBody(ref, body string) string {
	return redact.String(strings.TrimSpace("Resolves " + ref + " in Cinderline.\n\n" + body))
}
