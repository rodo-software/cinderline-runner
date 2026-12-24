package workspace

import (
	"context"
	"errors"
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

// CLR-492: a clone that failed before its checkout, after git clone
// --no-checkout or after a bare git init, has an unborn HEAD and no commits
// of its own: it is not listed, so the next run may replace it. A clone git
// cannot read is still listed: its work is unknown, so it is kept.
func TestDockerStrandedSkipsHalfMadeClones(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	runs := filepath.Dir(w.clone)
	// As in the runner's bare clone, HEAD names a branch the remote lacks.
	repoGit(t, w.repo, "symbolic-ref", "HEAD", "refs/heads/none")
	half, empty := filepath.Join(runs, "CSR-8"), filepath.Join(runs, "CSR-9")
	repoGit(t, runs, "clone", "--quiet", "--shared", "--no-checkout", w.repo, half)
	repoGit(t, runs, "init", "--quiet", empty)
	for _, dir := range []string{half, empty} {
		if err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", "HEAD").Run(); err == nil {
			t.Fatalf("%s has a commit on HEAD; the case needs an unborn one", dir)
		}
	}
	if s, err := w.d.Stranded(ctx); err != nil || len(s) != 0 {
		t.Errorf("Stranded = %+v, %v; want no half-made clone", s, err)
	}

	head := commitFiles(t, w.clone, map[string]string{"a": "a"})
	if err := os.Remove(filepath.Join(w.clone, ".git", "objects", head[:2], head[2:])); err != nil {
		t.Fatal(err)
	}
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: w.branch}}) {
		t.Errorf("Stranded = %+v, %v; want the unreadable clone kept", s, err)
	}
}

// CLR-472 (audit CLR-455 finding 12), verified with real git: a branch
// squash-merged into the base, the forge deleting it, and a later run that
// changes no file. The publish's base merge makes a merge commit no remote
// branch has (the branch's tracking ref was pruned, and the squash commit
// does not hold the branch's history), the files are the base's, and the
// clone is stranded: the next tidy would push the branch back to the forge.
func TestAnUnchangedRunAfterASquashMergeLeavesTheCloneStranded(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	// The pull request squash-merges and the forge deletes the branch.
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "merge", "--quiet", "--squash", "origin/"+w.branch)
	repoGit(t, w.other, "commit", "--quiet", "-m", "squashed")
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	repoGit(t, w.other, "push", "--quiet", "origin", ":refs/heads/"+w.branch)
	// The later run changes no file: publish merges the base in and finds
	// the files the base's.
	head := repoGit(t, w.clone, "rev-parse", "HEAD")
	if _, err := w.d.MergeBase(ctx, w.dir, "main", "Team / Agent", false); err != nil {
		t.Fatal(err)
	}
	if same, err := w.d.SameTree(ctx, w.dir, "main"); err != nil || !same {
		t.Fatalf("SameTree = %v, %v; want the base's files, so the publish is unchanged", same, err)
	}
	if got := repoGit(t, w.clone, "rev-parse", "HEAD"); got == head {
		t.Fatal("the base merge made no commit; the finding needs one")
	}
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: w.branch}}) {
		t.Errorf("Stranded = %+v, %v; want the clone on %s, so tidying pushes it", s, err, w.branch)
	}
	// CLR-491: what tells keepWork not to push it when the clone goes.
	if in, err := w.d.InBase(ctx, w.dir, "main"); err != nil || !in {
		t.Errorf("InBase = %v, %v; want true", in, err)
	}
	if got, err := w.d.ForgeHead(ctx, w.branch); err != nil || got != "" {
		t.Errorf("ForgeHead = %q, %v; want no branch", got, err)
	}
}

