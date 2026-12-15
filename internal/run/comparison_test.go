package run

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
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

// CL-771: a start commit the repository lacks is reported as not started
// with the code start_commit_missing and the commit, the one code the app
// acts on.
func TestAMissingStartCommitIsReported(t *testing.T) {
	f := newFixture(t)
	f.ws.Prepares = []workspace.PrepareReply{{Err: text.Wrap(errors.New("the repository has no commit deadbee, the start commit of the comparison"),
		"start_commit_missing", text.Values{"commit": "deadbee"})}}
	polls := runLoop(t, f, &fakeApp{}, nil, nil, stopAt(2, answer(t, proj, jobJSON)))
	errs := polls[2].Report.Errors
	if len(errs) != 1 || errs[0].Kind != cinderline.KindNotStarted || errs[0].Issue != "CSR-1" ||
		errs[0].MessageCode != "start_commit_missing" || !maps.Equal(errs[0].MessageValues, map[string]any{"commit": "deadbee"}) {
		t.Errorf("report errors %+v; want start_commit_missing for deadbee", errs)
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
