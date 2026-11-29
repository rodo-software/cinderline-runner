package workspace

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// The CI files push guard (app decision 2026-11-29-ci-files-push-guard): a
// forge runs a pushed branch's workflows with the repository's secrets, so
// a branch that changes CI files is pushed only once a person allowed them.

// ciPaths are the CI files, as git pathspecs from the repository's root:
// the four folders, and the two files at the root.
var ciPaths = []string{".forgejo", ".gitea", ".github", ".gitlab", ".gitlab-ci.yml", "bitbucket-pipelines.yml"}

// ErrCIFiles is the error of a push the CI files guard refused.
var ErrCIFiles = errors.New("the branch changes CI files no person allowed, so it is not pushed")

// CIFilesError is a push the guard refused: the head it did not push and
// the CI files the branch changes against the base. It is ErrCIFiles.
type CIFilesError struct {
	Branch string
	Commit string
	Paths  []string
}

func (e *CIFilesError) Error() string {
	return "push " + e.Branch + ": " + ErrCIFiles.Error() + ": " + strings.Join(e.Paths, ", ")
}

func (e *CIFilesError) Is(target error) bool { return target == ErrCIFiles }

// allowedCommit is the form of a commit the app may name in
// ci_files_allowed: a full or abbreviated hexadecimal hash, never an option
// or a revision expression.
var allowedCommit = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// ciFiles checks head, a ref of the helper's clone, against base, a branch
// of the remote as last fetched. It returns the CI files the branch changes
// since its merge base with base, none when it changes none or they are as
// at allowed, the commit a person allowed ("": none). An allowed commit the
// helper's clone lacks allows nothing. It runs in the helper, never in the
// agent's clone, whose config the agent can write.
func (d *Docker) ciFiles(ctx context.Context, labels []string, base, head, allowed string) ([]string, error) {
	diff := func(args ...string) (string, error) {
		args = append([]string{"-C", RepoPath, "diff", "--no-ext-diff", "--no-textconv", "--no-renames"}, args...)
		return d.helperOutput(ctx, labels, false, false, append(append(args, "--"), ciPaths...)...)
	}
	// -z: names as they are, unquoted; --no-renames: both sides of a rename.
	out, err := diff("--name-only", "-z", "refs/heads/"+base+"..."+head)
	if err != nil || out == "" {
		return nil, err
	}
	files := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if !allowedCommit.MatchString(allowed) {
		return files, nil
	}
	_, err = d.helperOutput(ctx, labels, false, false, "-C", RepoPath, "rev-parse", "--verify", "--quiet", allowed+"^{commit}")
	if there, err := ExitedZero(err); !there || err != nil {
		return files, err
	}
	_, err = diff("--quiet", allowed, head)
	if same, err := ExitedZero(err); !same || err != nil {
		return files, err
	}
	return nil, nil
}
