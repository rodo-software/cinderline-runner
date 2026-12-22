package run

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// notMergeable is what Forge.RequestMerge returns after its retries when
// Forgejo says the pull request is not in a mergeable state (CLR-552).
var notMergeable = forge.RefusedError("Forgejo", 405, "Please try again later")

// movedBase is a workspace whose base moved while the merge was asked for:
// from the first RequestMerge on, a base merge gives conflicts, or else head.
type movedBase struct {
	*workspace.Fake
	fg        *forge.Fake
	conflicts []string
	head      string
}

func (w movedBase) asked() bool { return slices.Contains(mergeCalls(w.fg), "RequestMerge") }

func (w movedBase) MergeBase(ctx context.Context, dir, base, author string, isolate bool) ([]string, error) {
	files, err := w.Fake.MergeBase(ctx, dir, base, author, isolate)
	if w.asked() {
		return w.conflicts, err
	}
	return files, err
}

func (w movedBase) Head(ctx context.Context, dir string) (string, error) {
	h, err := w.Fake.Head(ctx, dir)
	if w.asked() {
		return w.head, err
	}
	return h, err
}

// asks is how often the merge was asked for, and pushes how often a branch was pushed.
func asks(fg *forge.Fake) int { return len(mergeNows(fg)) }

func pushes(ws *workspace.Fake) (n int) {
	for _, m := range methods(ws) {
		if m == "Push" {
			n++
		}
	}
	return n
}

// CLR-552: a publish whose merge Forgejo does not take because the pull
// request is not mergeable reports why, never merge_refused: the conflict
// with a base that moved; the merge, asked for again, once such a base is
// merged in and pushed; else pending without a reason, so the app keeps the
// issue in Review, with the merge owed to the upkeep. The log says which.
func TestAPublishNotMergeable(t *testing.T) {
	merged := []forge.MergeStateReply{noPull, {State: forge.MergeMerged, Head: "def456"}}
	for _, tc := range []struct {
		name      string
		conflicts []string
		head      string
		merges    []error
		pushErr   error // of the push after the ask
		states    []forge.MergeStateReply
		merge     string
		reason    string
		commit    string
		asks      int
		pushes    int
		owed      bool
		log       string
	}{
		{"the base conflicts", []string{"a.go", "b.go"}, "abc123", []error{notMergeable}, nil, merged[:1],
			"failed", "base_conflicts", "abc123", 1, 1, false, "not mergeable: the base moved and conflicts"},
		{"the base merges cleanly", nil, "def456", []error{notMergeable, nil}, nil, merged,
			"merged", "", "def456", 2, 2, false, "not mergeable: the base moved, merged in and pushed"},
		{"the base merges cleanly, still not mergeable", nil, "def456", []error{notMergeable, notMergeable}, nil, merged[:1],
			"pending", "", "def456", 2, 2, true, "not mergeable: the base moved, merged in and pushed"},
		{"the base merges cleanly, then refused", nil, "def456", []error{notMergeable, forge.RefusedError("Forgejo", 405, "User not allowed to merge PR")}, nil, merged[:1],
			"failed", "merge_refused", "def456", 2, 2, false, "not mergeable: the base moved, merged in and pushed"},
		{"the push fails", nil, "def456", []error{notMergeable}, errors.New("denied"), merged[:1],
			"pending", "", "abc123", 1, 2, true, "not mergeable, and the base not merged in"},
		{"current", nil, "abc123", []error{notMergeable}, nil, merged[:1],
			"pending", "", "abc123", 1, 1, true, "not mergeable: current with the base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			var logs bytes.Buffer
			last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
				f = fx
				f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
				f.p.Workspace = movedBase{f.ws, f.fg, tc.conflicts, tc.head}
				f.ws.Logs = []workspace.LogReply{{}}
				f.ws.Pushes = []error{nil, tc.pushErr}
				f.fg.Merges, f.fg.MergeStates = tc.merges, tc.states
			})
			if last.Outcome != "published" || deref(last.Merge) != tc.merge || last.ReasonCode != tc.reason || deref(last.Commit) != tc.commit {
				t.Errorf("last = %s; want published, merge %s, reason %q, commit %s", show(last), tc.merge, tc.reason, tc.commit)
			}
			if !slices.Equal(last.Conflicts, tc.conflicts) || (last.Reason != nil) != (tc.reason != "") {
				t.Errorf("last = %s; want conflicts %q", show(last), tc.conflicts)
			}
			if a, p := asks(f.fg), pushes(f.ws); a != tc.asks || p != tc.pushes {
				t.Errorf("%d asks and %d pushes; want %d and %d", a, p, tc.asks, tc.pushes)
			}
			if f.p.owes("CSR-1") != tc.owed {
				t.Errorf("owed = %v; want %v", !tc.owed, tc.owed)
			}
			if !strings.Contains(logs.String(), tc.log) {
				t.Errorf("no %q in the log:\n%s", tc.log, logs.String())
			}
		})
	}
}

