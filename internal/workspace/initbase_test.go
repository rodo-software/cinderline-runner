package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// emptyForge is a forge (a bare repository on disk) without any commit, and
// a Docker on it whose git runs on the host; the helper's bare clone and the
// runs volume are folders that do not hold a clone yet.
func emptyForge(t *testing.T) (*Docker, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	// The helper's container has no identity in its environment; the host may.
	for _, v := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(v, "")
		os.Unsetenv(v)
	}
	root := t.TempDir()
	forge, runs := filepath.Join(root, "forge.git"), filepath.Join(root, "runs")
	repoGit(t, root, "init", "--quiet", "--bare", "-b", "main", forge)
	if err := os.Mkdir(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	return &Docker{Project: "CSR", Repository: forge, Exec: hostGit(t, filepath.Join(root, "repo"), runs)}, forge, runs
}

// Decision 2026-12-07-empty-repository: an empty repository gets one empty
// root commit by the runner on its base, so a run prepares and its commit
// is pushed to cinderline/<REF> on top of it; the next run pushes none.
func TestInitBaseOfAnEmptyRepository(t *testing.T) {
	d, forge, runs := emptyForge(t)
	ctx := context.Background()
	if pushed, err := d.InitBase(ctx, "main"); !pushed || err != nil {
		t.Fatalf("InitBase = %v, %v; want the initial commit pushed", pushed, err)
	}
	initial := repoGit(t, forge, "rev-parse", "main")
	if got := repoGit(t, forge, "log", "--format=%P|%T|%an <%ae>|%cn <%ce>|%s", "main"); got != "|"+emptyTree(t, forge)+"|"+runnerName+" <"+Email+">|"+runnerName+" <"+Email+">|Initial commit" {
		t.Errorf("the base's log = %q; want one empty root commit by the runner", got)
	}

	branch := name.Name + "/CSR-1"
	dir, _, err := d.Prepare(ctx, branch, "main", "", false)
	if err != nil {
		t.Fatal(err)
	}
	commitFiles(t, filepath.Join(runs, "CSR-1"), map[string]string{"hello.txt": "hi"})
	if _, err := d.Push(ctx, dir, branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, forge, "rev-list", "--parents", branch); !strings.HasSuffix(got, " "+initial+"\n"+initial) {
		t.Errorf("%s = %q; want the agent's commit on the initial commit", branch, got)
	}

	if pushed, err := d.InitBase(ctx, "main"); pushed || err != nil {
		t.Errorf("second InitBase = %v, %v; want nothing pushed", pushed, err)
	}
	if got := repoGit(t, forge, "rev-list", "main"); got != initial {
		t.Errorf("main = %q; want only the initial commit %s", got, initial)
	}
}

// A repository with branches but no base gets no commit: the runner never
// makes a base in a repository with history.
func TestInitBaseNeverMakesABaseInARepositoryWithBranches(t *testing.T) {
	d, forge, _ := emptyForge(t)
	other := filepath.Join(t.TempDir(), "other")
	repoGit(t, filepath.Dir(other), "clone", "--quiet", forge, other)
	commitFiles(t, other, map[string]string{"README": "r"})
	repoGit(t, other, "push", "--quiet", "origin", "HEAD:refs/heads/develop")
	pushed, err := d.InitBase(context.Background(), "main")
	if pushed || err == nil || !strings.Contains(err.Error(), "the base branch main does not exist") {
		t.Errorf("InitBase = %v, %v; want the missing base named", pushed, err)
	}
	if got := repoGit(t, forge, "for-each-ref", "--format=%(refname)"); got != "refs/heads/develop" {
		t.Errorf("forge's branches = %q; want develop only", got)
	}
}

// A push refused because someone pushed the base meanwhile leaves theirs;
// one refused while the base is still missing (a protected branch) tells
// the person to push a first commit.
func TestInitBaseRefused(t *testing.T) {
	for _, meanwhile := range []bool{true, false} {
		d, forge, _ := emptyForge(t)
		run := d.Exec
		d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
			if slices.Contains(argv, "push") {
				if meanwhile {
					other := filepath.Join(t.TempDir(), "other")
					repoGit(t, filepath.Dir(other), "clone", "--quiet", forge, other)
					commitFiles(t, other, map[string]string{"README": "theirs"})
					repoGit(t, other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
				}
				hook := filepath.Join(forge, "hooks", "pre-receive")
				if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			return run(ctx, env, argv...)
		}
		pushed, err := d.InitBase(context.Background(), "main")
		if meanwhile {
			if pushed || err != nil || repoGit(t, forge, "log", "--format=%s", "main") != "c" {
				t.Errorf("pushed meanwhile: InitBase = %v, %v; want theirs kept and no error", pushed, err)
			}
			continue
		}
		if pushed || err == nil || !strings.Contains(err.Error(), "push a first commit to it yourself") {
			t.Errorf("refused: InitBase = %v, %v; want the person told to push a first commit", pushed, err)
		}
	}
}

func emptyTree(t *testing.T, dir string) string {
	t.Helper()
	return repoGit(t, dir, "hash-object", "-t", "tree", "/dev/null")
}
