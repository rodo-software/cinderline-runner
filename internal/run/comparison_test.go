package run

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

const startHash = "0123456789abcdef0123456789abcdef01234567"

// pushOnly is the publish step of an entry of a comparison.
const pushOnly = `{"kind":"publish","push_only":true}`

// entryJob is soloJob as an entry of a comparison with an abbreviated start commit.
func entryJob() cinderline.Job {
	jb := soloJob()
	jb.StartCommit = startHash[:7]
	return jb
}

// CL-771: an entry's branch starts from its start commit, reported in full
// on the first request only; no base is merged in at the start or at the
// push_only publish, which pushes and asks the forge nothing, and reports
// the commit, the compare page and the diff from the start commit.
func TestAnEntryStartsFromItsCommitAndOnlyPushes(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1", Start: startHash}}
	f.ws.Diffs = []workspace.DiffReply{{Diff: workspace.Diff{Start: startHash, Files: 2, Insertions: 5, Deletions: 1, Commits: 3}}}
	f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew, pushOnly)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, entryJob(), 0); err != nil {
		t.Fatal(err)
	}
	reqs := app.requests()
	if s := reqs[0].Workspace.Start; s == nil || *s != startHash {
		t.Errorf("first workspace.start = %v, want %s", s, startHash)
	}
	for _, r := range reqs[1:] {
		if r.Workspace.Start != nil {
			t.Errorf("a later request has workspace.start %s", *r.Workspace.Start)
		}
	}
	if got := calls(f.ws, "Prepare", "MergeBase", "Diff", "Push"); !slices.EqualFunc(got, []workspace.Call{
		{Method: "Prepare", Args: []any{"cinderline/CSR-1", "main", startHash[:7]}},
		{Method: "Diff", Args: []any{"/runs/CSR-1", startHash}},
		{Method: "Push", Args: []any{"/runs/CSR-1", "cinderline/CSR-1", "main", ""}},
	}, func(a, b workspace.Call) bool { return a.Method == b.Method && slices.Equal(a.Args, b.Args) }) {
		t.Errorf("workspace calls = %+v; want the start commit prepared, no base merged, one push", got)
	}
	if c := f.fg.Calls(); len(c) != 0 {
		t.Errorf("forge calls = %+v, want none", c)
	}
	last := app.lasts()[1]
	want := &cinderline.Diff{Files: 2, Insertions: 5, Deletions: 1, Commits: 3}
	if last.Outcome != "published" || deref(last.Commit) != "abc123" || last.PullRequest != nil || last.Merge != nil ||
		deref(last.CompareURL) != "https://forge.example/compare/"+startHash+"...cinderline/CSR-1" || last.Diff == nil || *last.Diff != *want {
		t.Errorf("publish = %s, compare_url %q, diff %+v; want published with commit, compare_url and diff, no pull request", show(last), deref(last.CompareURL), last.Diff)
	}
}

// CL-771: a job without a start commit whose branch the run created reports
// the base's tip it started from, and merges no base into it.
func TestANewBranchReportsWhereItStarted(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1", Start: startHash}}
	app := &fakeApp{onNext: stepsOf()}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Workspace.Start; s == nil || *s != startHash {
		t.Errorf("workspace.start = %v, want %s", s, startHash)
	}
	if got := calls(f.ws, "MergeBase"); len(got) != 0 {
		t.Errorf("base merged into a branch just made from it: %+v", got)
	}
}

// CL-771: a push_only publish of a branch with the start commit's files
// pushes nothing and reports unchanged.
func TestAnEntryWithoutChangesIsUnchanged(t *testing.T) {
	f := newFixture(t)
	f.ws.Diffs = []workspace.DiffReply{{Diff: workspace.Diff{Start: startHash, Commits: 1}}}
	app := &fakeApp{onNext: stepsOf(pushOnly)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, entryJob(), 0); err != nil {
		t.Fatal(err)
	}
	if last := app.lasts()[0]; last.Outcome != "unchanged" || deref(last.Commit) != "abc123" || last.CompareURL != nil || last.Diff != nil {
		t.Errorf("publish = %s; want unchanged with the commit", show(last))
	}
	if got := calls(f.ws, "Push", "MergeBase"); len(got) != 0 {
		t.Errorf("calls = %+v, want no push or merge", got)
	}
}

// CL-771: a start commit the repository lacks is reported as a failed
// prepare (CL-805) with the code start_commit_missing and the commit, the
// one code the app acts on.
func TestAMissingStartCommitIsReported(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Err: text.Wrap(errors.New("the repository has no commit deadbee, the start commit of the comparison"),
		"start_commit_missing", text.Values{"commit": "deadbee"})}}
	app := &fakeApp{onNext: stepsOf()}
	if started, err := f.run(t, app); !started || err != nil {
		t.Fatalf("run = %v, %v; want a run the app ends", started, err)
	}
	l := app.lasts()
	if len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != "failed" || l[0].Issue != "CSR-1" ||
		l[0].ErrorCode != "start_commit_missing" || !maps.Equal(l[0].ErrorValues, map[string]any{"commit": "deadbee"}) {
		t.Errorf("lasts %+v; want the prepare failed with start_commit_missing for deadbee", l)
	}
}

