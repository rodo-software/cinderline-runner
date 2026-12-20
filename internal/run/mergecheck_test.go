package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// App decision 2026-12-10-check-merge-status: a merge check reads the
// state of each listed issue's pull request and does nothing else, not
// even for a stranded clone, a branch behind the base or a failed head; a
// ref that is no issue ref is left out, and one the forge cannot answer for
// is unknown, with the error (app decision 2026-12-20-merge-check-notes).
func TestAMergeCheckOnlyReadsThePullRequest(t *testing.T) {
	f := newFixture(t)
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: workspace.RunsPath + "/CSR-3", Branch: "cinderline/CSR-3"}}}}
	f.ws.Behinds = []workspace.BehindReply{{Branches: []string{"cinderline/CSR-2", "cinderline/CSR-5"}}}
	f.fg.MergeStates = []forge.MergeStateReply{
		{State: forge.MergeMerged}, {State: forge.MergePending}, noPull,
		{Err: errors.New("forge down")}, {State: forge.MergeFailed, Failed: []forge.Check{{Name: "ci"}}},
	}
	facts := f.p.mergeChecks(context.Background(), proj, []string{"CSR-1", "CSR-2", "CSR-3", "CSR-4", "../x", "CSR-5"})
	want := []cinderline.MergeCheckFact{{Ref: "CSR-1", PullRequest: "merged"}, {Ref: "CSR-2", PullRequest: "open"}, {Ref: "CSR-3", PullRequest: "none"},
		{Ref: "CSR-4", PullRequest: "unknown", Reason: new("The runner could not read the pull request on the forge: forge down"), ReasonCode: "merge_state_unread", ReasonValues: map[string]any{"error": "forge down"}},
		{Ref: "CSR-5", PullRequest: "failed"}}
	if !reflect.DeepEqual(facts, want) {
		t.Errorf("facts = %+v, want %+v", facts, want)
	}
	var branches []string
	for _, c := range f.fg.Calls() {
		if c.Method != "MergeState" {
			t.Errorf("forge call %s; a check only reads the merge state", c.Method)
			continue
		}
		branches = append(branches, c.Args[0].(string))
	}
	if !slices.Equal(branches, []string{"cinderline/CSR-1", "cinderline/CSR-2", "cinderline/CSR-3", "cinderline/CSR-4", "cinderline/CSR-5"}) {
		t.Errorf("branches read %v", branches)
	}
	if got := methods(f.ws); len(got) > 0 {
		t.Errorf("workspace calls %v; a check pushes, prepares and merges nothing", got)
	}
}

// The loop asks for the merge checks on every poll, and sends what it read
// for an answer's refs on the next one, once.
func TestTheLoopSendsTheMergeChecksOnTheNextPoll(t *testing.T) {
	f := newFixture(t)
	f.fg.MergeStates = []forge.MergeStateReply{{Err: errors.New("401 Unauthorized")}, {State: forge.MergeMerged}}
	var reqs []cinderline.PollRequest
	app := &fakeApp{onPoll: func(n int, req cinderline.PollRequest) reply {
		reqs = append(reqs, req)
		if n == 0 {
			return answer(t, proj, `"merge_checks":["CSR-6","CSR-7"]`)
		}
		return answer(t, proj, `"merge_checks":[]`)
	}}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Hour, lastUpkeep: time.Now()}
	for range 3 {
		l.poll()
	}
	unread := "The runner could not read the pull request on the forge: 401 Unauthorized"
	want := [][]cinderline.MergeCheckFact{{}, {
		{Ref: "CSR-6", PullRequest: "unknown", Reason: &unread, ReasonCode: "merge_state_unread", ReasonValues: map[string]any{"error": "401 Unauthorized"}},
		{Ref: "CSR-7", PullRequest: "merged"},
	}, {}}
	if len(reqs) != len(want) {
		t.Fatalf("%d polls, want %d", len(reqs), len(want))
	}
	for i, r := range reqs {
		if r.MergeChecks == nil || !reflect.DeepEqual(r.MergeChecks, want[i]) {
			t.Errorf("poll %d merge_checks = %#v, want %#v", i, r.MergeChecks, want[i])
		}
	}
}

// With no forge for the project, every listed issue ref is unknown, with
// why (app decision 2026-12-20-merge-check-notes).
func TestAMergeCheckWithoutAForgeIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.p.Forge = func(string) (forge.Forge, error) { return nil, errors.New("no token for forgejo") }
	facts := f.p.mergeChecks(context.Background(), proj, []string{"CSR-1", "../x", "CSR-2"})
	reason := "The runner has no forge for this project: no token for forgejo"
	values := map[string]any{"error": "no token for forgejo"}
	want := []cinderline.MergeCheckFact{
		{Ref: "CSR-1", PullRequest: "unknown", Reason: &reason, ReasonCode: "no_forge", ReasonValues: values},
		{Ref: "CSR-2", PullRequest: "unknown", Reason: &reason, ReasonCode: "no_forge", ReasonValues: values},
	}
	if !reflect.DeepEqual(facts, want) {
		t.Errorf("facts = %+v, want %+v", facts, want)
	}
}

// A runner that is stopping answers nothing it could not read: no answer is
// the truth then.
func TestACancelledMergeCheckSendsNoUnknown(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.fg.MergeStates = []forge.MergeStateReply{{Err: context.Canceled}}
	if facts := f.p.mergeChecks(ctx, proj, []string{"CSR-1", "CSR-2"}); len(facts) != 0 {
		t.Errorf("facts = %+v, want none", facts)
	}
	f.p.Forge = func(string) (forge.Forge, error) { return nil, errors.New("no token for forgejo") }
	if facts := f.p.mergeChecks(ctx, proj, []string{"CSR-1"}); len(facts) != 0 {
		t.Errorf("without a forge: facts = %+v, want none", facts)
	}
}
