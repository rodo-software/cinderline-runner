package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// CLR-449: a clone whose .git/config sets core.fsmonitor, a filter driver
// for every file through .git/info/attributes and, through an include, one
// for .gitattributes, each a command that writes a marker: the runner's
// commit, status and fast-forward run none of them. The planted keys are
// gone from the clone's config, its other keys stay.
func TestDockerGitRunsNothingTheClonePlanted(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	marks := t.TempDir()
	mark := func(name string) string { return "touch '" + filepath.Join(marks, name) + "'" }
	repoGit(t, w.clone, "config", "core.fsmonitor", mark("fsmonitor")+" #")
	repoGit(t, w.clone, "config", "filter.info.clean", mark("info-clean")+"; cat")
	repoGit(t, w.clone, "config", "filter.info.smudge", mark("info-smudge")+"; cat")
	repoGit(t, w.clone, "config", "include.path", "planted")
	repoGit(t, w.clone, "config", "user.name", "Kept")
	repoGit(t, w.clone, "config", "--file", filepath.Join(w.clone, ".git", "planted"), "filter.tree.clean", mark("tree-clean")+"; cat")
	for p, content := range map[string]string{
		".git/info/attributes": "* filter=info\n",
		".gitattributes":       "* filter=tree\n",
		"work":                 "w\n",
	} {
		if err := os.WriteFile(filepath.Join(w.clone, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: work"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	if clean, err := w.d.Clean(ctx, w.dir); !clean || err != nil {
		t.Fatalf("Clean = %v, %v", clean, err)
	}
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "checkout", "--quiet", "-b", "csr-1", "origin/"+w.branch)
	person := commitFiles(t, w.other, map[string]string{"person": "p"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/"+w.branch)
	if err := w.d.FastForward(ctx, w.dir, w.branch, false); err != nil {
		t.Fatal(err)
	}
	if head := repoGit(t, w.clone, "rev-parse", "HEAD"); head != person {
		t.Errorf("fast-forwarded to %s, want %s", head, person)
	}

	if ran, _ := os.ReadDir(marks); len(ran) > 0 {
		t.Errorf("the runner's git ran %d planted commands, the first %s", len(ran), ran[0].Name())
	}
	if got, _ := exec.Command("git", "-C", w.clone, "config", "--name-only", "--get-regexp", "^(core.fsmonitor|filter|include)").Output(); len(got) > 0 {
		t.Errorf("planted keys left: %q", got)
	}
	if got, _ := exec.Command("git", "config", "--file", filepath.Join(w.clone, ".git", "config"), "user.name").Output(); string(got) != "Kept\n" {
		t.Errorf("user.name = %q, want the clone's own Kept", got)
	}
}

// CLR-456: Stranded runs git in every clone without cleanConfig, so lazy
// fetch is off in its container: a clone with a planted promisor remote and
// a missing object of HEAD's history makes branch -r --contains walk into a
// lazy fetch, which runs remote.<name>.uploadpack. Nothing runs.
func TestDockerStrandedRunsNoLazyFetch(t *testing.T) {
	w := newGitWorld(t)
	runs := filepath.Dir(w.clone)
	mark := filepath.Join(t.TempDir(), "ran")
	plant := filepath.Join(runs, "CSR-9")
	repoGit(t, runs, "clone", "--quiet", w.forge, plant)
	repoGit(t, plant, "checkout", "--quiet", "-b", "cinderline/CSR-9", "origin/main")
	commitFiles(t, plant, map[string]string{"a": "a"})
	for _, kv := range [][2]string{
		{"extensions.partialClone", "x"},
		{"remote.x.promisor", "true"},
		{"remote.x.url", w.forge},
		{"remote.x.uploadpack", "touch '" + mark + "'; echo"},
	} {
		repoGit(t, plant, "config", kv[0], kv[1])
	}
	parent := repoGit(t, plant, "rev-parse", "HEAD~1")
	if err := os.Remove(filepath.Join(plant, ".git", "objects", parent[:2], parent[2:])); err != nil {
		t.Fatal(err)
	}

	if _, err := w.d.Stranded(context.Background()); err != nil {
		t.Fatalf("Stranded = %v", err)
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Errorf("Stranded ran the clone's planted uploadpack: %v", err)
	}
}

// CLR-458: Stranded lists every clone whose HEAD is in no remote branch,
// not only those on a cinderline/* branch: a clone the agent left on a
// branch of its own, or with a detached HEAD, holds work that a push of
// the issue's branch never reaches. Its branch is listed, empty when
// detached. A folder that is no clone is not listed.
func TestDockerStrandedSeesOtherBranchesAndDetachedHeads(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	runs := filepath.Dir(w.clone)

	// HEAD in a remote branch: no work of its own, nothing listed.
	if s, err := w.d.Stranded(ctx); err != nil || len(s) != 0 {
		t.Fatalf("Stranded = %+v, %v; want none at the base", s, err)
	}

	// Work on a branch of its own: listed with that branch.
	repoGit(t, w.clone, "checkout", "--quiet", "-b", "fix-login")
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: "fix-login"}}) {
		t.Errorf("Stranded = %+v, %v; want the fix-login clone", s, err)
	}

	// The same work with a detached HEAD: listed with no branch.
	repoGit(t, w.clone, "checkout", "--quiet", "--detach", "HEAD")
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: ""}}) {
		t.Errorf("Stranded = %+v, %v; want the detached clone", s, err)
	}

	// A folder that is no clone is left alone.
	if err := os.Mkdir(filepath.Join(runs, "stray"), 0o755); err != nil {
		t.Fatal(err)
	}
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: ""}}) {
		t.Errorf("Stranded = %+v, %v; want only the detached clone, the stray folder is no clone", s, err)
	}

	// Once the work is on the forge, the clone is no longer stranded.
	repoGit(t, w.clone, "push", "--quiet", "origin", "HEAD:refs/heads/work")
	if s, err := w.d.Stranded(ctx); err != nil || len(s) != 0 {
		t.Errorf("Stranded = %+v, %v; want none once the work is pushed", s, err)
	}
}

