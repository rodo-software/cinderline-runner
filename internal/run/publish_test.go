package run

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// waits records each sleep of the package with the forge calls made
// before it; the func it returns is the record, in order, as "sleep <d>"
// between the method names, with the calls made since the last sleep.
func waits(t *testing.T, f *fixture) func() []string {
	t.Helper()
	var log []string
	seen := 0
	flush := func() {
		calls := f.fg.Calls()
		for _, c := range calls[seen:] {
			log = append(log, c.Method)
		}
		seen = len(calls)
	}
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		flush()
		log = append(log, "sleep "+d.String())
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return func() []string { flush(); return log }
}

// mergeCalls is the RequestMerge and MergeState calls of the fake forge, in order.
func mergeCalls(fg *forge.Fake) []string {
	var out []string
	for _, c := range fg.Calls() {
		if c.Method == "RequestMerge" || c.Method == "MergeState" {
			out = append(out, c.Method)
		}
	}
	return out
}

// mergeNows is the now argument of each RequestMerge of the fake forge, in order.
func mergeNows(fg *forge.Fake) []bool {
	var out []bool
	for _, c := range fg.Calls() {
		if c.Method == "RequestMerge" {
			out = append(out, c.Args[1].(bool))
		}
	}
	return out
}

// sinceMerge is log from the first RequestMerge on, without the other calls.
func sinceMerge(log []string) []string {
	log = log[max(slices.Index(log, "RequestMerge"), 0):]
	return slices.DeleteFunc(slices.Clone(log), func(s string) bool {
		return s != "RequestMerge" && s != "MergeState" && !strings.HasPrefix(s, "sleep")
	})
}

const noAutoMerge = "GitHub has no auto-merge enabled on it"

// CLR-355: on a GitHub repository without branch protection the runner
// waits unprotectedWait before its first look, then waits for the checks as
// always and, once they passed on the pushed head, asks again, which merges
// directly; the step reports merged. CLR-356: GitHub answers the first
// ask, which is not now, with ErrNoAutoMerge on "clean status" too, so
// this is also that path; only the runner's own ask is now.
func TestAMergeWithoutProtectionWaitsThenMergesDirectly(t *testing.T) {
	var log func() []string
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		log, fg = waits(t, f), f.fg
		f.fg.Merges = []error{forge.ErrNoAutoMerge, nil}
		f.fg.MergeStates = []forge.MergeStateReply{
			{State: forge.MergePending, Head: "abc123", Running: true},
			{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge},
			{State: forge.MergeMerged, Head: "abc123"},
		}
	})
	if deref(last.Merge) != "merged" || last.Reason != nil || last.Error != nil {
		t.Errorf("last = %s; want merged without a reason or error", show(last))
	}
	want := []string{"RequestMerge", "sleep " + unprotectedWait.String(),
		"MergeState", "sleep " + mergeEvery.String(),
		"MergeState", "RequestMerge", "MergeState"}
	if got := sinceMerge(log()); !slices.Equal(got, want) {
		t.Errorf("waits and calls = %q, want %q", got, want)
	}
	if got := mergeNows(fg); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("RequestMerge now = %v, want the first ask not now, the merge now", got)
	}
}

// CLR-355: a check that starts inside the wait and fails is reported as
// failed with its checks; nothing is merged.
func TestAMergeWithoutProtectionReportsAFailedCheck(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{forge.ErrNoAutoMerge}
		f.fg.MergeStates = []forge.MergeStateReply{
			{State: forge.MergePending, Head: "abc123", Running: true},
			{State: forge.MergeFailed, Head: "abc123", Failed: []forge.Check{{Name: "test"}}},
		}
		f.fg.CheckLogs = []forge.CheckLogReply{{Log: "FAIL"}}
	})
	if deref(last.Merge) != "failed" || len(last.Checks) != 1 || last.Checks[0].Name != "test" || last.Reason != nil {
		t.Errorf("last = %s; want failed with the check", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"RequestMerge", "MergeState", "MergeState"}) {
		t.Errorf("merge calls = %q; want no second RequestMerge", got)
	}
}

// CLR-355: a refused direct merge is reported once as a refusal, with no
// further attempt.
func TestAMergeWithoutProtectionReportsARefusalOnce(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{forge.ErrNoAutoMerge, forge.RefusedError("GitHub", 409, "Head branch was modified. Review and try the merge again.")}
		f.fg.MergeStates = fill(3, forge.MergeStateReply{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge})
	})
	if deref(last.Merge) != "failed" || last.ReasonCode != "merge_refused" || last.ErrorCode != "merge_request_failed" {
		t.Errorf("last = %s; want failed with merge_refused", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"RequestMerge", "MergeState", "RequestMerge"}) {
		t.Errorf("merge calls = %q; want one direct merge", got)
	}
	if got := mergeNows(fg); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("RequestMerge now = %v, want false, true", got)
	}
}

