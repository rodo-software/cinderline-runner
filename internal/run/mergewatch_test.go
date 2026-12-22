package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// unmergeableFact is ref's fact with only Forgejo's mergeable: false.
func unmergeableFact(ref string) cinderline.MergeCheckFact {
	return cinderline.MergeCheckFact{Ref: ref, PullRequest: "open", Reason: new("The forge says it cannot be merged as it is."), ReasonCode: "merge_check_unmergeable"}
}

// App decision 2026-12-22-watched-merge-problems: a watched pull request
// that is open or failed and that the forge calls conflicting or not
// mergeable gets a trial of the base merge. A conflict replaces the forge's
// reason; a clean or failed trial leaves it, a failed one logged. Nothing
// but the trial is asked of the workspace, and no merge of the forge.
func TestAWatchedMergeProblemTriesTheBaseMerge(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f.fg.MergeStates = []forge.MergeStateReply{
		{State: forge.MergePending, Unmergeable: true}, {State: forge.MergePending, Unmergeable: true}, {State: forge.MergePending, Unmergeable: true},
		{State: forge.MergeFailed, Conflict: true, Running: true, Failed: []forge.Check{{Name: "ci"}}},
		{State: forge.MergePending, MergeStatus: "blocked"}, {State: forge.MergePending}, {State: forge.MergeMerged, Unmergeable: true}, {Err: errors.New("forge down")},
	}
	f.ws.Trials = []workspace.MergeBaseReply{{Conflicts: []string{"a.go", "b.go"}}, {}, {Err: errors.New("no such branch")}, {Conflicts: []string{"c.go"}}}
	facts := f.p.watchChecks(context.Background(), proj, []string{"CSR-1", "CSR-2", "CSR-3", "CSR-4", "CSR-5", "CSR-6", "CSR-7", "CSR-8", "../x"}, true)
	want := []cinderline.MergeCheckFact{
		{Ref: "CSR-1", PullRequest: "open", Conflicts: []string{"a.go", "b.go"}, Reason: new("Merging the base branch main into the branch conflicts in: a.go, b.go"), ReasonCode: "base_conflicts", ReasonValues: map[string]any{"base": "main", "files": "a.go, b.go"}},
		unmergeableFact("CSR-2"), unmergeableFact("CSR-3"),
		{Ref: "CSR-4", PullRequest: "failed", Running: true, Checks: []cinderline.FailedCheck{{Name: "ci"}}, Conflicts: []string{"c.go"}, Reason: new("Merging the base branch main into the branch conflicts in: c.go"), ReasonCode: "base_conflicts", ReasonValues: map[string]any{"base": "main", "files": "c.go"}},
		{Ref: "CSR-5", PullRequest: "open", Reason: new("The forge's merge status is blocked."), ReasonCode: "merge_check_status", ReasonValues: map[string]any{"status": "blocked"}},
		{Ref: "CSR-6", PullRequest: "open"}, {Ref: "CSR-7", PullRequest: "merged"},
		{Ref: "CSR-8", PullRequest: "unknown", Reason: new("The runner could not read the pull request on the forge: forge down"), ReasonCode: "merge_state_unread", ReasonValues: map[string]any{"error": "forge down"}},
	}
	if !reflect.DeepEqual(facts, want) {
		t.Errorf("facts = %+v\nwant    %+v", facts, want)
	}
	var tried []workspace.Call
	for _, ref := range []string{"CSR-1", "CSR-2", "CSR-3", "CSR-4"} {
		tried = append(tried, workspace.Call{Method: "Conflicts", Args: []any{"cinderline/" + ref, "main"}})
	}
	if got := f.ws.Calls(); !reflect.DeepEqual(got, tried) {
		t.Errorf("workspace calls %v, want only the trials %v", got, tried)
	}
	for _, c := range f.fg.Calls() {
		if c.Method != "MergeState" {
			t.Errorf("forge call %v, want only reads of the merge state", c)
		}
	}
	if got := strings.Count(logs.String(), "base merge not tried"); got != 1 || !strings.Contains(logs.String(), "no such branch") {
		t.Errorf("%d failed trials logged, want CSR-3's: %s", got, logs.String())
	}
}

// While Docker is not fine the loop does no Docker work, so a watched pull
// request is only read (decision 2026-12-04-docker-watched).
func TestAWatchedMergeProblemWithoutDockerIsOnlyRead(t *testing.T) {
	f := newFixture(t)
	f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending, Unmergeable: true}}
	facts := f.p.watchChecks(context.Background(), proj, []string{"CSR-1"}, false)
	if want := []cinderline.MergeCheckFact{unmergeableFact("CSR-1")}; !reflect.DeepEqual(facts, want) || len(f.ws.Calls()) > 0 {
		t.Errorf("facts = %+v, workspace calls %v; want %+v and none", facts, methods(f.ws), want)
	}
}