// CL-771: a continued entry, whose branch the forge has, reports no start,
// gets no base merged in before its first step, and its push_only publish
// compares with the job's start commit.
func TestAContinuedEntryMergesNoBase(t *testing.T) {
	f := newFixture(t) // Prepare continues the forge's branch
	f.ws.Diffs = []workspace.DiffReply{{Diff: workspace.Diff{Start: startHash, Files: 1, Commits: 1}}}
	app := &fakeApp{onNext: stepsOf(pushOnly)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, entryJob(), 0); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Workspace.Start; s != nil {
		t.Errorf("workspace.start = %s for a continued branch", *s)
	}
	if got := calls(f.ws, "MergeBase", "Diff"); len(got) != 1 || got[0].Method != "Diff" || got[0].Args[1] != startHash[:7] {
		t.Errorf("calls = %+v; want no base merge and a diff from the job's start commit", got)
	}
	if last := app.lasts()[0]; last.Outcome != "published" || last.Diff == nil {
		t.Errorf("publish = %s, diff %+v", show(last), last.Diff)
	}
}

// CLR-432: an entry with isolate_branches gets an isolated clone, its turns
// say so, and its check container mounts no repo volume.
func TestAnIsolatedEntry(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1", Start: startHash}}
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	f.env.Runs = []environment.RunReply{{}}
	jb := entryJob()
	jb.IsolateBranches = true
	app := &fakeApp{onNext: stepsOf(runNew, checkStep, `{"kind":"stop"}`)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	if got := calls(f.ws, "Prepare"); len(got) != 1 || !slices.Equal(got[0].Args, []any{"cinderline/CSR-1", "main", startHash[:7], "isolate"}) {
		t.Errorf("Prepare calls = %+v, want one isolated", got)
	}
	if runs := f.cl.Calls(); len(runs) != 1 || !runs[0].Args[0].(client.Turn).Isolated || !runs[0].Args[0].(client.Turn).OwnState {
		t.Errorf("turns = %+v, want one isolated, on its own state", runs)
	}
	want := []string{"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-1,volume-subpath=CSR-1,volume-nocopy"}
	if c := f.env.Calls(); len(c) != 1 || !slices.Equal(c[0].Args[0].(environment.Spec).Mounts, want) {
		t.Errorf("check calls = %+v, want one with mounts %q", c, want)
	}
}

// CLR-432: an isolated entry's kept clone is fast-forwarded as an isolated
// one, so its own branch is all it fetches.
func TestAnIsolatedEntryResumes(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	f.p.saveNote("CSR-1", Note{Dir: dir, Session: "old", Client: "claude", Origin: "kept", OwnState: true})
	f.ws.FastForwards = []error{nil}
	f.cl.Runs = []client.RunReply{ok("old", "Again.")}
	jb := entryJob()
	jb.IsolateBranches = true
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"new"`, `"resume"`, 1))}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	if got := calls(f.ws, "FastForward"); len(got) != 1 || !slices.Equal(got[0].Args, []any{dir, "cinderline/CSR-1", "isolate"}) {
		t.Errorf("FastForward calls = %+v, want one isolated", got)
	}
	if turn := turns(f.cl)[0]; turn.Dir != dir || !turn.Isolated || !turn.OwnState {
		t.Errorf("turn = %+v, want the kept clone, isolated, on its own state", turn)
	}
}

// CLR-448: a person's combine for an isolated entry's diverged branch
// merges the forge's branch in as an isolated clone, so the fetch before
// the merge brings in that branch only.
func TestAnIsolatedEntryCombines(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{clone1.Dir}
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
	f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
	jb := entryJob()
	jb.IsolateBranches = true
	jb.DivergedChoice = &cinderline.DivergedChoice{Choice: "combine", Forge: forgeHead}
	app := &fakeApp{onNext: stepsOf()}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	if got := calls(f.ws, "MergeBase"); len(got) != 1 || !slices.Equal(got[0].Args, []any{clone1.Dir, "cinderline/CSR-1", "Dev / Coder", "isolate"}) {
		t.Errorf("MergeBase calls = %+v, want one of the entry's own branch, isolated", got)
	}
}

// CLR-433: a judge's job, a manager job with entries, gets the judge's
// checkout instead of a refreshed clone, isolated like an entry's: its
// turns mount no repo volume. It commits, pushes and asks the forge nothing.
func TestAJudgeReadsItsCheckout(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
	f.ws.Removes = []error{nil}
	f.cl.Runs = []client.RunReply{ok("s-2", "Judged.")}
	jb := managerJob()
	jb.StartCommit = startHash
	jb.Entries = []cinderline.JudgeEntry{{Name: "entry-a", Branch: "cinderline/CSR-5"}, {Name: "entry-b", Branch: "cinderline/CSR-6"}}
	app := &fakeApp{onNext: stepsOf(managerRun, `{"kind":"stop"}`, `{"kind":"done","session":"paused"}`)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, managerSlot); err != nil {
		t.Fatal(err)
	}
	// Head and Changed only read: the turn's changed fact (CLR-475).
	if got := methods(f.ws); !slices.Equal(got, []string{"InitBase", "Judge", "Head", "Changed"}) {
		t.Errorf("workspace calls = %v, want InitBase, Judge and the turn's reads only", got)
	}
	if got := calls(f.ws, "Judge"); len(got) != 1 || !slices.Equal(got[0].Args, []any{"cinderline/CSR-2", startHash, "[{entry-a cinderline/CSR-5} {entry-b cinderline/CSR-6}]"}) {
		t.Errorf("Judge calls = %+v", got)
	}
	if tr := turns(f.cl); len(tr) != 1 || tr[0].Dir != "/runs/CSR-2" || !tr[0].Isolated || !tr[0].OwnState {
		t.Errorf("turns = %+v, want one isolated in the judge's checkout, on its own state", tr)
	}
	if l := app.lasts(); len(l) != 2 || l[1].Outcome != "not_pushed" {
		t.Errorf("lasts = %+v, want the stop not pushed", l)
	}
	if c := f.fg.Calls(); len(c) != 0 {
		t.Errorf("forge calls = %+v, want none", c)
	}
}

// CLR-516: an entry whose kept session is on the shared state volume, from
// before it had its own folder, starts a new one: its container does not see
// the old. The old session's files go.
func TestAnEntryDropsASharedSession(t *testing.T) {
	f := newFixture(t)
	var forgotten []string
	f.p.deleteSession = func(_ context.Context, ref, s string) error { forgotten = append(forgotten, ref+"/"+s); return nil }
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "old", Client: "claude", Origin: "kept"})
	f.cl.Runs = []client.RunReply{ok("new", "Done.")}
	jb := entryJob()
	jb.IsolateBranches = true
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"kept"}`)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Sessions; len(s) != 0 {
		t.Errorf("reported sessions %+v, want none", s)
	}
	if !slices.Equal(forgotten, []string{"CSR-1/old"}) {
		t.Errorf("sessions deleted %v", forgotten)
	}
	if n, _ := f.p.readNote("CSR-1"); n.Session != "new" || !n.OwnState {
		t.Errorf("note = %+v, want the new session, in its own state", n)
	}
}