// CLR-355: while GitHub still answers that it cannot auto-merge (it has not
// worked out yet that the pull request can merge), the runner asks again
// at the next look; that is no refusal.
func TestAMergeWithoutProtectionAsksAgainUntilItMerges(t *testing.T) {
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		f.fg.Merges = []error{forge.ErrNoAutoMerge, forge.ErrNoAutoMerge, nil}
		f.fg.MergeStates = []forge.MergeStateReply{
			{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge},
			{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge},
			{State: forge.MergeMerged, Head: "abc123"},
		}
	})
	if deref(last.Merge) != "merged" || last.Reason != nil {
		t.Errorf("last = %s; want merged", show(last))
	}
}

// CLR-355: on another head than the one pushed, a pull request without
// auto-merge is not merged directly: its checks are not the pushed head's.
func TestAMergeWithoutProtectionWaitsForThePushedHead(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{forge.ErrNoAutoMerge}
		f.fg.MergeStates = fill(int(mergeLimit/mergeEvery)+1, forge.MergeStateReply{State: forge.MergePending, Head: "old", Unscheduled: noAutoMerge})
	})
	if deref(last.Merge) != "pending" {
		t.Errorf("last = %s; want pending", show(last))
	}
	if slices.Contains(mergeCalls(fg)[1:], "RequestMerge") {
		t.Errorf("a second RequestMerge on another head")
	}
}

// CLR-355: on a repository with protection nothing changes: auto-merge is
// asked for once, with no extra wait, also when GitHub later drops it.
func TestAMergeWithProtectionIsUnchanged(t *testing.T) {
	var log func() []string
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		log, fg = waits(t, f), f.fg
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = []forge.MergeStateReply{
			{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge},
			{State: forge.MergeMerged, Head: "abc123"},
		}
	})
	if deref(last.Merge) != "merged" {
		t.Errorf("last = %s; want merged", show(last))
	}
	want := []string{"RequestMerge", "MergeState", "sleep " + mergeEvery.String(), "MergeState"}
	if got := sinceMerge(log()); !slices.Equal(got, want) {
		t.Errorf("waits and calls = %q, want %q", got, want)
	}
	if got := mergeNows(fg); !slices.Equal(got, []bool{false}) {
		t.Errorf("RequestMerge now = %v, want one ask, not now", got)
	}
}

// CLR-366: a 403 on the merge status is not tried again for mergeLimit:
// the publish reports pending at once, with the forge's answer as an
// error, never as a reason, which would send the issue back to the agent.
func TestAnUnreadableMergeStatusEndsTheWaitAtOnce(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = fill(3, forge.MergeStateReply{Err: forge.RefusedError("GitHub", 403, "Resource not accessible by personal access token")})
	})
	if deref(last.Merge) != "pending" || last.Reason != nil || last.ErrorCode != "merge_status_unreadable" || fmt.Sprint(last.ErrorValues["status"]) != "403" ||
		deref(last.Error) != "The runner cannot read the pull request's merge status: GitHub answered 403: Resource not accessible by personal access token" {
		t.Errorf("last = %s; want pending with merge_status_unreadable and no reason", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"RequestMerge", "MergeState"}) {
		t.Errorf("merge calls = %q; want one MergeState", got)
	}
}

// CLR-366: a server error is still tried again.
func TestAServerErrorOnTheMergeStatusIsTriedAgain(t *testing.T) {
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = []forge.MergeStateReply{
			{Err: forge.RefusedError("GitHub", 500, "oops")},
			{State: forge.MergeMerged, Head: "abc123"},
		}
	})
	if deref(last.Merge) != "merged" || last.Error != nil {
		t.Errorf("last = %s; want merged", show(last))
	}
}

// CLR-366: a Review issue whose merge status answers 403 on every pass is
// warned about once, and sends no fact.
func TestAnUnreadableReviewIssueIsWarnedAboutOnce(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f.ws.Strandeds = fill(3, workspace.StrandedReply{})
	f.ws.Behinds = fill(3, workspace.BehindReply{})
	f.fg.MergeStates = fill(3, forge.MergeStateReply{Err: forge.RefusedError("GitHub", 403, "Resource not accessible by personal access token")})
	for range 3 {
		if facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}}); len(facts) != 0 {
			t.Fatalf("facts = %+v; want none", facts)
		}
	}
	if n := strings.Count(logs.String(), "pull request not checked"); n != 1 {
		t.Errorf("%d lines on the pull request, want one WARN:\n%s", n, logs.String())
	}
}

// CLR-367: after a squash merge the branch's head is not in the base, but
// its files are: the publish, compared after its commit and base merge, is unchanged,
// with no push and no pull request.
func TestAPublishWithTheBasesFilesIsUnchanged(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
		f = fx
		f.ws.Trees = []workspace.BoolReply{{Yes: true}}
	})
	if last.Outcome != "unchanged" || last.PullRequest != nil {
		t.Errorf("last = %s; want unchanged", show(last))
	}
	if got := methods(f.ws); slices.Contains(got, "Push") || !slices.Equal(got[len(got)-4:], []string{"Commit", "MergeBase", "SameTree", "Head"}) {
		t.Errorf("workspace calls %q; want the publish's SameTree after its commit and base merge, and no push", got)
	}
	if got := f.fg.Calls(); len(got) != 0 {
		t.Errorf("forge calls %v; want none", got)
	}
}
