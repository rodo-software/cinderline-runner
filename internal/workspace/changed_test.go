package workspace

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// changed calls ChangedFiles and fails t unless it gives base and files.
func (w *gitWorld) changed(t *testing.T, when, dir, base string, files ...string) {
	t.Helper()
	got, list, err := w.d.ChangedFiles(context.Background(), dir, "main")
	if err != nil || got != base || !slices.Equal(list, files) {
		t.Errorf("%s: ChangedFiles = %s, %q, %v; want %s, %q", when, got, list, err, base, files)
	}
}

// CLR-631: the files of the whole branch, not only the last commit's, with a
// deleted file and both names of a renamed one, unquoted; and never those of
// a base that moved, also once it was merged in.
func TestDockerChangedFiles(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	repoGit(t, w.other, "checkout", "--quiet", "-B", "main")
	base := commitFiles(t, w.other, map[string]string{"edit": "1", "gone": "2", "old": "a file long enough\nto be seen\nas renamed\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "main")
	if err := w.d.FastForward(ctx, w.dir, "main", false); err != nil {
		t.Fatal(err)
	}
	w.changed(t, "nothing changed", w.dir, base)

	commitFiles(t, w.clone, map[string]string{"edit": "changed", "dir/a file": "new", "gone": ""})
	special := []string{"-dash", "a\ttab", `q"uo'te$(x)\`, "é"}
	for _, f := range special {
		commitFiles(t, w.clone, map[string]string{f: "s"})
	}
	repoGit(t, w.clone, "mv", "old", "renamed")
	repoGit(t, w.clone, "commit", "--quiet", "-m", "rename")
	want := append([]string{"dir/a file", "edit", "gone", "old", "renamed"}, special...)
	slices.Sort(want) // git's order: by bytes
	w.changed(t, "the whole branch", w.dir, base, want...)

	moved := commitFiles(t, w.other, map[string]string{"theirs": "t"})
	repoGit(t, w.other, "push", "--quiet", "origin", "main")
	if err := w.d.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	w.changed(t, "the base moved", w.dir, base, want...)
	if conflicts, err := w.d.MergeBase(ctx, w.dir, "main", "Team / Agent", false); err != nil || conflicts != nil {
		t.Fatalf("MergeBase = %q, %v", conflicts, err)
	}
	w.changed(t, "the base merged in", w.dir, moved, want...)

	// Refs the agent moved, and the clone left on another branch: the base is
	// the runner's own, the checked commit is HEAD.
	for _, ref := range []string{"refs/remotes/origin/main", "refs/heads/main"} {
		repoGit(t, w.clone, "update-ref", ref, "HEAD")
	}
	repoGit(t, w.clone, "replace", moved, w.base)
	repoGit(t, w.clone, "checkout", "--quiet", "--detach")
	w.changed(t, "refs moved by the agent", w.dir, moved, want...)
}

// CLR-631: without the base, or a commit it shares with the branch, there is
// no fact at all.
func TestDockerChangedFilesWithoutABase(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	if base, files, err := w.d.ChangedFiles(ctx, w.dir, "gone"); err == nil || base != "" || files != nil {
		t.Errorf("a base that is not there: %q, %q, %v; want an error only", base, files, err)
	}
	repoGit(t, w.clone, "checkout", "--quiet", "--orphan", "own")
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if base, files, err := w.d.ChangedFiles(ctx, w.dir, "main"); err == nil || base != "" || files != nil {
		t.Errorf("no common commit: %q, %q, %v; want an error only", base, files, err)
	}
}

// CLR-631: an entry of a comparison is compared the same way, and its clone
// gets no ref and no object for it.
func TestDockerChangedFilesOfAnIsolatedClone(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	newer := commitFiles(t, w.other, map[string]string{"newer": "n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	dir, _, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base, true)
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(filepath.Dir(w.clone), "CSR-3")
	commitFiles(t, clone, map[string]string{"mine": "m"})
	refs := repoGit(t, clone, "for-each-ref")

	w.changed(t, "an entry", dir, w.base, "mine")

	if got := repoGit(t, clone, "for-each-ref"); got != refs {
		t.Errorf("the clone's refs are %q, want them as they were, %q", got, refs)
	}
	if exec.Command("git", "-C", clone, "cat-file", "-e", newer).Run() == nil {
		t.Errorf("the clone holds %s, the base's newer commit", newer)
	}
}