// CLR-516: an adopted entry's job is an ordinary one, without
// isolate_branches, but its session is in its own folder, so its turns stay
// there, and its note keeps saying so.
func TestAnAdoptedEntryKeepsItsState(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "old", Client: "claude", Origin: "kept", OwnState: true})
	f.ws.FastForwards = []error{nil}
	f.cl.Runs = []client.RunReply{ok("old", "Again.")}
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"new"`, `"resume"`, 1), `{"kind":"done","session":"kept"}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if turn := turns(f.cl)[0]; turn.Isolated || !turn.OwnState || turn.SessionID != "old" {
		t.Errorf("turn = %+v, want a shared clone and the entry's own state", turn)
	}
	if n, _ := f.p.readNote("CSR-1"); !n.OwnState {
		t.Errorf("note = %+v, want its own state", n)
	}
}

// CLR-516: a judge whose run leaves no session leaves no note or clone, so
// its own state folder goes at the run's end; one with a session keeps it.
func TestAJudgeWithoutASessionLeavesNoState(t *testing.T) {
	for session, want := range map[string][]string{"": {"CSR-2/"}, "s-2": nil} {
		f := newFixture(t)
		var forgotten []string
		f.p.deleteSession = func(_ context.Context, ref, s string) error { forgotten = append(forgotten, ref+"/"+s); return nil }
		f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-2"}}
		f.ws.Removes = []error{nil}
		f.cl.Runs = []client.RunReply{ok(session, "Judged.")}
		jb := managerJob()
		jb.StartCommit = startHash
		jb.Entries = []cinderline.JudgeEntry{{Name: "entry-a", Branch: "cinderline/CSR-5"}}
		app := &fakeApp{onNext: stepsOf(managerRun, `{"kind":"done","session":"kept"}`)}
		if _, err := f.p.run(context.Background(), app.client(t), proj, jb, managerSlot); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(forgotten, want) {
			t.Errorf("session %q: state deleted %q, want %q", session, forgotten, want)
		}
	}
}