// slowTrial is a workspace whose trial waits for release, then sets ended.
type slowTrial struct {
	*workspace.Fake
	release chan struct{}
	ended   *atomic.Bool
}

func (s slowTrial) Conflicts(ctx context.Context, branch, base string) ([]string, error) {
	files, err := s.Fake.Conflicts(ctx, branch, base)
	<-s.release
	s.ended.Store(true)
	return files, err
}

// watchFixture is a project whose every pull request Forgejo calls not
// mergeable and whose base conflicts, once the trial is released.
func watchFixture(t *testing.T) (*fixture, slowTrial) {
	f := newFixture(t)
	f.fg.MergeStates = fill(5, forge.MergeStateReply{State: forge.MergePending, Unmergeable: true})
	f.ws.Trials = fill(5, workspace.MergeBaseReply{Conflicts: []string{"a.go"}})
	ws := slowTrial{f.ws, make(chan struct{}), &atomic.Bool{}}
	f.p.Workspace = ws
	return f, ws
}

// The polls go on while a trial runs, with a person's check read and sent
// as ever and never tried; the watched ref's fact comes on a poll after the
// trial, once. One pass runs at a time: a ref listed during it is left out.
func TestTheLoopPollsWhileATrialRuns(t *testing.T) {
	f, ws := watchFixture(t)
	var sent []string // each fact: the poll, or "later" after the release, its ref and reason
	last := math.MaxInt
	runLoop(t, f, &fakeApp{}, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		for _, c := range req.MergeChecks {
			when := fmt.Sprint(n)
			if n > 3 {
				when = "later"
			}
			sent = append(sent, when+" "+c.Ref+" "+c.ReasonCode)
			if c.Ref == "CSR-7" {
				last = n + 1
			}
		}
		switch n {
		case 0:
			return answer(t, proj, `"merge_checks":["CSR-6","CSR-7"],"merge_watches":["CSR-7"]`)
		case 1:
			return answer(t, proj, `"merge_checks":["CSR-8"],"merge_watches":["CSR-8"]`)
		case 3:
			close(ws.release)
		case last:
			stop()
		}
		return answer(t, proj, `"merge_checks":[],"merge_watches":[]`)
	})
	if want := []string{"1 CSR-6 merge_check_unmergeable", "later CSR-7 base_conflicts"}; !slices.Equal(sent, want) {
		t.Errorf("merge_checks sent = %q, want %q", sent, want)
	}
	if got := f.ws.Trials; len(got) != 4 {
		t.Errorf("%d trials left of 5, want one tried, CSR-7's", len(got))
	}
}

// A loop that drains or stops ends only once its trial has.
func TestTheLoopEndsAfterItsTrial(t *testing.T) {
	for _, how := range []string{"drain", "stop"} {
		f, ws := watchFixture(t)
		drain := make(chan struct{})
		runLoop(t, f, &fakeApp{}, nil, drain, func(n int, _ cinderline.PollRequest, stop func()) reply {
			if n == 1 {
				if how == "drain" {
					close(drain)
				} else {
					stop()
				}
				time.AfterFunc(50*time.Millisecond, func() { close(ws.release) })
			}
			if n == 0 {
				return answer(t, proj, `"merge_checks":["CSR-7"],"merge_watches":["CSR-7"]`)
			}
			return answer(t, proj, `"merge_checks":[]`)
		})
		if !ws.ended.Load() {
			t.Errorf("%s: the loop ended before its trial", how)
		}
	}
}

// An answer without merge_watches, from an older app, is only read, and its
// facts go on the next poll as before.
func TestAnAnswerWithoutWatchesTriesNothing(t *testing.T) {
	f := newFixture(t)
	f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending, Unmergeable: true}}
	app := &fakeApp{onPoll: func(int, cinderline.PollRequest) reply { return answer(t, proj, `"merge_checks":["CSR-6"]`) }}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), watchDone: make(chan []cinderline.MergeCheckFact, 1), review: time.Hour, lastUpkeep: time.Now()}
	l.poll()
	if want := []cinderline.MergeCheckFact{unmergeableFact("CSR-6")}; !reflect.DeepEqual(l.checked, want) || l.watching || slices.Contains(methods(f.ws), "Conflicts") {
		t.Errorf("facts = %+v, watching %v, workspace calls %v; want %+v and no trial", l.checked, l.watching, methods(f.ws), want)
	}
}