// A .git that is a file pointing elsewhere, or a folder that takes its
// config from another (commondir), is refused before git reads it.
func TestDockerGitRefusesAForeignGitDir(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, clone string){
		"gitfile": func(t *testing.T, clone string) {
			if err := os.Rename(filepath.Join(clone, ".git"), filepath.Join(clone, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(clone, ".git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"commondir": func(t *testing.T, clone string) {
			if err := os.WriteFile(filepath.Join(clone, ".git", "commondir"), []byte("."), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newGitWorld(t)
			plant(t, w.clone)
			if _, err := w.d.Head(context.Background(), w.dir); err == nil || !strings.Contains(err.Error(), "not the clone's own repository") {
				t.Errorf("Head = %v, want refused", err)
			}
		})
	}
}

// CLR-449: the runner's git in an entry's isolated clone runs without the
// repo volume, also in a runner started afresh, which knows it from the
// clone's marker; only the fetch of objects into it, through a repository
// of its own, mounts it. A shared clone's git keeps the repo volume, and a
// clone made shared again or removed loses the marker.
func TestDockerIsolatedCloneGitWithoutTheRepoVolume(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	var argvs [][]string
	record := func(d *Docker) {
		x := d.Exec
		d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
			argvs = append(argvs, argv)
			return x(ctx, env, argv...)
		}
	}
	record(w.d)
	const dir = "/runs/CSR-3"
	repoVolume := func(argv []string) bool { return slices.Contains(argv, "cinderline-CSR-repo:/repo:ro") }
	inClone := func(argv []string) bool {
		return slices.Contains(argv, "-w") && argv[slices.Index(argv, "-w")+1] == dir
	}
	check := func(when string) {
		t.Helper()
		n := 0
		for _, argv := range argvs {
			switch {
			case inClone(argv):
				n++
				if repoVolume(argv) {
					t.Errorf("%s: git in the entry's clone with the repo volume: %q", when, argv)
				}
				if slices.Contains(argv, "cinderline-CSR-runs:/runs") {
					t.Errorf("%s: git in the entry's clone with the whole runs volume: %q", when, argv)
				}
			case repoVolume(argv) && !slices.Contains(argv, objectsScript):
				if slices.Contains(argv, dir) {
					t.Errorf("%s: %q mounts the repo volume", when, argv)
				}
			}
		}
		if n == 0 {
			t.Errorf("%s: no git ran in the clone", when)
		}
		argvs = nil
	}

	if _, _, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base, true); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(w.clone), ".isolated", "CSR-3")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no marker: %v", err)
	}
	check("prepared")

	// A runner started afresh, which knows nothing of the clone yet.
	w.d = &Docker{Project: "CSR", Repository: w.forge, Exec: w.d.Exec}
	clone := filepath.Join(filepath.Dir(w.clone), "CSR-3")
	commitFiles(t, clone, map[string]string{"entry": "e"})
	if err := os.WriteFile(filepath.Join(clone, "left"), []byte("l"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.d.Commit(ctx, dir, "Team / Agent", "CSR-3: left"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	if _, err := w.d.Clean(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := w.d.Push(ctx, dir, "cinderline/CSR-3", "main", ""); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "checkout", "--quiet", "-b", "csr-3", "origin/cinderline/CSR-3")
	person := commitFiles(t, w.other, map[string]string{"person": "p"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/CSR-3")
	// isolate false: the marker alone keeps the fetch to the branch's head.
	if err := w.d.FastForward(ctx, dir, "cinderline/CSR-3", false); err != nil {
		t.Fatal(err)
	}
	if head := repoGit(t, clone, "rev-parse", "HEAD"); head != person {
		t.Errorf("fast-forwarded to %s, want %s", head, person)
	}
	if got := repoGit(t, clone, "for-each-ref", "--format=%(refname)"); got != "refs/heads/cinderline/CSR-3\nrefs/remotes/origin/cinderline/CSR-3\nrefs/remotes/origin/main" {
		t.Errorf("refs %q", got)
	}
	check("after a restart")

	if _, err := w.d.Head(ctx, w.dir); err != nil {
		t.Fatal(err)
	}
	if !repoVolume(argvs[len(argvs)-1]) {
		t.Errorf("a shared clone's git without the repo volume: %q", argvs[len(argvs)-1])
	}

	if _, _, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("a shared clone keeps the marker: %v", err)
	}
	if _, _, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base, true); err != nil {
		t.Fatal(err)
	}
	if err := w.d.Remove(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("a removed clone keeps the marker: %v", err)
	}
}
