package run

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// refuseBlank is rep, or the app's 422 when a coded text of req has a blank
// value: Laravel makes it null, which RunnerRules::coded() refuses.
func refuseBlank(t *testing.T, req any, rep reply) reply {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var body any
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	var blank func(v any, values bool) bool
	blank = func(v any, values bool) bool {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				if blank(e, k == "values" || strings.HasSuffix(k, "_values")) {
					return true
				}
				if s, ok := e.(string); values && ok && strings.TrimSpace(s) == "" {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(v, func(e any) bool { return blank(e, false) })
		}
		return false
	}
	if blank(body, false) {
		return reply{422, `{"message":"Each value of the values field must be a string or a number."}`}
	}
	return rep
}

// CLR-577: the report of a turn that printed nothing until the idle limit
// reaches the app, with its usage; the blank last line is left out.
func TestATurnWithoutOutputIsReported(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{{Result: client.Result{SessionID: "s", Usage: &client.Usage{InputTokens: 7}},
		Err: text.Wrap(environment.ErrIdle, "idle", text.Values{"duration": "20m0s", "line": ""})}}
	steps := stepsOf(runNew)
	app := &fakeApp{onNext: func(n int, ref string, req cinderline.NextRequest) reply {
		return refuseBlank(t, req, steps(n, ref, req))
	}}
	if _, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 1 {
		t.Fatalf("%d reports, want the turn's", len(lasts))
	}
	l := lasts[0]
	if want := map[string]any{"duration": "20m0s"}; l.Outcome != "idle" || l.Usage == nil || l.ErrorCode != "idle" || !reflect.DeepEqual(l.ErrorValues, want) {
		t.Errorf("sent %s; want idle with its usage and values %v", show(l), want)
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Origin != "kept" {
		t.Errorf("note %+v, want kept: the app answered the report", n)
	}
}

// CLR-577: a merge the forge refused without a word is a fact the app takes.
func TestARefusalWithoutAMessageReachesTheApp(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{Branches: []string{"cinderline/CSR-7"}}}
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-7"}}
	f.ws.Ancestors = fill(2, workspace.IsAncestorReply{})
	f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending}}
	f.fg.Finds = []forge.FindReply{{PullRequest: forge.PullRequest{URL: "u7"}, Found: true}}
	f.fg.Merges = []error{forge.RefusedError("Forgejo", 409, "")}
	app := &fakeApp{onPoll: func(n int, req cinderline.PollRequest) reply {
		if n == 0 {
			return answer(t, proj, `"review":[{"ref":"CSR-7","title":"Seven","merge":true}]`)
		}
		return refuseBlank(t, req, answer(t, proj, `"review":[]`))
	}}
	l := factLoop(t, f, app)
	l.poll()
	l.upkeep, l.facts, l.lastUpkeep = false, <-l.upkeepDone, time.Time{}
	l.poll()
	sent := app.pollsSoFar()[1].Review
	if l.backoff != 0 || len(sent) != 1 || deref(sent[0].Reason) == "" || sent[0].ReasonCode != "merge_refused" || !reflect.DeepEqual(sent[0].ReasonValues, map[string]any{"forge": "Forgejo", "status": 409.0}) {
		t.Errorf("sent %+v, backoff %v; want the refusal without its message, answered", sent, l.backoff)
	}
}

// CLR-577: facts the app refuses are not sent again, so they never keep the
// project from its polls. Facts that were not in the refused poll, or whose
// poll the app did not answer, stay.
func TestFactsOfARefusedPollAreDropped(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		due          bool // the review facts are in the poll
		facts, check bool // still held after it
	}{
		{"refused", 422, true, false, false},
		{"refused without the review facts", 422, false, true, false},
		{"unavailable", 503, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var log strings.Builder
			f.p.Log = slog.New(slog.NewTextHandler(&log, nil))
			app := &fakeApp{onPoll: func(n int, _ cinderline.PollRequest) reply {
				if n == 0 {
					return reply{tc.status, `{"message":"no"}`}
				}
				return answer(t, proj, "")
			}}
			l := factLoop(t, f, app)
			l.facts = []cinderline.ReviewFact{{Ref: "CSR-7", PullRequest: "open"}}
			l.checked = []cinderline.MergeCheckFact{{Ref: "CSR-8", PullRequest: "open"}}
			if !tc.due {
				l.lastUpkeep = time.Now()
			}
			l.poll()
			if (l.facts != nil) != tc.facts || (l.checked != nil) != tc.check {
				t.Errorf("held after the poll: review %v, merge checks %v; want %v, %v", l.facts, l.checked, tc.facts, tc.check)
			}
			if got := strings.Contains(log.String(), "facts dropped"); got != (tc.status == 422) {
				t.Errorf("warned %v, log:\n%s", got, log.String())
			}
			l.poll()
			if next := app.pollsSoFar()[1]; tc.status == 422 && tc.due && (next.Review == nil || len(next.Review) > 0 || len(next.MergeChecks) > 0) {
				t.Errorf("next poll: review %v, merge checks %v; want the lists asked for with no facts", next.Review, next.MergeChecks)
			}
		})
	}
}

// factLoop is a loop to poll by hand, its review facts due.
func factLoop(t *testing.T, f *fixture, app *fakeApp) *loop {
	t.Helper()
	return &loop{p: f.p, c: app.client(t), ctx: context.Background(), runDone: make(chan ended, 1), upkeepDone: make(chan []cinderline.ReviewFact, 1), review: time.Hour}
}