// CLR-552: Forgejo's other 405s stay refusals, on both paths, and get no
// base merge.
func TestAnother405IsARefusal(t *testing.T) {
	for _, words := range []string{"User not allowed to merge PR", "Work in progress PRs cannot be merged", "PR is not ready to be merged"} {
		err := forge.RefusedError("Forgejo", 405, words)
		var f *fixture
		last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
			f = fx
			f.fg.Merges = []error{err}
			f.fg.MergeStates = []forge.MergeStateReply{noPull}
		})
		if deref(last.Merge) != "failed" || last.ReasonCode != "merge_refused" || pushes(f.ws) != 1 {
			t.Errorf("%s: last = %s; want merge_refused after one push", words, show(last))
		}

		f = behindReview(t)
		f.fg.Merges = []error{err}
		if fact := reviewPass(t, f); fact.ReasonCode != "merge_refused" || asks(f.fg) != 1 || f.p.owes("CSR-7") {
			t.Errorf("%s: fact = %+v; want merge_refused, asked once", words, fact)
		}
	}
}

// behindReview is a fixture whose first pass merges the base into CSR-7,
// pushes it and asks for its merge.
func behindReview(t *testing.T) *fixture {
	f := newFixture(t)
	f.ws.Behinds = append([]workspace.BehindReply{{Branches: []string{"cinderline/CSR-7"}}}, fill(5, workspace.BehindReply{})...)
	f.ws.Prepares = fill(5, workspace.PrepareReply{Dir: "/runs/CSR-7"})
	f.ws.Ancestors = fill(2, workspace.IsAncestorReply{}) // not merged, not current
	f.ws.Logs = []workspace.LogReply{{}}
	f.fg.MergeStates = fill(5, forge.MergeStateReply{State: forge.MergePending})
	f.fg.Finds = fill(5, forge.FindReply{PullRequest: forge.PullRequest{URL: "u7"}, Found: true})
	return f
}

// reviewPass is the fact on CSR-7 of one upkeep pass.
func reviewPass(t *testing.T, f *fixture) cinderline.ReviewFact {
	t.Helper()
	facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven", Merge: true}})
	if len(facts) != 1 || facts[0].PullRequest != "open" {
		t.Fatalf("facts = %+v; want one, open", facts)
	}
	return facts[0]
}

