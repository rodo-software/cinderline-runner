package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// forgeMethods are the forge's calls, by name.
func forgeMethods(fg *forge.Fake) []string {
	var out []string
	for _, c := range fg.Calls() {
		out = append(out, c.Method)
	}
	return out
}

// The project moved its base to develop while pull request 7 into main was
// open (decision 2026-12-24-pull-request-with-another-target).
var (
	moved   = func() cinderline.Project { p := proj; p.BaseBranch = "develop"; return p }()
	oldPull = forge.PullRequest{Number: 7, URL: "u7", Target: "main"}
	oldOpen = forge.MergeStateReply{State: forge.MergePending, URL: "u7", Target: "main"}
)

const movedReason = "The pull request targets main, but the project's base branch is develop. The runner does not update or merge it. Change the pull request's target to develop on the forge, or merge or close it by hand."

// wantBaseChanged checks a report's reason, code and both branches.
func wantBaseChanged(t *testing.T, reason *string, code string, values map[string]any) {
	t.Helper()
	if deref(reason) != movedReason || code != "base_changed" || fmt.Sprint(values) != "map[base:develop target:main]" {
		t.Errorf("reason %q, %q %v; want base_changed with target main and base develop", deref(reason), code, values)
	}
}

// Review upkeep leaves a pull request into another branch alone, also with a
// stranded clone and a failed head, cancels the merge the forge has scheduled
// on it and reports both branches. Once the target is the base, it works as
// before and asks for the merge it cancelled, though the branch is current.
func TestUpkeepLeavesAnotherTargetAlone(t *testing.T) {
	f := newFixture(t)
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-7", Branch: "cinderline/CSR-7"}}}, {}}
	f.ws.Behinds = []workspace.BehindReply{{Branches: []string{"cinderline/CSR-7"}}, {}}
	failed := oldOpen
	failed.State, failed.Failed = forge.MergeFailed, []forge.Check{{Name: "ci"}}
	f.fg.MergeStates = []forge.MergeStateReply{failed, {State: forge.MergePending, URL: "u7", Target: "develop"}}
	fixed := oldPull
	fixed.Target = "develop"
	f.fg.Finds = []forge.FindReply{{PullRequest: oldPull, Found: true}, {PullRequest: fixed, Found: true}}
	f.fg.Cancels, f.fg.Merges = []error{nil}, []error{nil}
	pass := func() cinderline.ReviewFact {
		t.Helper()
		facts := f.p.upkeep(context.Background(), moved, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven", Merge: true}})
		if len(facts) != 1 || facts[0].PullRequest != "open" || facts[0].PullRequestURL != "u7" || len(facts[0].Conflicts)+len(facts[0].Checks) > 0 {
			t.Fatalf("facts = %+v; want CSR-7's, open", facts)
		}
		return facts[0]
	}

	fact := pass()
	wantBaseChanged(t, fact.Reason, fact.ReasonCode, fact.ReasonValues)
	if got := forgeMethods(f.fg); !slices.Equal(got, []string{"MergeState", "FindPullRequest", "CancelMerge"}) || f.fg.Calls()[2].Args[0] != oldPull {
		t.Errorf("forge calls %v; want the scheduled merge cancelled, and none asked for or opened", f.fg.Calls())
	}
	if c := f.fg.Calls(); c[0].Args[1] != "develop" || c[1].Args[1] != "develop" {
		t.Errorf("forge calls %v; want the project's base passed on", c)
	}
	if got := methods(f.ws); !slices.Equal(got, []string{"Stranded", "Behind"}) {
		t.Errorf("workspace calls %q; want no base merge and no push", got)
	}

	if fact := pass(); fact.Reason != nil || asks(f.fg) != 1 {
		t.Errorf("fact = %+v, %d asks; want the merge asked for once the target is the base", fact, asks(f.fg))
	}
}

// A cancel that fails is tried again, and one that keeps failing is logged;
// the person hears of the pull request either way.
func TestACancelOnAnotherTargetIsTriedAgain(t *testing.T) {
	down := errors.New("forge down")
	for _, tc := range []struct {
		name    string
		replies []error
		cancels int
		warned  bool
	}{
		{"once", []error{down, nil}, 2, false},
		{"always", fill(9, down), cancelAttempts, true},
		{"not allowed", fill(9, forge.RefusedError("GitHub", 403, "no")), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var logs bytes.Buffer
			f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
			f.ws.Behinds = []workspace.BehindReply{{}}
			f.fg.MergeStates = []forge.MergeStateReply{oldOpen}
			f.fg.Finds = []forge.FindReply{{PullRequest: oldPull, Found: true}}
			f.fg.Cancels = tc.replies
			facts := f.p.upkeep(context.Background(), moved, []cinderline.ReviewItem{{Ref: "CSR-7"}})
			if len(facts) != 1 || facts[0].ReasonCode != "base_changed" {
				t.Errorf("facts = %+v; want base_changed", facts)
			}
			if got := len(f.fg.Calls()) - 2; got != tc.cancels {
				t.Errorf("%d cancels; want %d", got, tc.cancels)
			}
			if warned := strings.Contains(logs.String(), "scheduled merge not cancelled"); warned != tc.warned {
				t.Errorf("warned = %v; want %v", warned, tc.warned)
			}
		})
	}
}

