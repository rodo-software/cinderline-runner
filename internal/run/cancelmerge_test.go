package run

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// App decision 2026-12-22-cancel-scheduled-merges: a cancel finds the open
// pull request of each listed issue's branch and cancels its merge, and does
// nothing else; a ref without an open one is done, one that failed is left
// out, and one that is no issue ref is not asked about.
func TestCancelMergesOnlyCancelsTheSchedule(t *testing.T) {
	f := newFixture(t)
	pr1, pr3 := forge.PullRequest{Number: 1}, forge.PullRequest{Number: 3}
	f.fg.Finds = []forge.FindReply{{PullRequest: pr1, Found: true}, {}, {PullRequest: pr3, Found: true}, {Err: errors.New("forge down")}}
	f.fg.Cancels = []error{nil, forge.RefusedError("Forgejo", 403, "no permission")}
	done := f.p.cancelMerges(context.Background(), proj, []string{"CSR-1", "CSR-2", "../x", "CSR-3", "CSR-4"})
	if !slices.Equal(done, []string{"CSR-1", "CSR-2"}) {
		t.Errorf("done = %v, want CSR-1 and CSR-2", done)
	}
	want := []forge.Call{
		{Method: "FindPullRequest", Args: []any{"cinderline/CSR-1", "main"}}, {Method: "CancelMerge", Args: []any{pr1}},
		{Method: "FindPullRequest", Args: []any{"cinderline/CSR-2", "main"}},
		{Method: "FindPullRequest", Args: []any{"cinderline/CSR-3", "main"}}, {Method: "CancelMerge", Args: []any{pr3}},
		{Method: "FindPullRequest", Args: []any{"cinderline/CSR-4", "main"}},
	}
	if got := f.fg.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("forge calls %v, want %v", got, want)
	}
	if got := methods(f.ws); len(got) > 0 {
		t.Errorf("workspace calls %v, want none", got)
	}
}

// The app lists a ref that failed at every poll, so a failure that stays the
// same is warned about once: again when it changes, or when it is back after
// the ref was done. A project without a usable forge says so once too.
func TestAFailedCancelIsWarnedAboutOnce(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil)) // Info and up
	refused := func(message string) forge.FindReply {
		return forge.FindReply{Err: forge.RefusedError("Forgejo", 403, message)}
	}
	f.fg.Finds = []forge.FindReply{refused("a"), refused("a"), refused("b"), {}, refused("b")}
	for i, want := range []int{1, 1, 2, 2, 3} {
		f.p.cancelMerges(context.Background(), proj, []string{"CSR-1"})
		if got := strings.Count(logs.String(), "scheduled merge not cancelled"); got != want {
			t.Errorf("%d warnings after try %d, want %d", got, i+1, want)
		}
	}
	logs.Reset()
	f.p.Forge = func(string) (forge.Forge, error) { return nil, errors.New("no forge") }
	for range 2 {
		if done := f.p.cancelMerges(context.Background(), proj, []string{"CSR-1"}); len(done) > 0 {
			t.Errorf("done without a forge = %v", done)
		}
	}
	if got := strings.Count(logs.String(), "scheduled merge not cancelled"); got != 1 {
		t.Errorf("%d warnings without a forge, want 1", got)
	}
}

// A runner that is stopping reports and logs nothing it could not do.
func TestAStoppingRunnerCancelsNoMerge(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if done := f.p.cancelMerges(ctx, proj, []string{"CSR-1"}); len(done) > 0 || len(f.fg.Calls()) > 0 || logs.Len() > 0 {
		t.Errorf("done %v, forge calls %v, logs %q; want none", done, f.fg.Calls(), logs.String())
	}
}