// CLR-552: the same in the review upkeep, whose own base merge was pushed
// just before the ask: the base moved again, or the branch is current.
func TestAReviewPassNotMergeable(t *testing.T) {
	no, yes := workspace.IsAncestorReply{}, workspace.IsAncestorReply{Yes: true}
	for _, tc := range []struct {
		name      string
		ancestors []workspace.IsAncestorReply // of the update after the 405: merged, current
		conflicts []string
		merges    []error
		reason    string
		asks      int
		pushes    int
		owed      bool
		log       string
	}{
		{"the base conflicts", []workspace.IsAncestorReply{no, no}, []string{"a.go", "b.go"}, []error{notMergeable},
			"base_conflicts", 1, 1, true, "not mergeable: the base moved and conflicts"},
		{"the base merges cleanly", []workspace.IsAncestorReply{no, no}, nil, []error{notMergeable, nil},
			"", 2, 2, false, "not mergeable: the base moved, merged in and pushed"},
		{"the base merges cleanly, still not mergeable", []workspace.IsAncestorReply{no, no}, nil, []error{notMergeable, notMergeable},
			"", 2, 2, true, "a later pass asks again"},
		{"current", []workspace.IsAncestorReply{no, yes}, nil, []error{notMergeable},
			"", 1, 1, true, "not mergeable: current with the base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := behindReview(t)
			var logs bytes.Buffer
			f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
			f.p.Workspace = movedBase{f.ws, f.fg, tc.conflicts, "def456"}
			f.ws.Ancestors = append(f.ws.Ancestors, tc.ancestors...)
			f.fg.Merges = tc.merges
			fact := reviewPass(t, f)
			if fact.ReasonCode != tc.reason || (fact.Reason != nil) != (tc.reason != "") || !slices.Equal(fact.Conflicts, tc.conflicts) {
				t.Errorf("fact = %+v; want reason %q, conflicts %q", fact, tc.reason, tc.conflicts)
			}
			if a, p := asks(f.fg), pushes(f.ws); a != tc.asks || p != tc.pushes {
				t.Errorf("%d asks and %d pushes; want %d and %d", a, p, tc.asks, tc.pushes)
			}
			if f.p.owes("CSR-7") != tc.owed {
				t.Errorf("owed = %v; want %v", !tc.owed, tc.owed)
			}
			if !strings.Contains(logs.String(), tc.log) {
				t.Errorf("no %q in the log:\n%s", tc.log, logs.String())
			}
		})
	}
}

// CLR-552: a merge the forge has not taken is asked for at every later pass
// on which the forge does not say the pull request is unmergeable, until it
// takes it, and then no more; also when the runner restarted in between and
// a pass saw it unmergeable. Never without the item's leave.
func TestAnOwedMergeIsAskedForOnALaterPass(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		f := behindReview(t)
		f.ws.Behinds = fill(6, workspace.BehindReply{})
		f.ws.Ancestors = []workspace.IsAncestorReply{{}, {Yes: true}} // the update after the second ask: current
		f.fg.MergeStates[0].Unmergeable = true
		f.fg.Merges = []error{notMergeable, nil}
		if !restarted {
			f.p.setOwed("CSR-7", true) // by the publish
		}
		var got []int
		for range 4 {
			if fact := reviewPass(t, f); fact.Reason != nil {
				t.Errorf("fact = %+v; want no reason", fact)
			}
			got = append(got, asks(f.fg))
		}
		if want := []int{0, 1, 2, 2}; !slices.Equal(got, want) {
			t.Errorf("restarted %v: asks after each pass = %v; want %v", restarted, got, want)
		}

		f.p.setOwed("CSR-7", true)
		f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}})
		if n := asks(f.fg); n != 2 {
			t.Errorf("%d asks; want none for an item that may not merge", n)
		}
	}
}

// stopWhileAsking stops the run while it asks for the merge.
type stopWhileAsking struct {
	*forge.Fake
	stop func()
}

func (s stopWhileAsking) RequestMerge(ctx context.Context, pr forge.PullRequest, now bool) error {
	s.stop()
	return s.Fake.RequestMerge(ctx, pr, now)
}

// CLR-552: a stop during the ask's retries keeps the base merged in and
// pushed, but the merge is not asked for again.
func TestAStopWhileNotMergeableAsksNoMore(t *testing.T) {
	var f *fixture
	last := publishOnce(t, `{"kind":"publish","merge":true}`, func(fx *fixture) {
		f = fx
		f.p.Workspace = movedBase{f.ws, f.fg, nil, "def456"}
		f.p.Forge = func(string) (forge.Forge, error) {
			return stopWhileAsking{f.fg, func() { f.p.stopTurn("CSR-1") }}, nil
		}
		f.fg.Merges = []error{notMergeable, nil}
		f.fg.MergeStates = []forge.MergeStateReply{noPull}
	})
	if deref(last.Merge) != "pending" || last.Reason != nil || deref(last.Commit) != "def456" || asks(f.fg) != 1 || pushes(f.ws) != 2 {
		t.Errorf("last = %s, %d asks; want pending on the pushed head, asked once", show(last), asks(f.fg))
	}
}