// A publish on such a pull request pushes the agent's work and nothing else:
// the base is not merged in, not at the run's start either, no second pull
// request is opened and no merge asked for, with auto-merge on or off.
func TestAPublishLeavesAnotherTargetAlone(t *testing.T) {
	for _, tc := range []struct{ step, merge string }{
		{`{"kind":"publish","merge":true,"resolve_conflicts":true,"description":"It fixes."}`, "failed"},
		{`{"kind":"publish"}`, ""},
	} {
		f := newFixture(t)
		f.fg.Finds = fill(5, forge.FindReply{PullRequest: oldPull, Found: true})
		f.fg.Cancels = fill(5, error(nil))
		f.fg.MergeStates = []forge.MergeStateReply{oldOpen}
		app := &fakeApp{onNext: stepsOf(tc.step)}
		if _, err := f.p.run(context.Background(), app.client(t), moved, soloJob(), 0); err != nil {
			t.Fatal(err)
		}
		lasts := app.lasts()
		if len(lasts) != 1 {
			t.Fatalf("lasts = %+v", lasts)
		}
		last := lasts[0]
		if last.Outcome != "published" || deref(last.PullRequest) != "u7" || deref(last.Merge) != tc.merge || deref(last.Commit) != "abc123" || last.Error != nil {
			t.Errorf("last = %s; want published on u7, merge %q", show(last), tc.merge)
		}
		wantBaseChanged(t, last.Reason, last.ReasonCode, last.ReasonValues)
		if got := methods(f.ws); slices.Contains(got, "MergeBase") || pushes(f.ws) != 1 {
			t.Errorf("workspace calls %q; want one push and no base merge", got)
		}
		for _, m := range forgeMethods(f.fg) {
			if !slices.Contains([]string{"FindPullRequest", "CancelMerge", "MergeState"}, m) {
				t.Errorf("forge call %s; want only reads and cancels", m)
			}
		}
		if !slices.Contains(forgeMethods(f.fg), "CancelMerge") {
			t.Error("the scheduled merge was not cancelled")
		}
	}
}

// While the forge does not say what the pull request targets, a publish
// pushes the work at every try, but merges no base in and opens nothing.
func TestAPublishWithAnUnreadableTargetPushesTheWork(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
		f = fx
		f.fg.Finds = fill(20, forge.FindReply{Err: errors.New("forge down")})
		f.fg.MergeStates = []forge.MergeStateReply{{Err: errors.New("forge down")}}
	})
	if last.Outcome != "failed" || deref(last.Error) != "forge down" {
		t.Errorf("last = %s; want failed with the forge's error", show(last))
	}
	if got := methods(f.ws); slices.Contains(got, "MergeBase") || pushes(f.ws) != publishAttempts {
		t.Errorf("workspace calls %q; want a push per try and no base merge", got)
	}
	if got := forgeMethods(f.fg); slices.Contains(got, "OpenPullRequest") {
		t.Errorf("forge calls %q; want no pull request opened", got)
	}
}

// A merge check answers base_changed in place of the forge's own reason, and
// a watched one tries no merge: a conflict would send the issue to an agent,
// which would merge the new base in.
func TestAMergeCheckSaysAnotherTarget(t *testing.T) {
	f := newFixture(t)
	conflicting := oldOpen
	conflicting.Conflict = true
	merged := oldOpen
	merged.State = forge.MergeMerged
	f.fg.MergeStates = []forge.MergeStateReply{conflicting, merged}
	facts := f.p.watchChecks(context.Background(), moved, []string{"CSR-1", "CSR-2"}, true)
	if len(facts) != 2 || facts[0].PullRequest != "open" || len(facts[0].Conflicts) > 0 {
		t.Fatalf("facts = %+v; want CSR-1 open and CSR-2 merged", facts)
	}
	wantBaseChanged(t, facts[0].Reason, facts[0].ReasonCode, facts[0].ReasonValues)
	if want := (cinderline.MergeCheckFact{Ref: "CSR-2", PullRequest: "merged"}); !reflect.DeepEqual(facts[1], want) {
		t.Errorf("fact = %+v; want %+v", facts[1], want)
	}
	if got := methods(f.ws); len(got) > 0 {
		t.Errorf("workspace calls %q; want no trial merge", got)
	}
}

// Without the project's base branch a merge check cannot tell the target is
// right, so it is unknown, never a conflict.
func TestAMergeCheckWithoutABaseIsUnknown(t *testing.T) {
	f := newFixture(t)
	p := proj
	p.BaseBranch = ""
	f.fg.DefaultBranches = []forge.DefaultBranchReply{{Err: errors.New("forge down")}}
	facts := f.p.mergeChecks(context.Background(), p, []string{"CSR-1"})
	if len(facts) != 1 || facts[0].PullRequest != "unknown" || facts[0].ReasonCode != "merge_state_unread" {
		t.Errorf("facts = %+v; want CSR-1 unknown", facts)
	}
}
