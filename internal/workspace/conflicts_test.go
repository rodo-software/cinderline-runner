package workspace

import (
	"context"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// App decision 2026-12-22-watched-merge-problems: a trial merges the base
// into the forge's branch and names the files that conflict. The issue's own
// clone, with work not pushed and not committed, and the forge stay as they
// were.
func TestDockerConflicts(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"d é/f": "branch", "g": "branch"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, w.clone, map[string]string{"unpushed": "u"})
	repoGit(t, w.clone, "rm", "--quiet", "--cached", "README") // staged, and README untracked
	state := func() []string {
		return []string{repoGit(t, w.clone, "for-each-ref"), repoGit(t, w.clone, "rev-parse", "HEAD"), repoGit(t, w.clone, "status", "--porcelain"), repoGit(t, w.clone, "stash", "list")}
	}
	clone := state()
	try := func(want ...string) {
		t.Helper()
		forge := repoGit(t, w.forge, "for-each-ref")
		got, err := w.d.Conflicts(ctx, w.branch, "main")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Conflicts = %q, %v; want %q", got, err, want)
		}
		if now := state(); !reflect.DeepEqual(now, clone) {
			t.Errorf("the clone is %q after the trial, want %q", now, clone)
		}
		if now := repoGit(t, w.forge, "for-each-ref"); now != forge {
			t.Errorf("the forge has %q after the trial, want %q", now, forge)
		}
	}
	try() // current with the base

	commitFiles(t, w.other, map[string]string{"z": "z"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	try() // behind, and merges cleanly

	commitFiles(t, w.other, map[string]string{"d é/f": "base", "g": "base"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	try("d é/f", "g")

	// Git exits 1 for a missing branch, as for a conflict.
	if got, err := w.d.Conflicts(ctx, "cinderline/CSR-9", "main"); err == nil {
		t.Errorf("Conflicts of a branch the forge lacks = %q, want an error", got)
	}
}

// The trial follows the branch's .gitattributes, as a merge in a checkout
// does: a file both sides add to with merge=union is no conflict.
func TestDockerConflictsReadsTheBranchsAttributes(t *testing.T) {
	w := newGitWorld(t)
	probe := exec.Command("git", "-c", "attr.tree=HEAD", "check-attr", "merge", "log")
	probe.Dir = w.repo
	commitFiles(t, w.other, map[string]string{".gitattributes": "log merge=union\n", "log": "start\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	repoGit(t, w.other, "checkout", "--quiet", "-b", w.branch)
	commitFiles(t, w.other, map[string]string{"log": "start\nbranch\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD")
	repoGit(t, w.other, "checkout", "--quiet", "-")
	commitFiles(t, w.other, map[string]string{"log": "start\nbase\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")

	got, err := w.d.Conflicts(context.Background(), w.branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := probe.CombinedOutput(); !strings.Contains(string(out), "union") {
		t.Skip("this git does not know attr.tree (2.43); the runner's image does")
	}
	if len(got) > 0 {
		t.Errorf("Conflicts = %q, want none", got)
	}
}
