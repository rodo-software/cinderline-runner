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
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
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

// slowMerge is a forge whose every look at the merge state takes each of
// the fake clock, as a slow or hanging forge API would (CLR-465).
type slowMerge struct {
	*forge.Fake
	clk  *fakeClock
	each time.Duration
}

func (s slowMerge) MergeState(ctx context.Context, branch, base string, merge bool) (forge.PullState, error) {
	s.clk.add(s.each)
	return s.Fake.MergeState(ctx, branch, base, merge)
}

// CLR-465: the merge wait counts the clock, not only its own sleeps: a
// forge whose looks each take longer than the wait's limit ends the wait
// at once, with replies left, instead of polling them all.
func TestTheMergeWaitCountsTheForgesOwnTime(t *testing.T) {
	clk := useFakeClock(t)
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error { clk.add(d); return ctx.Err() }
	t.Cleanup(func() { sleep = old })
	f := newFixture(t)
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	f.fg.Merges = []error{nil}
	// Every look takes 90s of the forge's own time; the wait is 2 minutes.
	f.p.Forge = func(string) (forge.Forge, error) { return slowMerge{f.fg, clk, 90 * time.Second}, nil }
	f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(mergePolls(proj), forge.MergeStateReply{State: forge.MergePending, Head: "abc123"})...)
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","merge":true}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 1 || deref(lasts[0].Merge) != "pending" {
		t.Fatalf("lasts = %+v; want one publish, merge pending", lasts)
	}
	if left := len(f.fg.MergeStates); left == 0 {
		t.Error("the wait counted its polls, not the clock: every reply was consumed")
	}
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

// noPull is the forge's answer to the publish's first look at the
// branch's pull request, before it merges the base in: none yet (CLR-393).
var noPull = forge.MergeStateReply{}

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
		f.fg.MergeStates = []forge.MergeStateReply{noPull,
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
	// CLR-598: the merge names the commit whose checks passed.
	var heads []string
	for _, c := range fg.Calls() {
		if c.Method == "RequestMerge" {
			heads = append(heads, c.Args[0].(forge.PullRequest).Head)
		}
	}
	if !slices.Equal(heads, []string{"", "abc123"}) {
		t.Errorf("RequestMerge heads = %q, want the checked head on the merge", heads)
	}
}

// CLR-355: a check that starts inside the wait and fails is reported as
// failed with its checks; nothing is merged.
func TestAMergeWithoutProtectionReportsAFailedCheck(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{forge.ErrNoAutoMerge}
		f.fg.MergeStates = []forge.MergeStateReply{noPull,
			{State: forge.MergePending, Head: "abc123", Running: true},
			{State: forge.MergeFailed, Head: "abc123", Failed: []forge.Check{{Name: "test"}}},
		}
		f.fg.CheckLogs = []forge.CheckLogReply{{Log: "FAIL"}}
	})
	if deref(last.Merge) != "failed" || len(last.Checks) != 1 || last.Checks[0].Name != "test" || last.Reason != nil {
		t.Errorf("last = %s; want failed with the check", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"MergeState", "RequestMerge", "MergeState", "MergeState"}) {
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
		f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(3, forge.MergeStateReply{State: forge.MergePending, Head: "abc123", Unscheduled: noAutoMerge})...)
	})
	if deref(last.Merge) != "failed" || last.ReasonCode != "merge_refused" || last.ErrorCode != "merge_request_failed" {
		t.Errorf("last = %s; want failed with merge_refused", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"MergeState", "RequestMerge", "MergeState", "RequestMerge"}) {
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
		f.fg.MergeStates = []forge.MergeStateReply{noPull,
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
		f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(mergePolls(proj), forge.MergeStateReply{State: forge.MergePending, Head: "old", Unscheduled: noAutoMerge})...)
	})
	if deref(last.Merge) != "pending" {
		t.Errorf("last = %s; want pending", show(last))
	}
	if slices.Contains(mergeCalls(fg)[2:], "RequestMerge") {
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
		f.fg.MergeStates = []forge.MergeStateReply{noPull,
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

// CLR-366: a 403 on the merge status is not tried again for the merge wait:
// the publish reports pending at once, with the forge's answer as an
// error, never as a reason, which would send the issue back to the agent.
func TestAnUnreadableMergeStatusEndsTheWaitAtOnce(t *testing.T) {
	var fg *forge.Fake
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		fg = f.fg
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = append([]forge.MergeStateReply{noPull}, fill(3, forge.MergeStateReply{Err: forge.RefusedError("GitHub", 403, "Resource not accessible by personal access token")})...)
	})
	if deref(last.Merge) != "pending" || last.Reason != nil || last.ErrorCode != "merge_status_unreadable" || fmt.Sprint(last.ErrorValues["status"]) != "403" ||
		deref(last.Error) != "The runner cannot read the pull request's merge status: GitHub answered 403: Resource not accessible by personal access token" {
		t.Errorf("last = %s; want pending with merge_status_unreadable and no reason", show(last))
	}
	if got := mergeCalls(fg); !slices.Equal(got, []string{"MergeState", "RequestMerge", "MergeState"}) {
		t.Errorf("merge calls = %q; want one MergeState in the wait", got)
	}
}

