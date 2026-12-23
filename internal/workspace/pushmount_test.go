package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// asMounted makes the host's git see what the container of its command does:
// while it runs, the other clone and the helper's bare clone are moved away
// unless the command mounts them.
func (w *gitWorld) asMounted(t *testing.T, other string) {
	x := w.d.Exec
	w.d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		mounted := func(volume string) bool {
			return slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, volume) })
		}
		hide := map[string]bool{other: !mounted("cinderline-CSR-runs:/runs"), w.repo: !mounted("cinderline-CSR-repo:/repo")}
		for p, hidden := range hide {
			if !hidden {
				continue
			}
			away := filepath.Join(filepath.Dir(w.forge), "hidden-"+filepath.Base(p))
			if err := os.Rename(p, away); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Rename(away, p); err != nil {
					t.Fatal(err)
				}
			}()
		}
		return x(ctx, env, argv...)
	}
}

// plant makes branch of the clone a link to the file target, with objects as
// the clone's alternates. The link points nowhere in the agent's container;
// how "packed", the branch is in packed-refs too, which git reads there
// instead; how "hash", the branch and HEAD hold target's commit, no link.
func plant(t *testing.T, clone, branch, target, objects, how string) {
	t.Helper()
	repoGit(t, clone, "checkout", "--quiet", "--detach")
	if how == "packed" {
		repoGit(t, clone, "pack-refs", "--all")
	}
	ref := filepath.Join(clone, ".git", "refs", "heads", filepath.FromSlash(branch))
	if err := errors.Join(os.MkdirAll(filepath.Dir(ref), 0o755), os.RemoveAll(ref), os.Symlink(target, ref)); err != nil {
		t.Fatal(err)
	}
	if how == "hash" {
		commit, err := os.ReadFile(target)
		if err := errors.Join(err, os.Remove(ref), os.WriteFile(ref, commit, 0o644), os.WriteFile(filepath.Join(clone, ".git", "HEAD"), commit, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	alternates, err := os.OpenFile(filepath.Join(clone, ".git", "objects", "info", "alternates"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = alternates.WriteString(objects + "\n")
	if err := errors.Join(err, alternates.Close()); err != nil {
		t.Fatal(err)
	}
}

// CLR-579: a clone whose branch is a link to another clone's, or its commit,
// with that clone's objects as alternates, gives the forge and the helper's clone none
// of the other's commits: not on a push, a rescue push or a save.
func TestDockerPushTakesNothingOfAnotherClone(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"link", "packed", "hash"} {
		w := newGitWorld(t)
		victim := filepath.Join(filepath.Dir(w.clone), "CSR-2")
		repoGit(t, filepath.Dir(w.clone), "clone", "--quiet", "--shared", w.repo, victim)
		repoGit(t, victim, "checkout", "--quiet", "-b", "cinderline/CSR-2")
		secret := commitFiles(t, victim, map[string]string{"unpushed": "u"})
		commitFiles(t, w.clone, map[string]string{"own": "o"})
		plant(t, w.clone, w.branch, filepath.Join(victim, ".git", "refs", "heads", "cinderline", "CSR-2"), filepath.Join(victim, ".git", "objects"), how)
		w.asMounted(t, victim)

		const rescue = "cinderline/rescue/CSR-1-1234567"
		_, pushErr := w.d.Push(ctx, w.dir, w.branch, "main", "")
		_, rescueErr := w.d.PushTo(ctx, w.dir, w.branch, "main", "", rescue, "")
		if _, err := w.d.SaveBranches(ctx, w.dir); (err != nil) != (how == "hash") { // a commit the clone lacks
			t.Errorf("%s: SaveBranches = %v", how, err)
		}
		if how != "packed" && (pushErr == nil || rescueErr == nil) { // packed: its own commit goes
			t.Errorf("%s: Push = %v, rescue = %v; want both to fail", how, pushErr, rescueErr)
		}
		for _, repo := range []string{w.forge, w.repo} {
			if refs := repoGit(t, repo, "for-each-ref", "--contains", w.base, "--format=%(objectname) %(refname)"); strings.Contains(refs, secret) {
				t.Errorf("%s: %s has the other clone's commit:\n%s", how, filepath.Base(repo), refs)
			}
		}
	}
}

// CLR-579: an entry of a comparison whose branch is a link to another run's
// in the helper's clone, which its own container does not mount, pushes only
// what is in its own clone (decision 2026-12-15-comparison-entries point 7).
func TestDockerPushOfAnEntryTakesNoOtherBranch(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	secret := commitFiles(t, w.other, map[string]string{"theirs": "t"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/CSR-2")
	if _, _, err := w.d.Prepare(ctx, "cinderline/CSR-3", "main", w.base, true); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(filepath.Dir(w.clone), "CSR-3")
	own := commitFiles(t, clone, map[string]string{"own": "o"})
	plant(t, clone, "cinderline/CSR-3", filepath.Join(w.repo, "refs", "heads", "cinderline", "CSR-2"), filepath.Join(w.repo, "objects"), "packed")
	w.asMounted(t, w.clone)

	_, err := w.d.Push(ctx, "/runs/CSR-3", "cinderline/CSR-3", "main", "")
	if got := w.forgeHead(t, "cinderline/CSR-3"); got == secret || err == nil && got != own {
		t.Errorf("Push = %v with the forge at %s; want the entry's own %s, not the other run's %s", err, got, own, secret)
	}
}
