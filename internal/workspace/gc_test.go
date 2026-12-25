package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// gcWorld is a gitWorld whose repo volume is over git's clean-up limits, set
// low: a pack per fetch, and a commit from a deleted branch that no ref of
// it names but the agent's shared clone is on. All its objects are old.
func gcWorld(t *testing.T) (w *gitWorld, borrowed string) {
	w = newGitWorld(t)
	repoGit(t, w.other, "checkout", "--quiet", "-b", "gone")
	borrowed = commitFiles(t, w.other, map[string]string{"gone": "g"})
	repoGit(t, w.other, "push", "--quiet", "origin", "gone")
	fetch := func() {
		repoGit(t, w.repo, "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "fetch.unpackLimit=1",
			"fetch", "--quiet", "--prune", w.forge, "+refs/heads/*:refs/heads/*")
	}
	fetch()
	repoGit(t, w.clone, "checkout", "--quiet", "--detach", borrowed)
	repoGit(t, w.other, "checkout", "--quiet", "--detach", w.base)
	repoGit(t, w.other, "push", "--quiet", "origin", ":gone")
	for i := range 6 {
		commitFiles(t, w.other, map[string]string{"f" + strconv.Itoa(i): "f"})
		repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
		fetch()
	}
	// The limits of git before and since 2.54, whose clean-up is the geometric repack.
	for _, kv := range [][2]string{{"gc.auto", "1"}, {"gc.autoPackLimit", "2"}, {"maintenance.geometric-repack.auto", "-1"}} {
		repoGit(t, w.repo, "config", kv[0], kv[1])
	}
	objects, err := filepath.Glob(filepath.Join(w.repo, "objects", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range objects {
		age(t, p, 100*24*time.Hour)
	}
	return w, borrowed
}

func age(t *testing.T, p string, by time.Duration) {
	t.Helper()
	at := time.Now().Add(-by)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func packs(t *testing.T, w *gitWorld) int {
	t.Helper()
	p, err := filepath.Glob(filepath.Join(w.repo, "objects", "pack", "*.pack"))
	if err != nil {
		t.Fatal(err)
	}
	return len(p)
}

// CLR-612: git's clean-up of the repo volume is done when a fetch returns, as
// the container ends with it, and keeps an old object no ref names that a
// shared clone borrows.
func TestDockerFetchFinishesTheCleanUpAndKeepsBorrowedObjects(t *testing.T) {
	ctx := context.Background()
	for name, fetch := range map[string]func(*gitWorld) error{
		"from the forge": func(w *gitWorld) error { return w.d.Fetch(ctx) },
		"from a clone": func(w *gitWorld) error {
			return w.d.fetchFromClone(ctx, nil, w.dir, "+"+w.base+":refs/push/x")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, borrowed := gcWorld(t)
			before := packs(t, w)
			if err := fetch(w); err != nil {
				t.Fatal(err)
			}
			for _, running := range []string{"gc.pid", "objects/maintenance.lock"} {
				if _, err := os.Stat(filepath.Join(w.repo, running)); !os.IsNotExist(err) {
					t.Errorf("a clean-up still runs: %s is there (%v)", running, err)
				}
			}
			if after := packs(t, w); before < 6 || after > 2 { // the objects in use, and those no ref names
				t.Errorf("%d packs, %d after the fetch; want them combined", before, after)
			}
			repoGit(t, w.repo, "cat-file", "-e", borrowed+"^{commit}")
			repoGit(t, w.clone, "fsck", "--connectivity-only")
		})
	}
}

// CLR-612: a clean-up that was killed leaves its lock, on which git skips
// every later one without a word, and a half-written pack. Fetch removes
// both once old; not one that may be in use, nor a branch named like them.
func TestDockerFetchRemovesWhatAKilledCleanUpLeft(t *testing.T) {
	w, _ := gcWorld(t)
	repoGit(t, w.forge, "branch", "tmp_branch", "main")
	repoGit(t, w.repo, "update-ref", "refs/heads/tmp_branch", w.base)
	branch := filepath.Join(w.repo, "refs", "heads", "tmp_branch")
	age(t, branch, 2*time.Hour)
	left := func(name string, by time.Duration) string {
		p := filepath.Join(w.repo, filepath.FromSlash(name))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		age(t, p, by)
		return p
	}
	stale := []string{left("objects/maintenance.lock", 2*time.Hour), left("packed-refs.lock", 2*time.Hour), left("objects/pack/tmp_pack_old", 2*time.Hour)}
	fresh := left("objects/pack/tmp_pack_new", time.Minute)

	sh(t, t.TempDir(), initRepoScript, w.repo)
	for _, p := range stale {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", p, err)
		}
	}
	for _, p := range []string{fresh, branch} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed: %v", err)
		}
	}
	if err := w.d.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := packs(t, w); n > 2 {
		t.Errorf("%d packs after the fetch; want them combined", n)
	}
}