// CLR-366: a server error is still tried again.
func TestAServerErrorOnTheMergeStatusIsTriedAgain(t *testing.T) {
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(f *fixture) {
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = []forge.MergeStateReply{noPull,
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
// with no push and no pull request. CLR-393: also when the branch has no
// pull request, the forge's answer to the publish's first look. CLR-472:
// the clone goes back to the head from before the base merge, so the merge
// commit is not stranded for tidying to push back to the forge.
func TestAPublishWithTheBasesFilesIsUnchanged(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
		f = fx
		f.ws.Trees = []workspace.BoolReply{{Yes: true}}
		f.ws.Resets = []error{nil}
		f.fg.MergeStates = []forge.MergeStateReply{noPull}
	})
	if last.Outcome != "unchanged" || last.PullRequest != nil {
		t.Errorf("last = %s; want unchanged", show(last))
	}
	if got := methods(f.ws); slices.Contains(got, "Push") || !slices.Equal(got[len(got)-6:], []string{"Head", "Head", "MergeBase", "SameTree", "Reset", "Head"}) {
		t.Errorf("workspace calls %q; want the publish's SameTree after its commit and base merge, the reset to the head from before it, and no push", got)
	}
	for _, c := range f.ws.Calls() {
		if c.Method == "Reset" && c.Args[1] != "abc123" {
			t.Errorf("reset to %v; want the head from before the base merge", c.Args[1])
		}
	}
	if got := forgeMethods(f.fg); !slices.Equal(got, []string{"FindPullRequest", "MergeState", "FindPullRequest"}) {
		t.Errorf("forge calls %v; want the first look, and the target read before each base merge, only", got)
	}
}

// CLR-393: the push before the check let the forge squash-merge the pull
// request on green CI while the check ran. The publish finds it merged with
// the clone's head as its own and the base holding all of the clone's
// files (CLR-425), and reports it as published and merged, or with merge
// null when the step did not ask for the merge, without merging the base
// in, pushing or asking for a merge.
func TestAPullRequestMergedDuringTheRunIsPublished(t *testing.T) {
	const url = "https://git.example/r/pulls/318"
	for _, tc := range []struct{ step, merge string }{
		{`{"kind":"publish","merge":true,"resolve_conflicts":true}`, "merged"},
		{`{"kind":"publish"}`, ""},
	} {
		var f *fixture
		last := publishOnce(t, tc.step, func(fx *fixture) {
			f = fx
			f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergeMerged, Head: "abc123", URL: url}}
			f.ws.InBases = []workspace.BoolReply{{Yes: true}}
		})
		if last.Outcome != "published" || deref(last.PullRequest) != url || deref(last.Merge) != tc.merge || deref(last.Commit) != "abc123" {
			t.Errorf("%s: last = %s; want published, %s, merge %q", tc.step, show(last), url, tc.merge)
		}
		got := methods(f.ws)
		if slices.Contains(got, "Push") || !slices.Equal(got[len(got)-3:], []string{"Commit", "Head", "InBase"}) {
			t.Errorf("%s: workspace calls %q; want the publish's commit, head and base comparison, no base merge or push", tc.step, got)
		}
		if got := forgeMethods(f.fg); !slices.Equal(got, []string{"FindPullRequest", "MergeState"}) {
			t.Errorf("%s: forge calls %v; want the first look only, after the run's start read the target", tc.step, got)
		}
	}
}

