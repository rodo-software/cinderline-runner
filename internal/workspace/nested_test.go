package workspace

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// nest makes a repository of the agent's at name in the clone, with files,
// committed in it or not.
func nest(t *testing.T, clone, name string, committed bool, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(clone, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	repoGit(t, dir, "init", "--quiet")
	if committed {
		commitFiles(t, dir, files)
		return dir
	}
	for p, content := range files {
		writeFile(t, dir, p, content)
	}
	return dir
}

// committed is the mode of each path in the clone's last commit.
func committed(t *testing.T, clone string) map[string]string {
	t.Helper()
	modes := map[string]string{}
	for _, e := range strings.Split(strings.TrimSuffix(repoGit(t, clone, "ls-tree", "-r", "-z", "HEAD"), "\x00"), "\x00") {
		info, p, _ := strings.Cut(e, "\t")
		modes[p] = info[:6]
	}
	return modes
}

// CLR-588: the files of every repository an agent left inside the clone are
// committed as the clone's own, whatever its .git is and wherever it lies,
// and nothing its config names runs. Submodules of .gitmodules stay links.
func TestDockerCommitTakesNestedRepositoriesAsFiles(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	one := map[string]string{"f": "1\n"}
	const odd = "-c od,d \"é\n x" // a leading dash, a comma, a quote, a newline
	commitFiles(t, w.clone, map[string]string{".gitignore": "*.log\n/ignored/\n"})

	// Links the agent committed itself: one still a repository, with work in
	// it since, one whose .git is gone, one without its files.
	linked := nest(t, w.clone, "linked", true, one)
	nest(t, w.clone, "unlinked", true, one)
	nest(t, w.clone, "gone", true, one)
	// A submodule, listed.
	sub := nest(t, w.clone, "sub", true, one)
	nest(t, sub, "own", false, one)
	writeFile(t, w.clone, ".gitmodules", "[submodule \"s\"]\n\tpath = sub\n\turl = https://example.com/s.git\n")
	repoGit(t, w.clone, "add", "--all")
	repoGit(t, w.clone, "commit", "--quiet", "-m", "links")
	for _, p := range []string{"linked", "unlinked", "gone", "sub"} {
		if got := committed(t, w.clone)[p]; got != "160000" {
			t.Fatalf("the agent's commit has %s as %q; the case needs a link", p, got)
		}
	}
	writeFile(t, linked, "f", "2\n")
	if err := errors.Join(os.RemoveAll(filepath.Join(w.clone, "unlinked", ".git")), os.RemoveAll(filepath.Join(w.clone, "gone")),
		os.Mkdir(filepath.Join(w.clone, "gone"), 0o755)); err != nil {
		t.Fatal(err)
	}

	unborn := nest(t, w.clone, "testdata/unborn", false, map[string]string{"f": "1\n", "x.log": "l\n"})
	nest(t, unborn, "deep", true, one)
	nest(t, filepath.Join(unborn, "deep"), "deeper", false, one)
	nest(t, w.clone, odd, true, one)
	nest(t, w.clone, "ignored/r", true, one)
	nest(t, w.clone, "nofiles", false, nil)
	// A .git that is a file.
	repoGit(t, w.clone, "worktree", "add", "--quiet", "--detach", filepath.Join(w.clone, "tree"), w.base)
	// Symlinks out of the clone, to a repository and to a folder with one.
	outside := t.TempDir()
	nest(t, outside, "r", true, map[string]string{"outside": "o\n"})
	if err := errors.Join(os.Symlink(outside, filepath.Join(w.clone, "out")), os.Symlink(filepath.Join(outside, "r"), filepath.Join(w.clone, "out-r"))); err != nil {
		t.Fatal(err)
	}

	// Commands in the config and hooks of the agent's repositories.
	marks := t.TempDir()
	for i, dir := range []string{linked, unborn, filepath.Join(w.clone, odd)} {
		mark := "touch '" + filepath.Join(marks, string(rune('a'+i)))
		repoGit(t, dir, "config", "core.fsmonitor", mark+"-fsmonitor' #")
		repoGit(t, dir, "config", "filter.x.clean", mark+"-clean'; cat")
		writeFile(t, dir, ".git/info/attributes", "* filter=x\n")
		if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\n"+mark+"-hook'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: work"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	want := map[string]string{
		"README": "100644", ".gitignore": "100644", ".gitmodules": "100644",
		"linked/f": "100644", "unlinked/f": "100644", "gone": "160000", "sub": "160000",
		"testdata/unborn/f": "100644", "testdata/unborn/deep/f": "100644", "testdata/unborn/deep/deeper/f": "100644",
		odd + "/f": "100644", "tree/README": "100644", "out": "120000", "out-r": "120000",
	}
	if got := committed(t, w.clone); !maps.Equal(got, want) {
		t.Errorf("committed %q\nwant %q", got, want)
	}
	if got := repoGit(t, w.clone, "show", "HEAD:linked/f"); got != "2" {
		t.Errorf("linked/f = %q, want what is in the folder", got)
	}
	if ran, _ := os.ReadDir(marks); len(ran) > 0 {
		t.Errorf("%d planted commands ran, the first %s", len(ran), ran[0].Name())
	}

	// A later turn still has its repository, and what it adds there is
	// committed too. A repository without files blocks nothing.
	if got := repoGit(t, linked, "rev-list", "--count", "HEAD"); got != "1" {
		t.Errorf("the agent's repository has %s commits, want it as it was", got)
	}
	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: nothing"); ok || err != nil {
		t.Errorf("Commit with nothing new = %v, %v", ok, err)
	}
	writeFile(t, linked, "later", "l\n")
	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: more"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	if got := committed(t, w.clone)["linked/later"]; got != "100644" {
		t.Errorf("linked/later = %q, want it committed", got)
	}

	// The next run gets a fresh clone with the files.
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.d.Prepare(ctx, w.branch, "main", "", false); err != nil {
		t.Fatalf("the next run's Prepare = %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.clone, "testdata/unborn/deep/deeper/f")); err != nil {
		t.Errorf("the next run lacks the files: %v", err)
	}
	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: next"); ok || err != nil {
		t.Errorf("the next run's Commit = %v, %v", ok, err)
	}
}

