package workspace

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// killCommit starts the agent's git commit -a with a slow pre-commit hook and
// kills it, hook and all, as removing the turn's container does. Git leaves
// the index's lock.
func killCommit(t *testing.T, clone string) {
	t.Helper()
	hook := filepath.Join(clone, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho $$ > .git/hook-runs\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", clone, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-a", "-m", "agent")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var hookPID int
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(clone, ".git", "hook-runs"))
		if pid, ok := strings.CutSuffix(string(b), "\n"); ok {
			hookPID, _ = strconv.Atoi(pid)
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the hook did not start")
		}
	}
	_ = cmd.Process.Kill() // SIGKILL: git cannot clean up
	_ = cmd.Wait()
	if p, err := os.FindProcess(hookPID); err == nil && hookPID > 0 {
		_ = p.Kill()
	}
	if _, err := os.Stat(filepath.Join(clone, ".git", "index.lock")); err != nil {
		t.Fatalf("the killed commit left no index.lock: %v", err)
	}
}

// CLR-582: locks a killed git left, the index's, and HEAD's and the branch's
// of a commit stopped a little later, do not block the issue: its work is
// committed and pushed, and the next run gets its fresh clone.
func TestDockerCommitClearsLeftoverLocks(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	var logs bytes.Buffer
	w.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	writeFile(t, w.clone, "README", "work\n")
	killCommit(t, w.clone)
	locks := []string{".git/index.lock", ".git/HEAD.lock", ".git/refs/heads/" + w.branch + ".lock"}
	if err := os.MkdirAll(filepath.Join(w.clone, ".git/refs/heads/cinderline"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, l := range locks[1:] {
		writeFile(t, w.clone, l, "")
	}

	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: work"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	for _, l := range locks {
		if !strings.Contains(logs.String(), l) {
			t.Errorf("%s not logged: %s", l, logs.String())
		}
	}
	if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.d.Prepare(ctx, w.branch, "main", "", false); err != nil {
		t.Fatalf("the next run's Prepare = %v", err)
	}
	if got := repoGit(t, w.clone, "show", "HEAD:README"); got != "work" {
		t.Errorf("README in the next run's clone = %q, want the stopped turn's work", got)
	}
}

// CLR-582: a resolve turn stopped in its commit leaves the lock too, and the
// half-resolved merge must still be undone.
func TestDockerResetClearsLeftoverLocks(t *testing.T) {
	w := conflictWorld(t)
	w.startMerge(t)
	writeFile(t, w.clone, "README", "half\n")
	repoGit(t, w.clone, "add", "README")
	writeFile(t, w.clone, ".git/index.lock", "")
	if err := w.d.Reset(context.Background(), w.dir, w.local); err != nil {
		t.Fatal(err)
	}
	if clean, err := w.d.Clean(context.Background(), w.dir); !clean || err != nil {
		t.Errorf("Clean = %v, %v; want the merge undone", clean, err)
	}
}

// CLR-582: a turn's container that could not be removed may still run a git
// that holds the lock, so the lock stays and nothing is committed.
func TestDockerCommitLeavesTheLockOfARunningContainer(t *testing.T) {
	w := newGitWorld(t)
	host := w.d.Exec
	w.d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if argv[1] == "ps" {
			return "abc123\n", nil
		}
		return host(ctx, env, argv...)
	}
	writeFile(t, w.clone, "README", "work\n")
	writeFile(t, w.clone, ".git/index.lock", "")
	if ok, err := w.d.Commit(context.Background(), w.dir, "Team / Agent", "CSR-1: work"); ok || err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Errorf("Commit = %v, %v; want git's error about the lock", ok, err)
	}
	if _, err := os.Stat(filepath.Join(w.clone, ".git", "index.lock")); err != nil {
		t.Errorf("the lock in use is gone: %v", err)
	}
}
