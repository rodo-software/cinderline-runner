// Package workspace defines Workspace, the git clones runs work in (prepare,
// commit, base merges, the Merge Resolver's checks, push), and Fake, its
// in-memory stand-in for tests.
package workspace

import "context"

// Workspace manages the per-issue clones of one project's repository. A clone
// is identified by the dir Prepare returns.
type Workspace interface {
	// InitBase gives a repository without any branch its base branch: one
	// empty root commit by the runner, pushed without force, and reports
	// whether it pushed one. A repository with branches but no base is an
	// error; one with base is left as it is.
	InitBase(ctx context.Context, base string) (bool, error)
	// Prepare makes or reuses the clone for branch, starting from start, or
	// base's tip when start is "", when the branch is new, and returns its
	// dir and the full hash the new branch started from; "": the branch
	// continues the remote's. A start the repository does not have is a
	// text.Error with code start_commit_missing (app decision
	// 2026-12-13-agent-comparisons). With isolate the clone holds the
	// history of its branch's start or head only, no other branch, and needs
	// no repo volume (decision 2026-12-15-comparison-entries point 7).
	Prepare(ctx context.Context, branch, base, start string, isolate bool) (dir, from string, err error)
	// Refresh is Prepare for a clone that is only read: it brings the clone
	// left from before to where a fresh one would be, in place, discarding
	// what it holds, and makes a fresh one when that fails.
	Refresh(ctx context.Context, branch, base string) (string, error)
	// Judge is Refresh for a judge of a comparison: it makes the clone a
	// checkout of start with each entry as one neutral commit on it under
	// its name, and nothing else (decision 2026-12-15-comparison-entries
	// point 8). Like an isolated clone it needs no repo volume. A start the
	// repository lacks is start_commit_missing, as in Prepare.
	Judge(ctx context.Context, branch, start string, entries []Entry) (string, error)
	// Commit commits everything left in dir, with author ("<team> / <agent>")
	// as author and committer, and reports whether there was anything to
	// commit. A merge with unresolved files is undone first, never
	// committed; unresolved files of anything else are an error. The files
	// of a repository inside the clone are committed as normal files, a
	// submodule of .gitmodules as a link (decision
	// 2026-12-24-nested-repositories-as-files).
	Commit(ctx context.Context, dir, author, message string) (bool, error)
	// MergeBase fetches and merges base into the clone's branch and returns
	// the conflicting files; none means the merge succeeded. A conflicted
	// merge is aborted, so the clone is as it was. A merge commit is author's.
	// An isolated clone (Prepare's isolate) fetches base and no other branch.
	MergeBase(ctx context.Context, dir, base, author string, isolate bool) ([]string, error)
	// IsAncestor reports whether commit ancestor is an ancestor of
	// descendant. A branch name other than the clone's own means the
	// remote's branch as last fetched.
	IsAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error)
	// SameTree reports whether the clone's last commit has the same files
	// as the remote's branch base as last fetched.
	SameTree(ctx context.Context, dir, base string) (bool, error)
	// InBase fetches base and reports whether merging it into the clone's
	// last commit would leave base's files as they are: all of the clone's
	// work is in base, also after a squash merge. It commits nothing.
	InBase(ctx context.Context, dir, base string) (bool, error)
	// Diff is what the clone's last commit changed since the commit start,
	// a full or abbreviated hash, and the commits since it.
	Diff(ctx context.Context, dir, start string) (Diff, error)
	// ChangedFiles returns the full hash of the merge base of the clone's
	// last commit and the remote's branch base as last fetched, and the paths
	// that differ between the two: a deleted file's, and both of a renamed
	// one. It reads base in the runner's copy of the repository, never from
	// the clone, whose refs an agent can move, and gives the clone nothing.
	// With an error the hash is "" unless only the paths failed.
	ChangedFiles(ctx context.Context, dir, base string) (from string, files []string, err error)
	// Clean reports whether the clone has nothing uncommitted or untracked
	// and no merge in progress.
	Clean(ctx context.Context, dir string) (bool, error)
	// Changed reports whether the clone's head is no longer head or the
	// clone is not Clean: a turn that began at head left it different.
	Changed(ctx context.Context, dir, head string) (bool, error)
	// ConflictMarkers reports whether a line of one of files starts with a
	// conflict marker ("<<<<<<< " or ">>>>>>> ").
	ConflictMarkers(ctx context.Context, dir string, files []string) (bool, error)
	// Reset aborts a merge in progress, moves the branch back to commit and
	// removes untracked files.
	Reset(ctx context.Context, dir, commit string) error
	// Log returns the one-line log of the commits on the clone's branch that
	// are not on base.
	Log(ctx context.Context, dir, base string) (string, error)
	// Push scans the commits of the clone's branch that no other remote
	// branch has for secrets and pushes the branch. It returns what the scan
	// found; one the runner knows stops the push with ErrSecret. A branch
	// that changes CI files against base, which are not as at allowed (the
	// commit a person allowed them at; "": none), is not pushed either: a
	// *CIFilesError (app decision 2026-11-29-ci-files-push-guard). A push
	// the forge refuses because its branch has commits the clone lacks is a
	// *DivergedError (app decision 2026-12-02-diverged-branch-choices). A
	// clone whose HEAD is not at the branch's commit is an *OffBranchError:
	// its work would not be in the push (CLR-574).
	Push(ctx context.Context, dir, branch, base, allowed string) ([]Secret, error)
	// PushTo is Push onto the branch to, forced with a lease on the full
	// commit hash lease when that is set: a person's choice for a diverged
	// branch. Onto the clone's own branch it pushes no head whose files
	// hold conflict markers, a *DivergedError that lists them; a lease that
	// no longer holds is a *DivergedError too. Onto any other branch it
	// pushes wherever the clone's HEAD is.
	PushTo(ctx context.Context, dir, branch, base, allowed, to, lease string) ([]Secret, error)
	// ForgeHead asks the forge for the commit branch is on; "": no such branch.
	ForgeHead(ctx context.Context, branch string) (string, error)
	// Head returns the commit the clone's branch is on.
	Head(ctx context.Context, dir string) (string, error)
	// Stranded lists the clones whose HEAD has commits that no remote
	// branch has: work never pushed, or not since its last commit
	// (decision 2026-11-07-publish-resilience), on whichever branch, a
	// detached HEAD named "" (CLR-458).
	Stranded(ctx context.Context) ([]Clone, error)
	// SaveBranches copies the clone's local branches with commits that no
	// remote branch and not the issue's own checked-out branch has into the
	// runner's copy of the repository, and returns the refs they are saved
	// under there: a side branch no push reaches, before its clone goes
	// (decision 2026-12-22-side-branches-saved).
	SaveBranches(ctx context.Context, dir string) ([]string, error)
	// Behind fetches once and lists the runner's branches on the remote
	// that base has moved past: not merged into base and without base's
	// head. The review timer makes a clone only for those.
	Behind(ctx context.Context, base string) ([]string, error)
	// Conflicts fetches and returns the files a merge of base into the
	// remote's branch conflicts in; none means it merges cleanly. It tries
	// the merge in the runner's copy of the repository: no clone is made or
	// touched, and nothing is committed or pushed.
	Conflicts(ctx context.Context, branch, base string) ([]string, error)
	// HighestTicket fetches and returns the highest n of a <KEY>-<n>, for any
	// of keys, that names a branch cinderline/<KEY>-<n> of the remote or
	// starts the title of a commit on base; 0: there is none, as in a
	// repository without branches. <KEY>-<n>.<m> counts as n. It makes and
	// touches no clone.
	HighestTicket(ctx context.Context, base string, keys []string) (int64, error)
	// List returns the dir of every issue's clone, with or without a note
	// or unpushed commits.
	List(ctx context.Context) ([]string, error)
	// Exists reports whether dir is still a clone.
	Exists(ctx context.Context, dir string) (bool, error)
	// Folder makes dir an empty folder the agent's user owns, without git:
	// the working folder of a project without a repository (decision
	// 2026-12-20-no-repository). With keep, a folder already at dir stays
	// as it is, and kept is true.
	Folder(ctx context.Context, dir string, keep bool) (kept bool, err error)
	// FastForward brings a clean clone up to the remote's branch; it fails
	// when the clone is not clean or the branch cannot fast-forward. An
	// isolated clone (Prepare's isolate) gets no other branch.
	FastForward(ctx context.Context, dir, branch string, isolate bool) error
	// Remove deletes the clone at dir.
	Remove(ctx context.Context, dir string) error
	// Free returns the bytes available where the clones are kept.
	Free(ctx context.Context) (int64, error)
}

// Diff is a branch against the commit it started from: Start's full hash,
// the files changed with the lines inserted and deleted, as git diff
// --shortstat counts them, and the commits since Start.
type Diff struct {
	Start                                 string
	Files, Insertions, Deletions, Commits int
}

// Clone is one per-issue clone and the branch it is on.
type Clone struct {
	Dir, Branch string
}
