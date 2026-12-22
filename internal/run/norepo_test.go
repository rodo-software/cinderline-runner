package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-480: a project without a repository runs its tickets in a folder of
// their own, with no git and no forge.

// noRepository makes f's project one without a repository, on a workspace
// whose every git call fails and whose folders are made under a temporary
// root, and a forge that fails every call. It returns that root.
func noRepository(t *testing.T, f *fixture) string {
	t.Helper()
	f.p.Config.Repository, f.p.Config.NoRepository = "", true
	f.ws = &workspace.Fake{Root: t.TempDir(), Removes: fill(5, error(nil))}
	f.p.Workspace = f.ws
	f.fg = &forge.Fake{}
	f.p.Forge = func(string) (forge.Forge, error) { return f.fg, nil }
	return f.ws.Root
}

// noGit fails t when the workspace saw any call but the folder's own, or
// the forge any call at all.
func noGit(t *testing.T, f *fixture) {
	t.Helper()
	for _, m := range methods(f.ws) {
		if !slices.Contains([]string{"Folder", "List", "Remove"}, m) {
			t.Errorf("workspace call %s; want no git (calls %v)", m, f.ws.Calls())
		}
	}
	if calls := f.fg.Calls(); len(calls) != 0 {
		t.Errorf("forge calls %v, want none", calls)
	}
}

// hostFile is file in the folder of a turn's dir under root.
func hostFile(root, dir, file string) string { return filepath.Join(root, path.Base(dir), file) }

// Through the loop: the job is claimed and run in an empty folder at the
// clone's place, without branch or base, ends with done, and the folder is
// removed when the app drops the issue, as a clone would be; the report says
// repository false and asks for no review or merge checks, but for held.
func TestAProjectWithoutARepository(t *testing.T) {
	if r := newFixture(t).p; (&loop{p: r, c: (&fakeApp{}).client(t)}).report().Repository != nil {
		t.Error("a project with a repository reports repository")
	}
	f := newFixture(t)
	root := noRepository(t, f)
	f.p.TakeForge = func(kind string) error { t.Errorf("took over forge %q", kind); return nil }
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	var empty bool
	f.cl.OnRun = func(turn client.Turn) {
		entries, err := os.ReadDir(filepath.Join(root, path.Base(turn.Dir)))
		empty = err == nil && len(entries) == 0
		if err := os.WriteFile(hostFile(root, turn.Dir, "notes.md"), []byte("n"), 0o644); err != nil {
			t.Error(err)
		}
	}
	app := &fakeApp{onNext: stepsOf(runNew)}
	dropAt := -1
	polls := runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		switch {
		case dropAt >= 0:
			stop()
		case n == 0:
			return answer(t, proj, `"review":[{"ref":"CSR-7","title":"T","merge":false}],"merge_checks":["CSR-6"],"cancel_merges":["CSR-5"],`+jobJSON)
		case len(req.Running) == 0 && slices.Contains(req.Held, "CSR-1"):
			dropAt = n
			return answer(t, proj, `"held":[{"ref":"CSR-1","session":"drop"}]`)
		}
		return answer(t, proj, "")
	})
	for i, req := range polls {
		if r := req.Report.Repository; r == nil || *r || req.Report.Forge != "" || req.Review != nil || req.MergeChecks != nil || req.CancelMerges != nil || len(req.Report.Errors) > 0 {
			t.Errorf("poll %d: repository %v, forge %q, review %v, merge checks %v, cancel merges %v, errors %+v", i, r, req.Report.Forge, req.Review, req.MergeChecks, req.CancelMerges, req.Report.Errors)
		}
	}
	if dropAt < 0 {
		t.Fatal("no poll held CSR-1 after its run")
	}
	app.mu.Lock()
	claims := slices.Clone(app.claims)
	app.mu.Unlock()
	if len(claims) != 1 || claims[0].req.Workspace.Branch != "" || claims[0].req.Workspace.Base != "" {
		t.Fatalf("claims %+v", claims)
	}
	reqs := app.requests()
	first, err := json.Marshal(reqs[0].Workspace)
	if err != nil || strings.Contains(string(first), `"branch"`) || strings.Contains(string(first), `"base"`) || strings.Contains(string(first), `"start"`) {
		t.Errorf("first workspace %s, %v; want no branch, base or start", first, err)
	}
	if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "finished" || lasts[0].Changed != nil {
		t.Errorf("lasts %+v; want one finished turn without changed", lasts)
	}
	if ts := turns(f.cl); len(ts) != 1 || ts[0].Dir != "/runs/CSR-1" || !ts[0].Isolated || !empty {
		t.Errorf("turns %+v, empty folder %v", ts, empty)
	}
	if !slices.Contains(methods(f.ws), "Remove") {
		t.Errorf("workspace calls %v; the folder was not removed", f.ws.Calls())
	}
	if _, err := os.Stat(filepath.Join(root, "CSR-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder is still there: %v", err)
	}
	if _, ok := f.p.readNote("CSR-1"); ok {
		t.Error("the note is still there")
	}
	noGit(t, f)
	if !f.p.Status().NoRepository {
		t.Error("the status does not say no repository")
	}
}