// CLR-393: a merged pull request whose head is not the clone's, such as
// an earlier run's, does not hold the clone's work: the publish goes on as
// always and opens a pull request for it.
func TestAMergedPullRequestOfAnotherHeadIsPublishedAgain(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish"}`, func(fx *fixture) {
		f = fx
		f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergeMerged, Head: "old", URL: "https://git.example/r/pulls/3"}}
	})
	if last.Outcome != "published" || deref(last.PullRequest) != "https://git.example/r/pulls/7" || last.Merge != nil {
		t.Errorf("last = %s; want published as the new pull request 7", show(last))
	}
	if got := methods(f.ws); !slices.Contains(got, "Push") {
		t.Errorf("workspace calls %q; want a push", got)
	}
}

// CLR-425: the pull request merged, the issue came back from review and
// the run committed more, pushed before the check. Forgejo then reports the
// merged pull request's head as the branch's new one, the clone's head, but
// the base lacks the new files: the publish opens a new pull request and
// asks for its merge.
func TestAMergedPullRequestWithNewWorkOnItsHeadIsPublishedAgain(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
		f = fx
		f.ws.InBases = []workspace.BoolReply{{Yes: false}}
		f.fg.Merges = []error{nil}
		f.fg.MergeStates = []forge.MergeStateReply{
			{State: forge.MergeMerged, Head: "abc123", URL: "https://git.example/r/pulls/617"},
			{State: forge.MergeMerged, Head: "abc123", URL: "https://git.example/r/pulls/7"},
		}
	})
	if last.Outcome != "published" || deref(last.PullRequest) != "https://git.example/r/pulls/7" || deref(last.Merge) != "merged" {
		t.Errorf("last = %s; want published and merged as the new pull request 7", show(last))
	}
	if got := methods(f.ws); !slices.Contains(got, "Push") {
		t.Errorf("workspace calls %q; want a push", got)
	}
	if got := mergeCalls(f.fg); !slices.Contains(got, "RequestMerge") {
		t.Errorf("forge calls %q; want the new pull request's merge asked for", got)
	}
}