// CLR-588: the push checks see the files of a nested repository, a known
// secret and one that lies at a CI folder.
func TestDockerPushChecksNestedRepositories(t *testing.T) {
	redact.Add("git token", knownToken)
	ctx := context.Background()
	w := newGitWorld(t)
	nest(t, w.clone, ".github", true, map[string]string{"workflows/ci.yml": "on: push\n"})
	if _, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: ci"); err != nil {
		t.Fatal(err)
	}
	var ci *CIFilesError
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); !errors.As(err, &ci) || !slices.Equal(ci.Paths, []string{".github/workflows/ci.yml"}) {
		t.Errorf("Push = %v, want the CI file refused", err)
	}
	nest(t, w.clone, "testdata/r", true, map[string]string{"env": "TOKEN=" + knownToken + "\n"})
	if _, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: secret"); err != nil {
		t.Fatal(err)
	}
	found, err := w.d.Push(ctx, w.dir, w.branch, "main", "")
	if !errors.Is(err, ErrSecret) || len(found) != 1 || found[0].Path != "testdata/r/env" {
		t.Errorf("Push = %+v, %v; want the secret in testdata/r/env", found, err)
	}
}

// CLR-588: a repository a resolver left goes with its undone merge, so the
// next commit does not take its files.
func TestDockerResetRemovesANestedRepository(t *testing.T) {
	w := newGitWorld(t)
	dir := nest(t, w.clone, "r", true, map[string]string{"f": "1\n"})
	if err := w.d.Reset(context.Background(), w.dir, w.base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the resolver's repository is still there: %v", err)
	}
}