// A follow-up of the ticket resumes its session in the folder its first
// run left, with the file in it; another ticket's turn gets a folder of its
// own, empty. Without the folder the session is not resumed.
func TestAFolderIsKeptForItsTicketOnly(t *testing.T) {
	f := newFixture(t)
	root := noRepository(t, f)
	f.cl.Runs = []client.RunReply{ok("s1", ""), ok("s1", ""), ok("s2", ""), ok("s3", "")}
	var seen []bool // whether each turn saw the first turn's file
	f.cl.OnRun = func(turn client.Turn) {
		_, err := os.Stat(hostFile(root, turn.Dir, "notes.md"))
		seen = append(seen, err == nil)
		if err := os.WriteFile(hostFile(root, turn.Dir, "notes.md"), []byte("n"), 0o644); err != nil {
			t.Error(err)
		}
	}
	other := soloJob()
	other.Issue.Ref = "CSR-3"
	runOther := strings.Replace(runNew, "CSR-1", "CSR-3", 1)
	runResume := strings.Replace(runNew, `"session":"new"`, `"session":"resume"`, 1)
	for _, r := range []struct {
		jb   cinderline.Job
		step string
	}{{soloJob(), runNew}, {soloJob(), runResume}, {other, runOther}} {
		if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(r.step)}).client(t), proj, r.jb, 0); err != nil {
			t.Fatal(err)
		}
	}
	if ts := turns(f.cl); len(ts) != 3 || ts[1].SessionID != "s1" || ts[2].Dir != "/runs/CSR-3" || ts[2].SessionID != "" {
		t.Fatalf("turns %+v", ts)
	}
	if !slices.Equal(seen, []bool{false, true, false}) {
		t.Errorf("the file was seen %v; want only by the follow-up", seen)
	}
	// The folder is lost: the next run starts fresh, in an empty one.
	if err := os.RemoveAll(filepath.Join(root, "CSR-1")); err != nil {
		t.Fatal(err)
	}
	app := &fakeApp{onNext: stepsOf(runNew)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); err != nil {
		t.Fatal(err)
	}
	if rs := app.requests(); len(rs[0].Sessions) != 0 || seen[3] {
		t.Errorf("sessions %+v, file seen %v; want a fresh session in an empty folder", rs[0].Sessions, seen[3])
	}
	noGit(t, f)
}

// stop and the runner's own stop push nothing and answer not_pushed; a
// check, publish or resolve step is a contract error; a sub-issue's turn
// is not committed; the outbox is attached as today.
func TestStepsWithoutARepository(t *testing.T) {
	for _, step := range []string{`{"kind":"stop"}`, `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, `{"kind":"publish"}`, `{"kind":"resolve","agent":"Coder","session":"new","prompt":"Fix."}`} {
		f := newFixture(t)
		noRepository(t, f)
		f.cl.Runs = []client.RunReply{ok("s1", "")}
		leave(t, f, map[string]string{"shot.png": "PNG"})
		app := &fakeApp{onNext: stepsOf(runSub, step, `{"kind":"stop"}`)}
		if _, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); err != nil {
			t.Fatal(err)
		}
		lasts := app.lasts()
		if len(lasts) < 2 || lasts[1].Step != "stop" || lasts[1].Outcome != "not_pushed" || lasts[1].Commit != nil {
			t.Fatalf("%s: lasts %+v", step, lasts)
		}
		if own := lasts[1].Error != nil; own != (step != `{"kind":"stop"}`) {
			t.Errorf("%s: error %v", step, deref(lasts[1].Error))
		}
		if up := app.uploadsSoFar(); len(up) != 1 || up[0].ref != "CSR-1.1" {
			t.Errorf("%s: uploads %+v", step, up)
		}
		noGit(t, f)
	}
}

// A Project Manager conversation works in a folder of its own, kept while
// its note keeps the session, which resumes in it; nothing is refreshed.
func TestAProjectManagerWithoutARepository(t *testing.T) {
	f := newFixture(t)
	root := noRepository(t, f)
	f.cl.Runs = []client.RunReply{ok("m1", ""), ok("m1", "")}
	f.cl.OnRun = func(turn client.Turn) {
		if err := os.WriteFile(hostFile(root, turn.Dir, "plan.md"), []byte("p"), 0o644); err != nil {
			t.Error(err)
		}
	}
	resume := strings.Replace(managerRun, `"session":"new"`, `"session":"resume"`, 1)
	for _, step := range []string{managerRun, resume} {
		if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(step)}).client(t), proj, managerJob(), managerSlot); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "CSR-2", "plan.md")); err != nil {
			t.Errorf("the conversation's folder is not kept: %v", err)
		}
	}
	if ts := turns(f.cl); len(ts) != 2 || ts[0].Dir != "/runs/CSR-2" || ts[1].SessionID != "m1" {
		t.Errorf("turns %+v", ts)
	}
	if slices.Contains(methods(f.ws), "Remove") {
		t.Error("the folder of a kept session was removed")
	}
	noGit(t, f)
}

// Before the claim: the docker environment and a comparison's entry or
// judge are refused, and a job without either needs no forge or base.
func TestNoRepositoryJobs(t *testing.T) {
	f := newFixture(t)
	noRepository(t, f)
	docker := proj
	docker.Environment = "docker"
	entry, judge := soloJob(), managerJob()
	entry.StartCommit = "abc1234"
	judge.Entries = []cinderline.JudgeEntry{{Name: "a", Branch: "cinderline/CSR-5"}}
	for _, tt := range []struct {
		proj cinderline.Project
		jb   cinderline.Job
		want error
	}{
		{docker, soloJob(), errNoRepositoryCompose},
		{proj, entry, errNoRepositoryComparison},
		{proj, judge, errNoRepositoryComparison},
		{proj, soloJob(), nil},
	} {
		fg, base, err := f.p.checkJob(context.Background(), tt.proj, tt.jb)
		if !errors.Is(err, tt.want) || fg != nil || base != "" {
			t.Errorf("checkJob = %v, %q, %v; want %v", fg, base, err, tt.want)
		}
	}
	noGit(t, f)
}