// CLR-554: a pull request is opened with the step's description under the
// "Resolves" line, redacted, and without one (an older app's step) with the
// ticket's text; a push_only publish opens none. The description is not logged.
func TestThePullRequestsBodyIsTheStepsDescription(t *testing.T) {
	redact.Add("test secret", "secret-value-1234567890")
	for _, tc := range []struct{ name, step, body string }{
		{"description", `{"kind":"publish","description":"## What and why\n\nIt fixes it.\n"}`,
			"Resolves CSR-1 in Cinderline.\n\n## What and why\n\nIt fixes it."},
		{"no description", `{"kind":"publish"}`, "Resolves CSR-1 in Cinderline.\n\nPlease."},
		{"a secret", `{"kind":"publish","description":"It fixes secret-value-1234567890."}`,
			"Resolves CSR-1 in Cinderline.\n\nIt fixes [redacted test secret]."},
		{"push_only", `{"kind":"publish","push_only":true,"description":"It fixes it."}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.fg.MergeStates = []forge.MergeStateReply{noPull}
			f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
			var log bytes.Buffer
			f.p.Log = slog.New(slog.NewTextHandler(&log, nil))
			app := &fakeApp{onNext: stepsOf(tc.step)}
			if _, err := f.run(t, app); err != nil {
				t.Fatal(err)
			}
			if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "published" {
				t.Fatalf("lasts = %+v, want one published", lasts)
			}
			var got []forge.PullRequestInput
			for _, c := range f.fg.Calls() {
				if c.Method == "OpenPullRequest" {
					got = append(got, c.Args[0].(forge.PullRequestInput))
				}
			}
			var want []forge.PullRequestInput
			if tc.body != "" {
				want = []forge.PullRequestInput{{Branch: "cinderline/CSR-1", Base: "main", Title: "CSR-1: Fix it", Body: tc.body}}
			}
			if !slices.Equal(got, want) {
				t.Errorf("pull requests opened = %q, want %q", got, want)
			}
			if strings.Contains(log.String(), "fixes") {
				t.Errorf("the description is in the log:\n%s", log.String())
			}
		})
	}
}

// CLR-555: a pull request that was already open gets the step's description
// as its body, once and redacted, before the merge is asked for; without a
// description it keeps its body, and a new one has it from the open call. A
// refused call changes nothing in the report, and the warning has no text of
// the description.
func TestAnOpenPullRequestGetsTheStepsDescription(t *testing.T) {
	redact.Add("test secret", "secret-value-1234567890")
	const described = `{"kind":"publish","merge":true,"description":"It fixes secret-value-1234567890."}`
	open := forge.PullRequest{Number: 7, URL: "u", AlreadyOpen: true}
	for _, tc := range []struct {
		name, step string
		pr         forge.PullRequest
		reply      error
		set, warn  bool
	}{
		{"open", described, open, nil, true, false},
		{"open, refused", described, open, forge.RefusedError("GitHub", 403, "Forbidden"), true, true},
		{"open, no description", `{"kind":"publish","merge":true}`, open, nil, false, false},
		{"new", described, forge.PullRequest{Number: 7, URL: "u"}, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			var log bytes.Buffer
			last := publishOnce(t, tc.step, func(fx *fixture) {
				f = fx
				f.p.Log = slog.New(slog.NewTextHandler(&log, nil))
				f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: tc.pr}}
				f.fg.Bodies = []error{tc.reply}
				f.fg.Merges = []error{nil}
				f.fg.MergeStates = []forge.MergeStateReply{noPull, {State: forge.MergeMerged}}
			})
			if last.Outcome != "published" || deref(last.PullRequest) != "u" || deref(last.Merge) != "merged" || last.Error != nil {
				t.Errorf("last = %+v, want published and merged without an error", last)
			}
			var got []string
			for _, c := range f.fg.Calls() {
				got = append(got, c.Method)
				if want := "Resolves CSR-1 in Cinderline.\n\nIt fixes [redacted test secret]."; c.Method == "SetBody" && (c.Args[0] != tc.pr || c.Args[1] != want) {
					t.Errorf("SetBody of %+v = %q, want %q", c.Args[0], c.Args[1], want)
				}
			}
			want := []string{"FindPullRequest", "MergeState", "FindPullRequest", "OpenPullRequest", "SetBody", "RequestMerge", "MergeState"}
			if !tc.set {
				want = slices.Delete(want, 4, 5)
			}
			if !slices.Equal(got, want) {
				t.Errorf("forge calls %q, want %q", got, want)
			}
			if warned := strings.Contains(log.String(), "description of the open pull request not updated"); warned != tc.warn || strings.Contains(log.String(), "fixes") {
				t.Errorf("warned = %v, want %v, and no text of the description in the log:\n%s", warned, tc.warn, log.String())
			}
		})
	}
}

// CLR-574: a clone the agent left on another branch, or detached, is never
// reported as published: the publish fails at once, with no pull request
// looked for and no merge asked for, a stop is not_pushed, and a check only
// logs it. Each names where the clone is.
func TestAPushOffTheIssuesBranchIsNoPublish(t *testing.T) {
	for _, on := range []string{"fix-login", ""} {
		off := &workspace.OffBranchError{Branch: "cinderline/CSR-1", On: on}
		values := text.Values{"branch": off.Branch, "error": off.Error()}
		for _, tc := range []struct{ step, outcome string }{
			{`{"kind":"publish","merge":true}`, "failed"},
			{`{"kind":"publish","push_only":true}`, "failed"},
			{`{"kind":"stop"}`, "not_pushed"},
			{`{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, "passed"},
		} {
			t.Run(tc.step+" on "+on, func(t *testing.T) {
				f := newFixture(t)
				var logs bytes.Buffer
				f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
				f.ws.Pushes = []error{text.Wrap(off, "push_failed", values)}
				f.env.Runs = []environment.RunReply{{}}
				app := &fakeApp{onNext: stepsOf(tc.step)}
				if _, err := f.run(t, app); err != nil {
					t.Fatal(err)
				}
				l := app.lasts()
				if len(l) != 1 || l[0].Outcome != tc.outcome || l[0].PullRequest != nil || l[0].Merge != nil {
					t.Fatalf("lasts %+v, want one %s without a pull request or merge", l, tc.outcome)
				}
				if tc.outcome == "passed" {
					if !strings.Contains(logs.String(), off.Error()) {
						t.Errorf("log %q lacks %q", logs.String(), off.Error())
					}
				} else if deref(l[0].Error) != off.Error() || l[0].ErrorCode != "push_failed" || fmt.Sprint(l[0].ErrorValues) != fmt.Sprint(values) {
					t.Errorf("error %q, %q %v; want %q as push_failed", deref(l[0].Error), l[0].ErrorCode, l[0].ErrorValues, off.Error())
				}
				if n := len(calls(f.ws, "Push")); n != 1 {
					t.Errorf("%d pushes, want 1", n)
				}
				for _, c := range f.fg.Calls() {
					if c.Method == "OpenPullRequest" || c.Method == "RequestMerge" {
						t.Errorf("asked the forge for %s", c.Method)
					}
				}
			})
		}
	}
}
