package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// CL-771: two entries of a comparison prepared with the same abbreviated
// start commit, while the base gains commits before, between and after
// them, both start from that commit and report its full hash; neither
// branch the forge gets holds a newer base commit. A continued branch is
// continued, start or not.
func TestDockerPrepareFromAStartCommit(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	start := w.base[:7]
	var moved []string
	moveBase := func(file string) {
		moved = append(moved, commitFiles(t, w.other, map[string]string{file: file}))
		repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	}
	moveBase("before")
	for _, ref := range []string{"CSR-1", "CSR-2"} {
		branch, clone := "cinderline/"+ref, filepath.Join(filepath.Dir(w.clone), ref)
		dir, from, err := w.d.Prepare(ctx, branch, "main", start)
		if err != nil || from != w.base {
			t.Fatalf("Prepare(%s) = %q, %v; want the start's full hash %s", ref, from, err, w.base)
		}
		if head := repoGit(t, clone, "rev-parse", "HEAD"); head != w.base {
			t.Errorf("%s starts at %s, want %s", ref, head, w.base)
		}
		commitFiles(t, clone, map[string]string{ref: ref})
		if _, err := w.d.Push(ctx, dir, branch, "main", ""); err != nil {
			t.Fatal(err)
		}
		moveBase(ref + "-after")
	}
	for _, c := range moved {
		if got := repoGit(t, w.forge, "branch", "--contains", c, "--list", "cinderline/*"); got != "" {
			t.Errorf("base commit %s is on %s", c, got)
		}
	}

	pushed := repoGit(t, w.forge, "rev-parse", "cinderline/CSR-1")
	if _, from, err := w.d.Prepare(ctx, "cinderline/CSR-1", "main", start); err != nil || from != "" {
		t.Fatalf("continued Prepare = %q, %v; want no start", from, err)
	}
	if head := repoGit(t, w.clone, "rev-parse", "HEAD"); head != pushed {
		t.Errorf("continued clone at %s, want the forge's %s", head, pushed)
	}
}

// CL-771: a start commit the repository does not have is the coded error
// start_commit_missing, naming it as the job gave it, and leaves no clone.
func TestDockerPrepareWithoutTheStartCommit(t *testing.T) {
	w := newGitWorld(t)
	_, _, err := w.d.Prepare(context.Background(), "cinderline/CSR-3", "main", "deadbee")
	if c := text.Of(err); c.Code != "start_commit_missing" || c.Values["commit"] != "deadbee" {
		t.Fatalf("Prepare = %v (%+v); want start_commit_missing for deadbee", err, c)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.clone), "CSR-3")); !os.IsNotExist(err) {
		t.Errorf("clone left behind: %v", err)
	}
	if _, _, err := w.d.Prepare(context.Background(), "cinderline/CSR-3", "main", "main"); err == nil {
		t.Error("a start that is no hash went to git")
	}
}

// CL-771: Diff counts files, lines and commits from the start commit, as
// git diff --shortstat, which finds a renamed file, and rev-list --count do.
func TestDockerDiff(t *testing.T) {
	w := newGitWorld(t)
	commitFiles(t, w.clone, map[string]string{"a": "1\n2\n", "b": "x\n"})
	repoGit(t, w.clone, "mv", "README", "README.md") // one file renamed, not one deleted and one added
	repoGit(t, w.clone, "commit", "--quiet", "-m", "rename")
	want := Diff{Start: w.base, Files: 3, Insertions: 3, Commits: 2}
	if stat := repoGit(t, w.clone, "diff", "--shortstat", w.base+"..HEAD"); stat != "3 files changed, 3 insertions(+)" {
		t.Errorf("git says %q", stat)
	}
	for _, start := range []string{w.base[:9], w.base} {
		if got, err := w.d.Diff(context.Background(), w.dir, start); err != nil || got != want {
			t.Errorf("Diff(%s) = %+v, %v; want %+v", start, got, err, want)
		}
	}
}