// CLR-472, the fix for the finding above, in the variant where the forge
// keeps the branch: the unchanged publish puts the clone back on the head
// from before the base merge, a remote branch holds it, and Stranded does
// not list the clone, so tidying has nothing to push. (With the branch
// deleted, the head from before the merge is in no remote branch either and
// the clone stays stranded; there the guard in tidying holds it, see
// TestTidyLeavesAMergedPullRequestsBranchAlone.)
func TestTheUnchangedPublishUnstrandsTheClone(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	// The pull request squash-merges; the forge keeps the branch.
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "merge", "--quiet", "--squash", "origin/"+w.branch)
	repoGit(t, w.other, "commit", "--quiet", "-m", "squashed")
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	// The later run changes no file: publish merges the base in, finds the
	// files the base's, and goes back to the head from before the merge.
	head := repoGit(t, w.clone, "rev-parse", "HEAD")
	if _, err := w.d.MergeBase(ctx, w.dir, "main", "Team / Agent", false); err != nil {
		t.Fatal(err)
	}
	if same, err := w.d.SameTree(ctx, w.dir, "main"); err != nil || !same {
		t.Fatalf("SameTree = %v, %v; want the base's files, so the publish is unchanged", same, err)
	}
	if got := repoGit(t, w.clone, "rev-parse", "HEAD"); got == head {
		t.Fatal("the base merge made no commit; the fix needs one to undo")
	}
	if err := w.d.Reset(ctx, w.dir, head); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, w.clone, "rev-parse", "HEAD"); got != head {
		t.Errorf("head = %s, want %s from before the merge", got, head)
	}
	if s, err := w.d.Stranded(ctx); err != nil || len(s) != 0 {
		t.Errorf("Stranded = %+v, %v; want none, the head is on the forge's branch", s, err)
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

// CLR-475: Changed, on a clone with real git, from the head a turn began at.
// A file git ignores changes nothing, and Commit then has nothing to commit,
// so the runner's own commit after a sub-issue's turn never makes one.
func TestDockerChangedOnALocalClone(t *testing.T) {
	ctx := context.Background()
	write := func(t *testing.T, dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		turn func(t *testing.T, clone string)
		want bool
	}{
		{"nothing", func(*testing.T, string) {}, false},
		{"ignored file", func(t *testing.T, c string) { write(t, c, "build.log", "x") }, false},
		{"edit, not committed", func(t *testing.T, c string) { write(t, c, "README", "edited") }, true},
		{"edit, staged", func(t *testing.T, c string) { write(t, c, "README", "edited"); repoGit(t, c, "add", "README") }, true},
		{"untracked file", func(t *testing.T, c string) { write(t, c, "new", "n") }, true},
		{"commit", func(t *testing.T, c string) { commitFiles(t, c, map[string]string{"work": "w"}) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			commitFiles(t, w.clone, map[string]string{".gitignore": "*.log\n"})
			head, err := w.d.Head(ctx, w.dir)
			if err != nil {
				t.Fatal(err)
			}
			tc.turn(t, w.clone)
			if got, err := w.d.Changed(ctx, w.dir, head); got != tc.want || err != nil {
				t.Fatalf("Changed = %v, %v; want %v", got, err, tc.want)
			}
			committed, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1.1: part")
			if err != nil {
				t.Fatal(err)
			}
			// The runner commits exactly what made the turn changed, short of the agent's own commit.
			if tc.name != "commit" && committed != tc.want {
				t.Errorf("Commit = %v after Changed = %v", committed, tc.want)
			}
		})
	}
}

// CLR-502, verified with real git: a branch that is not checked out and has
// commits of its own is saved in the helper's clone and outlives the agent's
// clone, a pruning fetch and a later branch of the same name; it never
// reaches the forge. A branch without commits of its own is not saved.
func TestDockerSaveBranches(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	save := func(want ...string) {
		t.Helper()
		if got, err := w.d.SaveBranches(ctx, w.dir); err != nil || !slices.Equal(got, want) {
			t.Fatalf("SaveBranches = %q, %v; want %q", got, err, want)
		}
	}
	// The issue's own unpushed work is its caller's to push.
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	repoGit(t, w.clone, "branch", "same")
	save()
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	save()

	repoGit(t, w.clone, "checkout", "--quiet", "-b", "exp/one")
	first := commitFiles(t, w.clone, map[string]string{"b": "b"})
	repoGit(t, w.clone, "checkout", "--quiet", w.branch)
	if s, err := w.d.Stranded(ctx); err != nil || len(s) != 0 {
		t.Fatalf("Stranded = %+v, %v; the case needs a clone that is not stranded", s, err)
	}
	kept := "refs/kept/CSR-1/exp/one/"
	save(kept + first)
	save(kept + first) // again, as after a clone that could not be deleted

	if err := errors.Join(os.RemoveAll(w.clone), w.d.Fetch(ctx)); err != nil {
		t.Fatal(err)
	}
	repoGit(t, filepath.Dir(w.clone), "clone", "--quiet", "--shared", w.repo, w.clone)
	repoGit(t, w.clone, "checkout", "--quiet", "-b", w.branch, "origin/"+w.branch)
	repoGit(t, w.clone, "checkout", "--quiet", "-b", "exp/one")
	second := commitFiles(t, w.clone, map[string]string{"c": "c"})
	repoGit(t, w.clone, "checkout", "--quiet", w.branch)
	save(kept + second)
	if err := w.d.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{first, second} {
		if got := repoGit(t, w.repo, "rev-parse", kept+c+"^{commit}"); got != c {
			t.Errorf("%s = %s", kept+c, got)
		}
	}
	if refs := repoGit(t, w.forge, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "exp") {
		t.Errorf("the forge has %q", refs)
	}
}

// The issue's own branch is a side branch too while another is checked out;
// one whose commit cannot be read is an error, so the clone is kept.
func TestDockerSaveBranchesSavesTheIssuesBranchWhenNotCheckedOut(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	head := commitFiles(t, w.clone, map[string]string{"a": "a"})
	repoGit(t, w.clone, "checkout", "--quiet", "--detach", "origin/main")
	want := []string{"refs/kept/CSR-1/" + w.branch + "/" + head}
	if got, err := w.d.SaveBranches(ctx, w.dir); err != nil || !slices.Equal(got, want) {
		t.Errorf("SaveBranches = %q, %v; want %q", got, err, want)
	}
	repoGit(t, w.clone, "checkout", "--quiet", w.branch)
	head = commitFiles(t, w.clone, map[string]string{"b": "b"}) // not in the helper's clone, as the saved one is
	repoGit(t, w.clone, "checkout", "--quiet", "--detach", "origin/main")
	if err := os.Remove(filepath.Join(w.clone, ".git", "objects", head[:2], head[2:])); err != nil {
		t.Fatal(err)
	}
	if got, err := w.d.SaveBranches(ctx, w.dir); err == nil {
		t.Errorf("SaveBranches = %q; want an error for the unreadable branch", got)
	}
}

// Only the issue's own branch is its caller's to push: work on another
// branch the agent left checked out is saved.
func TestDockerSaveBranchesOfACheckedOutSideBranch(t *testing.T) {
	w := newGitWorld(t)
	repoGit(t, w.clone, "checkout", "--quiet", "-b", "exp/two")
	head := commitFiles(t, w.clone, map[string]string{"b": "b"})
	got, err := w.d.SaveBranches(context.Background(), w.dir)
	if err != nil || !slices.Equal(got, []string{"refs/kept/CSR-1/exp/two/" + head}) {
		t.Errorf("%q %v", got, err)
	}
}

// A half-made clone (CLR-492) has nothing to save and is no error, so it
// does not block its issue.
func TestDockerSaveBranchesOfAHalfMadeClone(t *testing.T) {
	w := newGitWorld(t)
	runs := filepath.Dir(w.clone)
	repoGit(t, w.repo, "symbolic-ref", "HEAD", "refs/heads/none")
	repoGit(t, runs, "clone", "--quiet", "--shared", "--no-checkout", w.repo, filepath.Join(runs, "CSR-8"))
	repoGit(t, runs, "init", "--quiet", filepath.Join(runs, "CSR-9"))
	for _, dir := range []string{"/runs/CSR-8", "/runs/CSR-9"} {
		if got, err := w.d.SaveBranches(context.Background(), dir); err != nil || len(got) != 0 {
			t.Errorf("%s: SaveBranches = %q, %v; want none", dir, got, err)
		}
	}
}

// CLR-602: a clone whose .git/shallow names a commit the helper's clone
// lacks: git fetch skips the ref and exits 0. The second push fails instead
// of pushing the old head again, the clone stays stranded, and its branch is
// not called saved.
func TestDockerRefusesAFetchThatSkippedTheCommit(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	pushed := commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	head := commitFiles(t, w.clone, map[string]string{"b": "b"})
	if err := os.WriteFile(filepath.Join(w.clone, ".git", "shallow"), []byte(head+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err == nil || !strings.Contains(err.Error(), head) {
		t.Errorf("Push = %v; want an error that names %s", err, head)
	}
	if got := w.forgeHead(t, w.branch); got != pushed {
		t.Errorf("the forge is at %s, want %s", got, pushed)
	}
	if got := repoGit(t, w.clone, "rev-parse", "refs/remotes/origin/"+w.branch); got != pushed {
		t.Errorf("the clone's origin/%s is at %s, want it left at %s", w.branch, got, pushed)
	}
	if s, err := w.d.Stranded(ctx); err != nil || !slices.Equal(s, []Clone{{Dir: w.clone, Branch: w.branch}}) {
		t.Errorf("Stranded = %+v, %v; want the clone", s, err)
	}

	// A second branch that does arrive hides nothing.
	repoGit(t, w.clone, "branch", "lost")
	repoGit(t, w.clone, "checkout", "--quiet", "-b", "fine", pushed)
	commitFiles(t, w.clone, map[string]string{"c": "c"})
	if got, err := w.d.SaveBranches(ctx, w.dir); err == nil || !strings.Contains(err.Error(), head) {
		t.Errorf("SaveBranches = %q, %v; want an error that names %s", got, err, head)
	}
}
