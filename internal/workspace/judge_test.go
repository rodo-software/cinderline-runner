package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// CLR-433: a judge's checkout of two entries, each of several commits by
// different authors, holds the start branch at the start commit and
// entry-a and entry-b, each one commit on the start with its real branch
// head's files and the fixed neutral author, committer, date and message.
// Nothing else: no other ref, no remote, no alternates, no file in .git
// naming a real branch, and no commit of the entries' own history readable
// by its hash. Nothing is pushed.
func TestDockerJudge(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	var hidden []string // every commit of the entries' own history
	for _, e := range []struct{ ref, a, b string }{{"CSR-5", "Alice", "Bob"}, {"CSR-6", "Carol", "Dan"}} {
		repoGit(t, w.other, "checkout", "--quiet", "-b", "cinderline/"+e.ref, w.base)
		for i, author := range []string{e.a, e.b, e.a} {
			file := filepath.Join(w.other, e.ref+"-"+author)
			if err := os.WriteFile(file, []byte(strings.Repeat("x", i+1)), 0o644); err != nil {
				t.Fatal(err)
			}
			repoGit(t, w.other, "add", "--all")
			repoGit(t, w.other, "-c", "user.name="+author, "-c", "user.email="+author+"@team.example", "commit", "--quiet", "-m", e.ref+": by "+author)
			hidden = append(hidden, repoGit(t, w.other, "rev-parse", "HEAD"))
		}
		repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/cinderline/"+e.ref)
	}
	repoGit(t, w.other, "checkout", "--quiet", "main")
	commitFiles(t, w.other, map[string]string{"newer": "n"}) // the base moves on after the start
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	forgeRefs := repoGit(t, w.forge, "for-each-ref", "--format=%(objectname) %(refname)")

	dir, err := w.d.Judge(ctx, "cinderline/CSR-9", w.base[:7], []Entry{{"entry-a", "cinderline/CSR-5"}, {"entry-b", "cinderline/CSR-6"}})
	if err != nil || dir != "/runs/CSR-9" {
		t.Fatalf("Judge = %q, %v; want /runs/CSR-9", dir, err)
	}
	clone := filepath.Join(filepath.Dir(w.clone), "CSR-9")
	if got := repoGit(t, clone, "for-each-ref", "--format=%(refname)"); got != "refs/heads/entry-a\nrefs/heads/entry-b\nrefs/heads/start" {
		t.Errorf("for-each-ref = %q, want the start and the two entries only", got)
	}
	if got := repoGit(t, clone, "rev-parse", "--abbrev-ref", "HEAD"); got != "start" {
		t.Errorf("HEAD on %q, want start", got)
	}
	if got := repoGit(t, clone, "rev-parse", "HEAD"); got != w.base {
		t.Errorf("HEAD at %s, want the start %s", got, w.base)
	}
	if got := repoGit(t, clone, "status", "--porcelain"); got != "" {
		t.Errorf("working tree not clean: %q", got)
	}
	const neutral = "Entry entry@localhost 2000-01-01T00:00:00+00:00 Entry entry@localhost 2000-01-01T00:00:00+00:00 Entry"
	for name, real := range map[string]string{"entry-a": "cinderline/CSR-5", "entry-b": "cinderline/CSR-6"} {
		if got := repoGit(t, clone, "rev-list", "--parents", "-n", "1", name); got != repoGit(t, clone, "rev-parse", name)+" "+w.base {
			t.Errorf("%s: rev-list --parents = %q, want one parent, the start", name, got)
		}
		if got, want := repoGit(t, clone, "rev-parse", name+"^{tree}"), repoGit(t, w.forge, "rev-parse", real+"^{tree}"); got != want {
			t.Errorf("%s: tree %s, want %s's %s", name, got, real, want)
		}
		if got := repoGit(t, clone, "log", "-1", "--format=%an %ae %aI %cn %ce %cI %B", name); got != neutral {
			t.Errorf("%s: %q, want %q", name, got, neutral)
		}
	}
	if got := repoGit(t, clone, "remote"); got != "" {
		t.Errorf("remotes %q", got)
	}
	if _, err := os.Stat(filepath.Join(clone, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
		t.Errorf("the checkout has alternates (%v)", err)
	}
	for _, c := range hidden {
		if err := exec.Command("git", "-C", clone, "cat-file", "-e", c).Run(); err == nil {
			t.Errorf("%s of an entry's history can be read by its hash", c)
		}
	}
	err = filepath.WalkDir(filepath.Join(clone, ".git"), func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || strings.Contains(p, string(filepath.Separator)+"objects"+string(filepath.Separator)) {
			return err
		}
		b, err := os.ReadFile(p)
		if s := string(b); strings.Contains(s, "cinderline/") || strings.Contains(s, "CSR-") || strings.Contains(s, w.repo) {
			t.Errorf("%s names a real branch or the bare clone: %q", p, s)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	repoGit(t, clone, "fsck", "--no-progress", "--no-dangling", "--connectivity-only")
	if got := repoGit(t, w.forge, "for-each-ref", "--format=%(objectname) %(refname)"); got != forgeRefs {
		t.Errorf("the forge changed: %q, was %q", got, forgeRefs)
	}
}

// CLR-433: an entry branch the forge lacks ends the judge's prepare with an
// error naming the entry's neutral name, never its branch; a start the
// repository lacks is start_commit_missing; names and branches that are
// not safe never reach git.
func TestDockerJudgeRefuses(t *testing.T) {
	w := newGitWorld(t)
	ctx := context.Background()
	_, err := w.d.Judge(ctx, "cinderline/CSR-9", w.base, []Entry{{"entry-a", "cinderline/CSR-404"}})
	if err == nil || !strings.Contains(err.Error(), "entry-a") || strings.Contains(err.Error(), "CSR-404") {
		t.Errorf("missing branch: %v; want an error naming entry-a only", err)
	}
	_, err = w.d.Judge(ctx, "cinderline/CSR-9", "deadbee", []Entry{{"entry-a", "cinderline/CSR-1"}})
	if c := text.Of(err); c.Code != "start_commit_missing" || c.Values["commit"] != "deadbee" {
		t.Errorf("missing start: %v (%+v)", err, c)
	}
	for _, bad := range [][]Entry{
		{{"entry-a", "main"}},
		{{"entry-a", "cinderline/../x"}},
		{{"--force", "cinderline/CSR-1"}},
		{{"start", "cinderline/CSR-1"}},
		{{"entry-a", "cinderline/CSR-1"}, {"entry-a", "cinderline/CSR-1"}},
	} {
		if _, err := w.d.Judge(ctx, "cinderline/CSR-9", w.base, bad); err == nil {
			t.Errorf("Judge(%v) = nil error", bad)
		}
	}
	if _, err := w.d.Judge(ctx, "cinderline/CSR-9", "main", nil); err == nil {
		t.Error("a start that is no hash went to git")
	}
}
