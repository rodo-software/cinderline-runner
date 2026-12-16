package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
		dir, from, err := w.d.Prepare(ctx, branch, "main", start, false)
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
	if _, from, err := w.d.Prepare(ctx, "cinderline/CSR-1", "main", start, false); err != nil || from != "" {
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
	_, _, err := w.d.Prepare(context.Background(), "cinderline/CSR-3", "main", "deadbee", false)
	if c := text.Of(err); c.Code != "start_commit_missing" || c.Values["commit"] != "deadbee" {
		t.Fatalf("Prepare = %v (%+v); want start_commit_missing for deadbee", err, c)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.clone), "CSR-3")); !os.IsNotExist(err) {
		t.Errorf("clone left behind: %v", err)
	}
	if _, _, err := w.d.Prepare(context.Background(), "cinderline/CSR-3", "main", "main", false); err == nil {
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

// CLR-432: an entry's clone, prepared with isolate while two other run
// branches are pushed, shows, fetches and holds nothing of them: no ref,
// no remote to fetch from, no alternates into the bare clone, and their
// heads cannot be read by hash. It has the start's whole history, kept as
// origin/main, and none of the base's newer commits. Its work is committed
// and pushed as any run's; continued and fast-forwarded it still holds
// only its own branch.
func TestDockerPrepareIsolated(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"one": "1"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "checkout", "--quiet", "-b", "cinderline/CSR-2")
	commitFiles(t, w.other, map[string]string{"two": "2"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/CSR-2")
	repoGit(t, w.other, "checkout", "--quiet", "main")
	newer := commitFiles(t, w.other, map[string]string{"newer": "n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	hidden := []string{repoGit(t, w.forge, "rev-parse", "cinderline/CSR-1"), repoGit(t, w.forge, "rev-parse", "cinderline/CSR-2"), newer}

	dir, from, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base[:7], true)
	if err != nil || dir != "/runs/CSR-3" || from != w.base {
		t.Fatalf("Prepare = %q, %q, %v; want /runs/CSR-3 from %s", dir, from, err, w.base)
	}
	if got := repoGit(t, w.repo, "for-each-ref", "--format=%(refname)", "refs/heads/cinderline"); got != "refs/heads/cinderline/CSR-1\nrefs/heads/cinderline/CSR-2" {
		t.Fatalf("the bare clone has %q, want both run branches to hide", got)
	}
	clone := filepath.Join(filepath.Dir(w.clone), "CSR-3")
	isolated := func(when string, refs string) {
		t.Helper()
		if got := repoGit(t, clone, "for-each-ref", "--format=%(refname)"); got != refs {
			t.Errorf("%s: for-each-ref = %q, want %q", when, got, refs)
		}
		if got := repoGit(t, clone, "branch", "-a"); strings.Contains(got, "CSR-1") || strings.Contains(got, "CSR-2") {
			t.Errorf("%s: branch -a = %q", when, got)
		}
		log := repoGit(t, clone, "log", "--all", "--format=%H")
		if !strings.Contains(log, w.base) {
			t.Errorf("%s: log --all lacks the start %s", when, w.base)
		}
		for _, c := range hidden {
			if strings.Contains(log, c) {
				t.Errorf("%s: log --all shows %s", when, c)
			}
			if err := exec.Command("git", "-C", clone, "cat-file", "-e", c).Run(); err == nil {
				t.Errorf("%s: %s can be read by its hash", when, c)
			}
		}
		if err := exec.Command("git", "-C", clone, "fetch", "origin", "cinderline/CSR-2").Run(); err == nil {
			t.Errorf("%s: git fetch origin cinderline/CSR-2 fetched", when)
		}
		repoGit(t, clone, "fetch", "--all", "--quiet")
		if got := repoGit(t, clone, "remote"); got != "" {
			t.Errorf("%s: remotes %q", when, got)
		}
		if _, err := os.Stat(filepath.Join(clone, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
			t.Errorf("%s: the clone has alternates (%v)", when, err)
		}
		repoGit(t, clone, "fsck", "--no-progress", "--no-dangling", "--connectivity-only")
	}
	isolated("prepared", "refs/heads/cinderline/CSR-3\nrefs/remotes/origin/main")
	if got := repoGit(t, clone, "rev-parse", "origin/main", "HEAD"); got != w.base+"\n"+w.base {
		t.Errorf("origin/main and HEAD at %q, want the start %s", got, w.base)
	}

	commitFiles(t, clone, map[string]string{"three": "3"}) // the agent's commit
	if err := os.WriteFile(filepath.Join(clone, "left"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.d.Commit(ctx, dir, "Team / Agent", "CSR-3: left"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	if _, err := w.d.Push(ctx, dir, "cinderline/CSR-3", "main", ""); err != nil {
		t.Fatal(err)
	}
	pushed := repoGit(t, w.forge, "rev-parse", "cinderline/CSR-3")
	if pushed != repoGit(t, clone, "rev-parse", "HEAD") || repoGit(t, w.forge, "rev-list", "--count", w.base+".."+pushed) != "2" {
		t.Errorf("the forge has %s, want the clone's head with its two commits on the start", pushed)
	}
	if got, err := w.d.Diff(ctx, dir, w.base); err != nil || got.Files != 2 || got.Commits != 2 {
		t.Errorf("Diff = %+v, %v; want 2 files in 2 commits", got, err)
	}
	if s, err := w.d.Stranded(ctx); err != nil || slices.ContainsFunc(s, func(c Clone) bool { return c.Dir == dir }) {
		t.Errorf("Stranded = %+v, %v; the pushed clone is not stranded", s, err)
	}

	if _, from, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base[:7], true); err != nil || from != "" {
		t.Fatalf("continued Prepare = %q, %v", from, err)
	}
	isolated("continued", "refs/heads/cinderline/CSR-3\nrefs/remotes/origin/cinderline/CSR-3")
	if head := repoGit(t, clone, "rev-parse", "HEAD"); head != pushed {
		t.Errorf("continued at %s, want %s", head, pushed)
	}

	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "checkout", "--quiet", "-b", "csr-3", "origin/cinderline/CSR-3")
	person := commitFiles(t, w.other, map[string]string{"person": "p"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/CSR-3")
	if err := w.d.FastForward(ctx, dir, "cinderline/CSR-3", true); err != nil {
		t.Fatal(err)
	}
	isolated("fast-forwarded", "refs/heads/cinderline/CSR-3\nrefs/remotes/origin/cinderline/CSR-3")
	if head := repoGit(t, clone, "rev-parse", "HEAD"); head != person {
		t.Errorf("fast-forwarded to %s, want the person's %s", head, person)
	}

	// CLR-448: a person's combine for the diverged branch merges the forge's
	// branch into the clone's own commit and still fetches nothing else.
	own := commitFiles(t, clone, map[string]string{"own": "o"})
	again := commitFiles(t, w.other, map[string]string{"again": "a"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/CSR-3")
	if conflicts, err := w.d.MergeBase(ctx, dir, "cinderline/CSR-3", "Team / Agent", true); err != nil || conflicts != nil {
		t.Fatalf("MergeBase = %q, %v; want merged", conflicts, err)
	}
	isolated("combined", "refs/heads/cinderline/CSR-3\nrefs/remotes/origin/cinderline/CSR-3")
	if got := repoGit(t, clone, "rev-parse", "HEAD^1", "HEAD^2"); got != own+"\n"+again {
		t.Errorf("merge parents %q, want the clone's %s and the forge's %s", got, own, again)
	}
}

// CLR-432: an isolated entry whose start commit the repository lacks gets
// start_commit_missing and leaves no clone, as one that is not isolated.
func TestDockerPrepareIsolatedWithoutTheStartCommit(t *testing.T) {
	w := newGitWorld(t)
	_, _, err := w.d.Prepare(context.Background(), "cinderline/CSR-3", "main", "deadbee", true)
	if c := text.Of(err); c.Code != "start_commit_missing" || c.Values["commit"] != "deadbee" {
		t.Fatalf("Prepare = %v (%+v); want start_commit_missing for deadbee", err, c)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.clone), "CSR-3")); !os.IsNotExist(err) {
		t.Errorf("clone left behind: %v", err)
	}
}
