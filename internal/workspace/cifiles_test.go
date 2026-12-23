package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// localGit is a Docker whose helper commands run the host's git, with the
// repo volume's path replaced by repo: the guard's own git arguments,
// against a real repository.
func localGit(t *testing.T, repo string) *Docker {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	return &Docker{Project: "CSR", Exec: func(ctx context.Context, _ []string, argv ...string) (string, error) {
		i := slices.Index(argv, askpassScript)
		if i < 0 || argv[i+2] != "git" {
			t.Fatalf("not a helper command: %q", argv)
		}
		args := slices.Clone(argv[i+3:])
		for k, a := range args {
			if a == RepoPath {
				args[k] = repo
			}
		}
		return RunCommand(ctx, []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, append([]string{"git"}, args...)...)
	}}
}

// repoGit runs git in dir for a test's setup and returns its output.
func repoGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commitFiles writes files (a "" content removes the file) and commits them.
func commitFiles(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, p)
		if content == "" {
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repoGit(t, dir, "add", "--all")
	repoGit(t, dir, "commit", "--quiet", "-m", "c")
	return repoGit(t, dir, "rev-parse", "HEAD")
}

// The guard (app decision 2026-11-29-ci-files-push-guard): the CI files a
// branch changes since it left the base, none when they are as at the
// commit a person allowed; the base's own later changes, files of the same
// name elsewhere and an allowed commit git does not have or that is no hash
// change nothing.
func TestCIFiles(t *testing.T) {
	repo := t.TempDir()
	repoGit(t, repo, "init", "--quiet", "-b", "main")
	commitFiles(t, repo, map[string]string{"README": "r", ".github/workflows/ci.yml": "v1"})
	repoGit(t, repo, "checkout", "--quiet", "-b", "work")
	clean := commitFiles(t, repo, map[string]string{"README": "r2", "docs/.github/x.yml": "x", ".github-notes": "n", "src/.gitlab-ci.yml": "y"})
	// The base changes a CI file after the branch left it.
	repoGit(t, repo, "checkout", "--quiet", "main")
	commitFiles(t, repo, map[string]string{".forgejo/workflows/deploy.yml": "d"})
	repoGit(t, repo, "checkout", "--quiet", "work")
	d := localGit(t, repo)
	ctx := context.Background()
	check := func(name, head, allowed string, want []string) {
		t.Helper()
		got, err := d.ciFiles(ctx, nil, "main", head, allowed)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: ciFiles = %q, %v; want %q", name, got, err, want)
		}
	}
	check("no CI file changed", clean, "", nil)

	changed := commitFiles(t, repo, map[string]string{
		".github/workflows/ci.yml": "v2", ".gitea/workflows/a.yml": "a", ".gitlab/ci.yml": "g",
		".gitlab-ci.yml": "y", "bitbucket-pipelines.yml": "b",
	})
	all := []string{".gitea/workflows/a.yml", ".github/workflows/ci.yml", ".gitlab-ci.yml", ".gitlab/ci.yml", "bitbucket-pipelines.yml"}
	check("CI files changed", changed, "", all)
	later := commitFiles(t, repo, map[string]string{"README": "r3"})
	check("allowed at an earlier commit with the same CI files", later, changed, nil)
	check("allowed abbreviated", later, changed[:12], nil)
	check("allowed before the change", later, clean, all)
	check("allowed a commit git lacks", later, strings.Repeat("ab", 20), all)
	check("allowed no hash", later, "--output=/tmp/x", all)
	check("allowed a revision expression", later, "HEAD", all)

	repoGit(t, repo, "mv", ".gitea/workflows/a.yml", "moved.yml")
	moved := commitFiles(t, repo, map[string]string{".github/workflows/ci.yml": ""})
	check("a CI file removed or moved out, after the allowed commit", moved, changed,
		[]string{".github/workflows/ci.yml", ".gitlab-ci.yml", ".gitlab/ci.yml", "bitbucket-pipelines.yml"})
}

// A push the guard refuses pushes nothing and leaves the clone alone: no
// push, no update-ref. It names the head it did not push and the files.
func TestDockerPushStopsAtCIFiles(t *testing.T) {
	head := strings.Repeat("c", 40)
	d, calls := recorder(nil)
	d.Exec = func(_ context.Context, env []string, argv ...string) (string, error) {
		*calls = append(*calls, execCall{env, argv})
		switch {
		case slices.Contains(argv, "--name-only"):
			return ".github/workflows/ci.yml\x00we ird.yml\x00", nil
		case slices.Contains(argv, "rev-parse"):
			return head + "\n", nil
		}
		return atBranch(argv), nil
	}
	_, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", "")
	var ci *CIFilesError
	if !errors.As(err, &ci) || !errors.Is(err, ErrCIFiles) {
		t.Fatalf("Push = %v, want a *CIFilesError", err)
	}
	if want := (&CIFilesError{Branch: "cinderline/CSR-29", Commit: head, Paths: []string{".github/workflows/ci.yml", "we ird.yml"}}); !reflect.DeepEqual(ci, want) {
		t.Errorf("error %+v, want %+v", ci, want)
	}
	for _, c := range *calls {
		if slices.Contains(c.Argv, "push") || slices.Contains(c.Argv, "update-ref") || c.Env != nil {
			t.Errorf("ran %q after the guard refused", c.Argv)
		}
	}
	if got := (*calls)[len(*calls)-1].Argv; !slices.Contains(got, "refs/push/cinderline/CSR-29^{commit}") {
		t.Errorf("last command %q, want the head read from what was fetched", got)
	}
}

// Without a base there is nothing to guard against, so nothing is pushed.
func TestDockerPushNeedsABase(t *testing.T) {
	d, calls := recorder(nil)
	if _, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "", ""); err == nil || len(*calls) != 0 {
		t.Errorf("Push = %v after %d commands, want an error and none", err, len(*calls))
	}
}