// The loop asks for the list on every poll and names a ref that is done on
// the next one, once; one that failed is not named. A poll that did not
// reach the app keeps the refs.
func TestTheLoopNamesTheCancelledMergesOnce(t *testing.T) {
	f := newFixture(t)
	f.fg.Finds = []forge.FindReply{{}, {Err: errors.New("forge down")}, {}}
	var sent [][]string
	app := &fakeApp{onPoll: func(n int, req cinderline.PollRequest) reply {
		sent = append(sent, req.CancelMerges)
		switch n {
		case 0:
			return answer(t, proj, `"cancel_merges":["CSR-6","CSR-7"]`)
		case 1:
			return reply{503, `{"message":"down"}`}
		case 2:
			return answer(t, proj, `"cancel_merges":["CSR-7"]`)
		}
		return answer(t, proj, `"cancel_merges":[]`)
	}}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Hour, lastUpkeep: time.Now()}
	for range 5 {
		l.poll()
	}
	if want := [][]string{{}, {"CSR-6"}, {"CSR-6"}, {"CSR-7"}, {}}; !reflect.DeepEqual(sent, want) {
		t.Errorf("cancel_merges sent = %#v, want %#v", sent, want)
	}
}

// An upkeep pass may still ask for the merge, so nothing is cancelled or
// named while one runs, the one the same answer starts included; the poll
// after it cancels.
func TestNoMergeIsCancelledDuringAnUpkeepPass(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{}}
	fg := blockingForge{&forge.Fake{Finds: []forge.FindReply{{PullRequest: forge.PullRequest{Number: 6}, Found: true}}, Cancels: []error{nil}}, make(chan struct{}), make(chan struct{})}
	f.p.Forge = func(string) (forge.Forge, error) { return fg, nil }
	app := &fakeApp{onPoll: func(int, cinderline.PollRequest) reply {
		return answer(t, proj, `"review":[{"ref":"CSR-7","title":"T","merge":false}],"cancel_merges":["CSR-6"]`)
	}}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Hour}
	l.poll() // starts the pass
	<-fg.started
	l.poll()
	if got := fg.Calls(); len(got) > 0 || l.unmerged != nil {
		t.Errorf("during the pass: forge calls %v, refs to name %v; want none", got, l.unmerged)
	}
	close(fg.release)
	<-l.upkeepDone
	l.upkeep, l.lastUpkeep = false, time.Now() // as Loop does
	l.poll()
	if !slices.Equal(l.unmerged, []string{"CSR-6"}) {
		t.Errorf("after the pass: refs to name %v, want CSR-6", l.unmerged)
	}
}

// Draining, the loop neither asks for the list nor cancels, also when the
// drain came while the poll was out.
func TestNoMergeIsCancelledWhileDraining(t *testing.T) {
	f := newFixture(t)
	drain := make(chan struct{})
	var sent [][]string
	app := &fakeApp{onPoll: func(n int, req cinderline.PollRequest) reply {
		sent = append(sent, req.CancelMerges)
		if n == 0 {
			close(drain)
		}
		return answer(t, proj, `"cancel_merges":["CSR-6"]`)
	}}
	l := &loop{p: f.p, c: app.client(t), ctx: context.Background(), drain: drain, runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Hour, lastUpkeep: time.Now()}
	l.poll()
	l.poll()
	if want := [][]string{{}, nil}; !reflect.DeepEqual(sent, want) {
		t.Errorf("cancel_merges sent = %#v, want %#v", sent, want)
	}
	if got := f.fg.Calls(); len(got) > 0 {
		t.Errorf("forge calls %v, want none", got)
	}
}

// hungForge answers FindPullRequest only once its context ends.
type hungForge struct{ *forge.Fake }

func (h hungForge) FindPullRequest(ctx context.Context, branch, base string) (forge.PullRequest, bool, error) {
	h.Fake.FindPullRequest(ctx, branch, base) // recorded
	<-ctx.Done()
	return forge.PullRequest{}, false, ctx.Err()
}

// A forge that hangs holds the loop no longer than cancelMergesFor for all
// the refs together, and says so.
func TestAHungForgeDoesNotHoldTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		var logs bytes.Buffer
		f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
		f.p.Forge = func(string) (forge.Forge, error) { return hungForge{f.fg}, nil }
		start := time.Now()
		done := f.p.cancelMerges(context.Background(), proj, []string{"CSR-1", "CSR-2"})
		if took := time.Since(start); len(done) > 0 || took != cancelMergesFor || len(f.fg.Calls()) != 1 {
			t.Errorf("done %v in %s after %d forge calls, want none in %s after 1", done, took, len(f.fg.Calls()), cancelMergesFor)
		}
		if got := strings.Count(logs.String(), "scheduled merge not cancelled"); got != 1 {
			t.Errorf("%d warnings, want 1: %s", got, logs.String())
		}
	})
}
