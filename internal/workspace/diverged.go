package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// A branch the forge refused as non-fast-forward (app decision
// 2026-12-02-diverged-branch-choices): the runner reports both sides and
// pushes again only once the forge moved or a person chose what to keep.

// maxDiverged is the most commits of each side, and files with conflict
// markers, a fact lists.
const maxDiverged = 50

// DivergedError is a push the forge refused because its branch has commits
// the runner's head lacks, or a push of such a head this workspace refused
// for its conflict markers. Local and Forge are full hashes.
type DivergedError struct {
	Branch, Local, Forge string
	LocalOnly, ForgeOnly []Commit // newest first, the first maxDiverged each
	Markers              []string // the head's files with conflict markers, the first maxDiverged
}

func (e *DivergedError) Error() string {
	return fmt.Sprintf("push %s: the branch diverged from the forge's: %d commits of %s and %d of the forge's %s are not on the other side", e.Branch, len(e.LocalOnly), short(e.Local), len(e.ForgeOnly), short(e.Forge))
}

// Commit is one commit the other side lacks; Same says the other side has
// the same change (git log --cherry-mark's "="). Subject is untrusted.
type Commit struct {
	SHA, Subject string
	Same         bool
}

func short(sha string) string { return sha[:min(len(sha), 7)] }

// rejected is git push's mark of a ref the forge refused for its old value:
// non-fast-forward, fetch first, or a lease that no longer holds (stale info).
const rejected = "! [rejected]"

// markerArgs greps a tree for the first and last line git writes for a
// conflict, not its "=======", which also underlines a heading (decision
// 2026-12-23-heading-is-no-conflict-marker).
var markerArgs = []string{"grep", "-l", "-z", "-I", "-e", "^<<<<<<<", "-e", "^>>>>>>>"}

// diverged turns a push of head to branch that failed with pushErr into a
// *DivergedError when git said the forge refused it and the forge's branch,
// fetched now, is not in head; else it returns pushErr. It runs in the
// helper with repoMu held.
func (d *Docker) diverged(ctx context.Context, labels []string, branch, head string, pushErr error) error {
	var ce *CommandError
	if !errors.As(pushErr, &ce) || !strings.Contains(ce.Output, rejected) {
		return pushErr
	}
	if err := d.fetchBranch(ctx, labels, branch); err != nil {
		return pushErr
	}
	_, err := d.helperOutput(ctx, labels, false, false, "-C", RepoPath, "merge-base", "--is-ancestor", "refs/heads/"+branch, head)
	if in, err := ExitedZero(err); in || err != nil {
		return pushErr
	}
	e, err := d.divergence(ctx, labels, branch, head)
	if err != nil {
		return fmt.Errorf("%w (and its divergence not read: %v)", pushErr, err)
	}
	return e
}

// divergence reads the fact of head against the forge's branch as last
// fetched into the helper's clone.
func (d *Docker) divergence(ctx context.Context, labels []string, branch, head string) (*DivergedError, error) {
	git := func(args ...string) (string, error) {
		return d.helperOutput(ctx, labels, false, false, append([]string{"-C", RepoPath}, args...)...)
	}
	e := &DivergedError{Branch: branch}
	for _, h := range []struct {
		rev  string
		into *string
	}{{head, &e.Local}, {"refs/heads/" + branch, &e.Forge}} {
		out, err := git("rev-parse", "--verify", "--end-of-options", h.rev+"^{commit}")
		if err != nil {
			return nil, err
		}
		*h.into = strings.TrimSpace(out)
	}
	for _, side := range []struct {
		flag string
		into *[]Commit
	}{{"--left-only", &e.LocalOnly}, {"--right-only", &e.ForgeOnly}} {
		out, err := git("log", side.flag, "--cherry-mark", "--no-merges", fmt.Sprintf("-n%d", maxDiverged), "--format=%m%x09%h%x09%s", e.Local+"..."+e.Forge)
		if err != nil {
			return nil, err
		}
		*side.into = []Commit{}
		for line := range strings.Lines(out) {
			if f := strings.SplitN(strings.TrimRight(line, "\n"), "\t", 3); len(f) == 3 {
				*side.into = append(*side.into, Commit{SHA: f[1], Subject: f[2], Same: f[0] == "="})
			}
		}
	}
	var err error
	e.Markers, err = d.markers(ctx, labels, e.Local)
	return e, err
}

// markers lists the files of commit's tree with a conflict marker line, the
// first maxDiverged.
func (d *Docker) markers(ctx context.Context, labels []string, commit string) ([]string, error) {
	out, err := d.helperOutput(ctx, labels, false, false, append(append([]string{"-C", RepoPath}, markerArgs...), commit)...)
	if found, err := ExitedZero(err); !found || err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		if len(files) < maxDiverged {
			files = append(files, strings.TrimPrefix(f, commit+":"))
		}
	}
	return files, nil
}

// ForgeHead asks the forge for the commit its branch is on; "" when it has
// no such branch.
func (d *Docker) ForgeHead(ctx context.Context, branch string) (string, error) {
	ref := "refs/heads/" + branch
	out, err := d.helperOutput(ctx, d.labels(strings.TrimPrefix(branch, name.Name+"/")), true, false, "ls-remote", d.Repository, ref)
	if err != nil {
		return "", err
	}
	// The pattern also matches refs that merely end in it.
	for line := range strings.Lines(out) {
		if sha, r, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && r == ref {
			return sha, nil
		}
	}
	return "", nil
}

// refuseMarkers is the *DivergedError of a head this workspace does not
// push for its conflict markers, against the forge's branch fetched now.
func (d *Docker) refuseMarkers(ctx context.Context, labels []string, branch, head string) error {
	if err := d.fetchBranch(ctx, labels, branch); err != nil {
		return err
	}
	e, err := d.divergence(ctx, labels, branch, head)
	if err != nil {
		return err
	}
	return e
}

// fetchBranch fetches the forge's branch into the helper's clone.
func (d *Docker) fetchBranch(ctx context.Context, labels []string, branch string) error {
	forge := "refs/heads/" + branch
	return d.helper(ctx, labels, true, false, "-C", RepoPath, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", d.Repository, "+"+forge+":"+forge)
}
