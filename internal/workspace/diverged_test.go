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

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// gitWorld is a forge (a bare repository on disk, the Docker's Repository),
// the helper's bare clone fetched from it, and the agent's clone of CSR-1 on
// branch cinderline/CSR-1, with a Docker whose helper and agent-side git
// commands run the host's git on them.
type gitWorld struct {
	d                    *Docker
	forge, repo, clone   string
	other                string // a person's clone of the forge
	branch, dir          string
	base, local, forgeAt string // commits: the base's, the runner's head, the forge's head of the branch
}

func newGitWorld(t *testing.T) *gitWorld {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	w := &gitWorld{forge: filepath.Join(root, "forge.git"), repo: filepath.Join(root, "repo"), clone: filepath.Join(root, "runs", "CSR-1"),
		other: filepath.Join(root, "other"), branch: "cinderline/CSR-1", dir: "/runs/CSR-1"}
	runs := filepath.Dir(w.clone)
	repoGit(t, root, "init", "--quiet", "--bare", "-b", "main", w.forge)
	repoGit(t, root, "clone", "--quiet", w.forge, w.other)
	w.base = commitFiles(t, w.other, map[string]string{"README": "r"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	repoGit(t, root, "init", "--quiet", "--bare", "-b", "main", w.repo)
	repoGit(t, w.repo, "fetch", "--quiet", w.forge, "+refs/heads/*:refs/heads/*")
	repoGit(t, root, "clone", "--quiet", "--shared", w.repo, w.clone)
	repoGit(t, w.clone, "checkout", "--quiet", "-b", w.branch)
	w.d = &Docker{Project: "CSR", Repository: w.forge, Exec: hostGit(t, w.repo, runs)}
	return w
}

// hostGit is an Exec that runs the host's git for the helper's git
// commands, with the repo volume at repo and the runs volume at runs. A
// volume is a folder made beforehand; the shell scripts (the bare clone's,
// a clone's folder, the agent side's git and refresh in -w's clone) run on
// the host, without the chown that needs root. The container's -e flags and
// a script's /runs path apply as they do in the container.
func hostGit(t *testing.T, repo, runs string) Exec {
	return func(ctx context.Context, _ []string, argv ...string) (string, error) {
		if slices.Equal(argv[:3], []string{"docker", "volume", "create"}) || argv[1] == "ps" { // no container runs
			return "", nil
		}
		i := slices.Index(argv, GitImage)
		var args []string
		switch {
		case i > 0 && argv[i-1] == "sh" && argv[i+2] == askpassScript: // the helper
			args = append([]string{"git"}, argv[i+5:]...)
		case i > 0 && argv[i-1] == "sh": // a script as root, or in -w's clone
			script := strings.Replace(argv[i+2], "chown "+AgentUser, "true", 1)
			script = strings.ReplaceAll(script, RunsPath, runs)
			if w := slices.Index(argv, "-w"); w > 0 {
				// Never on in the test's own folder, which may be in a git repository.
				script = "cd '" + runs + strings.TrimPrefix(argv[w+1], RunsPath) + "' || exit 125\n" + strings.ReplaceAll(script, " "+RepoPath+" ", " '"+repo+"' ")
			}
			args = append([]string{"sh", "-c", script}, argv[i+3:]...)
		default:
			t.Fatalf("not a git command: %q", argv)
		}
		for k, a := range args {
			switch {
			case a == RepoPath:
				args[k] = repo
			case strings.HasPrefix(a, RunsPath+"/"):
				args[k] = runs + strings.TrimPrefix(a, RunsPath)
			}
		}
		env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		for k, a := range argv {
			if a == "-e" && k+1 < len(argv) {
				env = append(env, argv[k+1])
			}
		}
		return RunCommand(ctx, env, args...)
	}
}

// diverge gives the forge's branch and the runner's clone each a commit of
// their own, and both the same copy of one change.
func (w *gitWorld) diverge(t *testing.T, local map[string]string) {
	t.Helper()
	commitFiles(t, w.clone, map[string]string{"shared": "s"})
	repoGit(t, w.clone, "commit", "--quiet", "--amend", "-m", "shared change")
	if _, err := w.d.Push(context.Background(), w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	// A person rebases the branch: the shared change gets another hash.
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "checkout", "--quiet", "-b", w.branch, "origin/main")
	commitFiles(t, w.other, map[string]string{"forge": "f"})
	repoGit(t, w.other, "commit", "--quiet", "--amend", "-m", "forge change")
	repoGit(t, w.other, "cherry-pick", "origin/"+w.branch)
	repoGit(t, w.other, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+w.branch)
	w.forgeAt = repoGit(t, w.other, "rev-parse", "HEAD")
	commitFiles(t, w.clone, local)
	repoGit(t, w.clone, "commit", "--quiet", "--amend", "-m", "local change")
	w.local = repoGit(t, w.clone, "rev-parse", "HEAD")
}

func (w *gitWorld) forgeHead(t *testing.T, branch string) string {
	t.Helper()
	head, err := w.d.ForgeHead(context.Background(), branch)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// App decision 2026-12-02-diverged-branch-choices: a fast-forward pushes as
// before; a push the forge refuses as non-fast-forward is the fact of both
// sides: the full heads, each side's commits newest first with a copy of
// the other side's marked same, and the head's files with conflict markers,
// with push_failed's code. Nothing is pushed.
func TestDockerPushReportsDivergedBranch(t *testing.T) {
	w := newGitWorld(t)
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(context.Background(), w.dir, w.branch, "main", ""); err != nil {
		t.Fatalf("fast-forward: %v", err)
	}
	w.diverge(t, map[string]string{"notes.md": "Title\n=======\n", "x.go": "<<<<<<< HEAD\na\n"})

	_, err := w.d.Push(context.Background(), w.dir, w.branch, "main", "")
	var e *DivergedError
	if !errors.As(err, &e) {
		t.Fatalf("Push = %v, want a *DivergedError", err)
	}
	if e.Branch != w.branch || e.Local != w.local || e.Forge != w.forgeAt {
		t.Errorf("heads %s %s %s, want %s %s", e.Branch, e.Local, e.Forge, w.local, w.forgeAt)
	}
	sha := func(dir, rev string) string { return repoGit(t, dir, "rev-parse", "--short", rev) }
	wantLocal := []Commit{{sha(w.clone, "HEAD"), "local change", false}, {sha(w.clone, "HEAD~1"), "shared change", true}, {sha(w.clone, "HEAD~2"), "c", false}}
	wantForge := []Commit{{sha(w.other, "HEAD"), "shared change", true}, {sha(w.other, "HEAD~1"), "forge change", false}}
	if !slices.Equal(e.LocalOnly, wantLocal) || !slices.Equal(e.ForgeOnly, wantForge) {
		t.Errorf("local_only %v\nforge_only %v\nwant %v\n%v", e.LocalOnly, e.ForgeOnly, wantLocal, wantForge)
	}
	if !slices.Equal(e.Markers, []string{"x.go"}) {
		t.Errorf("markers %q", e.Markers)
	}
	if c := text.Of(err); c.Code != "push_failed" || c.Values["branch"] != w.branch {
		t.Errorf("code %+v", c)
	}
	if got := w.forgeHead(t, w.branch); got != w.forgeAt {
		t.Errorf("the forge's branch moved to %s", got)
	}
}

// A push refused for another reason (a forge without the branch's history
// in common is still refused for its old value: here a ref the forge
// protects is simulated by a failed push with other words) stays its own
// error, with no fetch.
func TestDockerPushOtherFailureIsNotDiverged(t *testing.T) {
	w := newGitWorld(t)
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	real := w.d.Exec
	w.d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if slices.Contains(argv, "push") {
			return "", &CommandError{Argv: argv, Err: exitErr(1), Output: " ! [remote rejected] HEAD -> b (pre-receive hook declined)"}
		}
		if slices.Contains(argv, "fetch") && slices.Contains(argv, w.forge) {
			t.Error("fetched the forge for a push that was not refused for its old value")
		}
		return real(ctx, env, argv...)
	}
	_, err := w.d.Push(context.Background(), w.dir, w.branch, "main", "")
	if e := (*DivergedError)(nil); err == nil || errors.As(err, &e) {
		t.Errorf("Push = %v, want the push's own error", err)
	}
}

// keep_runner: the forced push with a lease on the forge commit the person
// saw replaces the forge's branch; once the forge moved past it, the lease
// is refused and the fact names the forge's new head. A heading underlined
// with "=======" is no conflict marker (decision
// 2026-12-23-heading-is-no-conflict-marker).
func TestDockerPushToKeepRunner(t *testing.T) {
	w := newGitWorld(t)
	w.diverge(t, map[string]string{"notes.md": "License\n=======\n"})
	ctx := context.Background()

	commitFiles(t, w.other, map[string]string{"later": "l"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/"+w.branch)
	moved := repoGit(t, w.other, "rev-parse", "HEAD")
	_, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", w.branch, w.forgeAt)
	var e *DivergedError
	if !errors.As(err, &e) || e.Forge != moved || e.Local != w.local {
		t.Fatalf("PushTo over a moved forge = %v, want a *DivergedError on %s", err, moved)
	}
	if got := w.forgeHead(t, w.branch); got != moved {
		t.Errorf("the lease did not hold: the forge's branch is at %s", got)
	}

	if _, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", w.branch, moved); err != nil {
		t.Fatalf("PushTo with the lease = %v", err)
	}
	if got := w.forgeHead(t, w.branch); got != w.local {
		t.Errorf("the forge's branch is at %s, want the runner's %s", got, w.local)
	}
	if got := repoGit(t, w.clone, "rev-parse", "refs/remotes/origin/"+w.branch); got != w.local {
		t.Errorf("the clone's remote-tracking ref is at %s", got)
	}
	if _, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", w.branch, "HEAD~1"); err == nil {
		t.Error("a lease that is not a commit hash was used")
	}
}

// A head whose files hold conflict markers is not pushed onto the branch,
// not even with the lease of a person's keep_runner: the fact lists the
// files. The rescue push of keep_forge still goes, to its own branch.
func TestDockerPushToRefusesConflictMarkers(t *testing.T) {
	w := newGitWorld(t)
	w.diverge(t, map[string]string{"notes.md": "License\n=======\n", "x.go": "a\n>>>>>>> theirs\n", "y.go": "<<<<<<< HEAD\na\n"})
	ctx := context.Background()
	for _, lease := range []string{w.forgeAt, ""} {
		_, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", w.branch, lease)
		var e *DivergedError
		if !errors.As(err, &e) || !slices.Equal(e.Markers, []string{"x.go", "y.go"}) || e.Forge != w.forgeAt {
			t.Errorf("PushTo lease %q = %v, want a *DivergedError listing x.go and y.go", lease, err)
		}
	}
	if got := w.forgeHead(t, w.branch); got != w.forgeAt {
		t.Errorf("the forge's branch moved to %s", got)
	}

	rescue := "cinderline/rescue/CSR-1-" + w.local[:7]
	if _, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", rescue, ""); err != nil {
		t.Fatalf("rescue push = %v", err)
	}
	if got := w.forgeHead(t, rescue); got != w.local {
		t.Errorf("rescue branch at %q, want %s", got, w.local)
	}
	if got := repoGit(t, w.clone, "for-each-ref", "refs/remotes/origin/"+rescue); got != "" {
		t.Errorf("the rescue push changed the clone's refs: %s", got)
	}
}

// The CI files guard holds for the pushes of a choice too, the rescue push
// included (app decision 2026-11-29-ci-files-push-guard).
func TestDockerPushToKeepsTheCIFilesGuard(t *testing.T) {
	w := newGitWorld(t)
	w.diverge(t, map[string]string{".github/workflows/x.yml": "x"})
	for _, to := range []string{w.branch, "cinderline/rescue/CSR-1-" + w.local[:7]} {
		_, err := w.d.PushTo(context.Background(), w.dir, w.branch, "main", "", to, w.forgeAt)
		if !errors.Is(err, ErrCIFiles) {
			t.Errorf("PushTo %s = %v, want ErrCIFiles", to, err)
		}
	}
	if got := w.forgeHead(t, w.branch); got != w.forgeAt {
		t.Errorf("the forge's branch moved to %s", got)
	}
}

// ForgeHead reads the forge's head of the branch itself, not of a branch
// whose name merely ends in it; none is "".
func TestDockerForgeHead(t *testing.T) {
	w := newGitWorld(t)
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/x/cinderline/CSR-1")
	if got := w.forgeHead(t, w.branch); got != "" {
		t.Errorf("ForgeHead of a missing branch = %q", got)
	}
	if got := w.forgeHead(t, "main"); got != w.base {
		t.Errorf("ForgeHead(main) = %q, want %s", got, w.base)
	}
	if _, err := os.Stat(w.forge); err != nil {
		t.Fatal(err)
	}
}

// CLR-367: a branch squash-merged into the base, with the base merged back
// in, has the base's files though not its history: the same tree. One more
// committed file is not; an uncommitted one does not count.
func TestDockerSameTreeAfterASquashMerge(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "merge", "--quiet", "--squash", "origin/"+w.branch)
	repoGit(t, w.other, "commit", "--quiet", "-m", "squashed")
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	repoGit(t, w.repo, "fetch", "--quiet", w.forge, "+refs/heads/*:refs/heads/*") // Fetch, without its volume
	repoGit(t, w.clone, "fetch", "--quiet", "origin")
	repoGit(t, w.clone, "merge", "--quiet", "--no-edit", "origin/main")

	sameTree := func() bool {
		t.Helper()
		same, err := w.d.SameTree(ctx, w.dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		return same
	}
	if ancestor, err := w.d.IsAncestor(ctx, w.dir, "HEAD", "main"); ancestor || err != nil {
		t.Fatalf("IsAncestor = %v, %v; the test needs a head the base lacks", ancestor, err)
	}
	if !sameTree() {
		t.Error("SameTree = false after the squash merge, want true")
	}
	if err := os.WriteFile(filepath.Join(w.clone, "b"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !sameTree() {
		t.Error("SameTree = false with an uncommitted file, want the committed head compared")
	}
	commitFiles(t, w.clone, map[string]string{"b": "b"})
	if sameTree() {
		t.Error("SameTree = true with a changed file, want false")
	}
}

// CLR-425: a branch squash-merged into the base, which moved on since, is
// in the base though its head is not; one more commit is not. Nothing is
// committed to find out.
func TestDockerInBaseAfterASquashMerge(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	commitFiles(t, w.clone, map[string]string{"a": "a"})
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "fetch", "--quiet")
	repoGit(t, w.other, "merge", "--quiet", "--squash", "origin/"+w.branch)
	repoGit(t, w.other, "commit", "--quiet", "-m", "squashed")
	commitFiles(t, w.other, map[string]string{"z": "z"}) // the base moves on
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")

	inBase := func() bool {
		t.Helper()
		in, err := w.d.InBase(ctx, w.dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	head := repoGit(t, w.clone, "rev-parse", "HEAD")
	if !inBase() {
		t.Error("InBase = false after the squash merge, want true")
	}
	if got := repoGit(t, w.clone, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD = %s after InBase, want %s: nothing committed", got, head)
	}
	commitFiles(t, w.clone, map[string]string{"b": "b"})
	if inBase() {
		t.Error("InBase = true with a new commit, want false")
	}
}

// CLR-574: work the agent committed on a branch of its own, or on a detached
// HEAD, is not on the issue's branch: a push of that is refused, not "up to
// date", and names where HEAD is. Also when the issue's branch is gone, as
// after a rename. Another branch at the same commit is no difference, and a
// rescue push goes wherever HEAD is.
func TestDockerPushRefusesAHeadOffTheBranch(t *testing.T) {
	for _, tc := range []struct {
		name, on string
		leave    [][]string // git commands that leave the issue's branch
		rename   bool
	}{
		{name: "another branch", on: "fix-login", leave: [][]string{{"checkout", "--quiet", "-b", "fix-login"}}},
		{name: "detached", leave: [][]string{{"checkout", "--quiet", "--detach"}}},
		{name: "renamed", on: "fix-login", leave: [][]string{{"branch", "-m", "fix-login"}}, rename: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			ctx := context.Background()
			pushed := commitFiles(t, w.clone, map[string]string{"a": "a"})
			if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
				t.Fatal(err)
			}
			for _, args := range tc.leave {
				repoGit(t, w.clone, args...)
			}
			if !tc.rename {
				if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
					t.Errorf("Push at the branch's own commit = %v, want it to go", err)
				}
			}
			commitFiles(t, w.clone, map[string]string{"b": "b"})

			_, err := w.d.Push(ctx, w.dir, w.branch, "main", "")
			var off *OffBranchError
			if !errors.As(err, &off) || *off != (OffBranchError{Branch: w.branch, On: tc.on}) {
				t.Fatalf("Push = %v, want an *OffBranchError on %q", err, tc.on)
			}
			on := tc.on
			if on == "" {
				on = "a detached HEAD"
			}
			want := "the issue's clone is on " + on + ", not " + w.branch + ", so nothing was pushed"
			if c := text.Of(err); err.Error() != want || c.Code != "push_failed" || c.Values["error"] != want {
				t.Errorf("Push = %q with %+v, want %q as push_failed", err, c, want)
			}
			if _, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", w.branch, pushed); !errors.As(err, &off) {
				t.Errorf("PushTo the branch = %v, want an *OffBranchError", err)
			}
			if got := w.forgeHead(t, w.branch); got != pushed {
				t.Errorf("the forge's branch moved to %s", got)
			}
			if tc.rename {
				return // no branch to rescue
			}
			rescue := "cinderline/rescue/CSR-1-" + pushed[:7]
			if _, err := w.d.PushTo(ctx, w.dir, w.branch, "main", "", rescue, ""); err != nil {
				t.Errorf("rescue push = %v", err)
			}
			if got := w.forgeHead(t, rescue); got != pushed {
				t.Errorf("rescue branch at %q, want %s", got, pushed)
			}
		})
	}
}
