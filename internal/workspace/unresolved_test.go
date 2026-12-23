package workspace

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// conflictWorld is a gitWorld whose clone's branch, pushed, conflicts with
// main in README. Both sides changed auto too, which git merges by itself,
// and main has a new file, base.
func conflictWorld(t *testing.T) *gitWorld {
	t.Helper()
	w := newGitWorld(t)
	lines := "1\n2\n3\n4\n5\n6\n7\n8\n"
	commitFiles(t, w.other, map[string]string{"auto": lines, "notes": "n\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	if _, err := w.d.MergeBase(context.Background(), w.dir, "main", "Team / Agent", false); err != nil {
		t.Fatal(err)
	}
	w.local = commitFiles(t, w.clone, map[string]string{"README": "ours\n", "auto": "ours\n" + lines})
	if _, err := w.d.Push(context.Background(), w.dir, w.branch, "main", ""); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, w.other, map[string]string{"README": "theirs\n", "auto": lines + "theirs\n", "base": "b\n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	if err := w.d.fetchClone(context.Background(), w.dir, "main", false); err != nil {
		t.Fatal(err)
	}
	return w
}

// startMerge runs the agent's own merge of main, which conflicts.
func (w *gitWorld) startMerge(t *testing.T) {
	t.Helper()
	agentGitFails(t, w.clone, "merge", "origin/main")
	if b, err := os.ReadFile(filepath.Join(w.clone, "README")); err != nil || !strings.Contains(string(b), "<<<<<<< ") {
		t.Fatalf("README = %q, %v; the case needs conflict markers", b, err)
	}
}

// agentGitFails runs git, which must stop on a conflict, and checks that it
// left README unmerged.
func agentGitFails(t *testing.T, dir string, args ...string) {
	t.Helper()
	argv := append([]string{"git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)
	if _, err := RunCommand(context.Background(), []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, argv...); err == nil {
		t.Fatalf("git %q did not conflict", args)
	}
	if got := repoGit(t, dir, "diff", "--name-only", "--diff-filter=U"); got != "README" {
		t.Fatalf("unmerged files %q after git %q, want README", got, args)
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// CLR-573: a merge the agent left with unresolved files, by a crash or a
// turn that was cut off, is undone, not committed: no marker reaches the
// forge and the next base merge reports the conflict. Work outside the
// merge is committed.
func TestDockerCommitUndoesUnresolvedMerge(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		turn      func(t *testing.T, w *gitWorld)
		committed bool
		files     map[string]string // on the forge's branch afterwards, besides README and auto
	}{
		{"resolve turn, crashed", func(t *testing.T, w *gitWorld) { w.startMerge(t) }, false, nil},
		{"own merge over uncommitted work, cut off", func(t *testing.T, w *gitWorld) {
			writeFile(t, w.clone, "notes", "edited\n")
			writeFile(t, w.clone, "new", "n\n")
			w.startMerge(t)
		}, true, map[string]string{"notes": "edited", "new": "n"}},
		// A plain git merge --abort refuses these edits.
		{"files the merge staged, edited after it", func(t *testing.T, w *gitWorld) {
			writeFile(t, w.clone, "notes", "edited\n")
			w.startMerge(t)
			writeFile(t, w.clone, "auto", "half resolved\n")
			writeFile(t, w.clone, "base", "half resolved\n")
		}, true, map[string]string{"notes": "edited"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := conflictWorld(t)
			tc.turn(t, w)
			// The runner started again.
			var logs bytes.Buffer
			w.d = &Docker{Project: "CSR", Repository: w.forge, Exec: w.d.Exec, Logger: slog.New(slog.NewTextHandler(&logs, nil))}

			if got, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: work"); got != tc.committed || err != nil {
				t.Fatalf("Commit = %v, %v; want %v", got, err, tc.committed)
			}
			if !strings.Contains(logs.String(), "unresolved merge undone") {
				t.Errorf("not logged: %s", logs.String())
			}
			if _, err := w.d.Push(ctx, w.dir, w.branch, "main", ""); err != nil {
				t.Fatal(err)
			}
			want := []string{"README", "auto", "notes"}
			for f := range tc.files {
				if !slices.Contains(want, f) {
					want = append(want, f)
				}
			}
			slices.Sort(want)
			if got := strings.Fields(repoGit(t, w.forge, "ls-tree", "--name-only", w.branch)); !slices.Equal(got, want) {
				t.Errorf("files on the forge %q, want %q", got, want)
			}
			if got := repoGit(t, w.forge, "show", w.branch+":README"); got != "ours" {
				t.Errorf("README on the forge = %q, want the branch's own", got)
			}
			if got, own := repoGit(t, w.forge, "show", w.branch+":auto"), repoGit(t, w.clone, "show", w.local+":auto"); got != own {
				t.Errorf("auto on the forge = %q, want the branch's own", got)
			}
			for f, content := range tc.files {
				if got := repoGit(t, w.forge, "show", w.branch+":"+f); got != content {
					t.Errorf("%s on the forge = %q, want %q", f, got, content)
				}
			}
			if got, err := w.d.MergeBase(ctx, w.dir, "main", "Team / Agent", false); err != nil || !slices.Equal(got, []string{"README"}) {
				t.Errorf("the next base merge = %q, %v; want the conflict in README", got, err)
			}
		})
	}
}

// CLR-573: a merge the agent resolved and staged but did not commit is
// committed as the merge it is.
func TestDockerCommitKeepsResolvedMerge(t *testing.T) {
	ctx := context.Background()
	w := conflictWorld(t)
	w.startMerge(t)
	writeFile(t, w.clone, "README", "both\n")
	repoGit(t, w.clone, "add", "README")

	if ok, err := w.d.Commit(ctx, w.dir, "Team / Agent", "CSR-1: work"); !ok || err != nil {
		t.Fatalf("Commit = %v, %v", ok, err)
	}
	if got := repoGit(t, w.clone, "show", "HEAD:README"); got != "both" {
		t.Errorf("README = %q, want the resolution", got)
	}
	if got, err := w.d.MergeBase(ctx, w.dir, "main", "Team / Agent", false); err != nil || got != nil {
		t.Errorf("the next base merge = %q, %v; want none left", got, err)
	}
	if got, want := repoGit(t, w.clone, "rev-parse", "HEAD^2"), repoGit(t, w.clone, "rev-parse", "origin/main"); got != want {
		t.Errorf("second parent %s, want main's %s", got, want)
	}
}

// CLR-573: unresolved files that no merge left are an error that names them;
// nothing is committed and the clone stays as it is.
func TestDockerCommitRefusesOtherConflicts(t *testing.T) {
	for name, start := range map[string]func(t *testing.T, clone string){
		"rebase":      func(t *testing.T, c string) { agentGitFails(t, c, "rebase", "origin/main") },
		"cherry-pick": func(t *testing.T, c string) { agentGitFails(t, c, "cherry-pick", "origin/main") },
		"stash": func(t *testing.T, c string) {
			writeFile(t, c, "README", "stashed\n")
			repoGit(t, c, "stash")
			commitFiles(t, c, map[string]string{"README": "newer\n"})
			agentGitFails(t, c, "stash", "pop")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := conflictWorld(t)
			start(t, w.clone)
			head, status := repoGit(t, w.clone, "rev-parse", "HEAD"), repoGit(t, w.clone, "status", "--porcelain")

			ok, err := w.d.Commit(context.Background(), w.dir, "Team / Agent", "CSR-1: work")
			if ok || err == nil || !strings.Contains(err.Error(), `unresolved conflicts in ["README"]`) {
				t.Fatalf("Commit = %v, %v; want an error that names README", ok, err)
			}
			if got := repoGit(t, w.clone, "rev-parse", "HEAD"); got != head {
				t.Errorf("HEAD moved to %s", got)
			}
			if got := repoGit(t, w.clone, "status", "--porcelain"); got != status {
				t.Errorf("status %q, want it unchanged: %q", got, status)
			}
		})
	}
}
