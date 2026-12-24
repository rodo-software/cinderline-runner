package run

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// refusedTurn is a Claude turn refused by the limit of typ (rateLimitType) that
// resets at reset.
func refusedTurn(typ string, reset time.Time) client.RunReply {
	return client.RunReply{Result: client.Result{
		SessionID: "s1", HitUsageLimit: true, ResetsAt: reset, Windows: &client.Windows{},
		RateLimit: &client.RateLimit{Status: "rejected", Type: typ},
	}, Err: errors.New("exit 1")}
}

// onSignIn is a project whose Claude runs on account, its windows kept in
// state, without a percentage limit.
func onSignIn(t *testing.T, state, account string) *fixture {
	f := newFixture(t)
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready", Accesses: &cinderline.ClientAccesses{
		Signin: &cinderline.AccessState{State: "ready"}, Key: &cinderline.AccessState{State: "ready"},
	}}}
	f.p.accounts = map[string]string{"claude": account}
	f.p.accesses = map[string]map[string]onAccess{"claude": {cinderline.AccessSignin: {cl: f.cl, account: account}}}
	f.p.Subscriptions = map[string]*Subscription{"claude": NewSubscription(state, "claude", discard())}
	return f
}

func (f *fixture) reported() cinderline.ReportClient {
	return (&loop{p: f.p, c: cinderline.New("http://x", "t", "0")}).report().Clients[0]
}

// Decision 2026-12-24-limit-hold: a turn that hits the 5-hour or the weekly
// limit holds its sign-in in every project on it, and in no other, without a
// percentage limit; the hold is stored before the outcome says so, and a
// restart keeps it.
func TestATurnAtTheLimitHoldsItsSignIn(t *testing.T) {
	for typ, limit := range map[string]string{"five_hour": "session", "seven_day": "week"} {
		state := t.TempDir()
		f := onSignIn(t, state, "runner")
		reset := time.Now().Add(time.Hour).Truncate(time.Second)
		f.cl.Runs = []client.RunReply{refusedTurn(typ, reset)}
		stored := false
		steps := stepsOf(runNew, `{"kind":"done","session":"paused"}`)
		app := &fakeApp{onNext: func(n int, ref string, req cinderline.NextRequest) reply {
			if req.Last != nil && req.Last.Outcome == "usage_limit" {
				_, stored = NewSubscription(state, "claude", discard()).held("runner", time.Now())
			}
			return steps(n, ref, req)
		}}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		if last := app.lasts()[0]; last.Outcome != "usage_limit" || !last.Held || deref(last.Limit) != limit || !stored {
			t.Errorf("%s: last %+v, stored before it was sent %v", typ, last, stored)
		}
		want := &cinderline.ClientHeld{Window: typ, Utilization: 100, Limit: 100, ResetsAt: reset.UTC().Format(time.RFC3339)}
		// The same project, and another one after a restart.
		for _, p := range []*fixture{f, onSignIn(t, state, "runner")} {
			c := p.reported()
			if c.State != "usage_held" || !reflect.DeepEqual(c.Held, want) || c.Accesses.Signin.State != "usage_held" ||
				!reflect.DeepEqual(c.Accesses.Signin.Held, want) || c.Accesses.Key.State != "ready" {
				t.Errorf("%s: client %+v, held %+v, sign-in %+v", typ, c, c.Held, c.Accesses.Signin)
			}
		}
		for _, account := range []string{"project WEB", ""} { // its own sign-in, a key
			if c := onSignIn(t, state, account).reported(); c.State != "ready" || c.Accesses.Signin.State != "ready" {
				t.Errorf("%s: account %q held: %+v", typ, account, c)
			}
		}
	}
}

// Every other end of a turn sets no hold and sends no held.
func TestNoLimitHold(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	unnamed := refusedTurn("", soon)
	unnamed.Result.RateLimit = nil // api_error alone
	overage := ok("s1", "Done.")
	overage.Result.Windows = &client.Windows{FiveHour: &client.Window{Utilization: 1, ResetsAt: soon}}
	for name, tc := range map[string]struct {
		account string
		turn    client.RunReply
	}{
		"a model's week":       {"runner", refusedTurn("seven_day_opus", soon)},
		"credits":              {"runner", refusedTurn("overage", soon)},
		"no known kind":        {"runner", refusedTurn("new_limit", soon)},
		"no event":             {"runner", unnamed},
		"no reset time":        {"runner", refusedTurn("five_hour", time.Time{})},
		"a reset passed":       {"runner", refusedTurn("five_hour", time.Now().Add(-time.Second))},
		"an API key":           {"", refusedTurn("five_hour", soon)},
		"finished, on overage": {"runner", overage},
	} {
		f := onSignIn(t, t.TempDir(), tc.account)
		f.cl.Runs = []client.RunReply{tc.turn}
		app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"paused"}`)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		last := app.lasts()[0]
		if b, _ := json.Marshal(last); strings.Contains(string(b), `"held"`) {
			t.Errorf("%s: sent %s", name, b)
		}
		if c := f.reported(); c.State != "ready" {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// A job offered while the sign-in is held runs, and its turn, started after
// the hold was set, ends the hold when it finishes; not when it fails.
func TestATurnThatFinishesEndsTheLimitHold(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name string
		turn client.RunReply
		held bool
	}{
		{"finished", ok("s1", "Done."), false},
		{"failed", client.RunReply{Err: errors.New("exit 1")}, true},
		{"at the limit again", refusedTurn("five_hour", reset), true},
	} {
		f := onSignIn(t, t.TempDir(), "runner")
		if !f.p.Subscriptions["claude"].hitLimit("runner", "runner", "session", reset, time.Now()) {
			t.Fatal("no hold set")
		}
		f.cl.Runs = []client.RunReply{tc.turn}
		if _, err := f.run(t, &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"paused"}`)}); err != nil {
			t.Fatal(err)
		}
		if n := len(turns(f.cl)); n != 1 {
			t.Errorf("%s: %d turns, want the offered job's", tc.name, n)
		}
		if c := f.reported(); (c.State == "usage_held") != tc.held {
			t.Errorf("%s: %+v, want held %v", tc.name, c, tc.held)
		}
	}
}

// A turn that started before the hold does not end it, one that saw other
// windows leaves it, and the reset ends it.
func TestALimitHoldLastsUntilItsReset(t *testing.T) {
	before := time.Now()
	reset := before.Add(time.Hour)
	s := NewSubscription(t.TempDir(), "claude", discard())
	s.hitLimit("runner", "runner", "session", reset, before)
	s.served("runner", "runner", before)
	s.saw("runner", "runner", &client.Windows{FiveHour: &client.Window{Utilization: 0.2, ResetsAt: reset}}, before)
	if _, held := s.held("runner", reset.Add(-time.Second)); !held {
		t.Error("the hold ended before its reset")
	}
	if h, held := s.held("runner", reset); held {
		t.Errorf("held at the reset: %+v", h)
	}
}

// A changed credential ends the hold, and a turn still going on the old one
// sets none on the new, nor brings its windows back (CLR-384).
func TestANewCredentialEndsTheLimitHold(t *testing.T) {
	state := t.TempDir()
	s := NewSubscription(state, "claude", discard())
	before := time.Now()
	reset := before.Add(time.Hour)
	s.hitLimit("runner", "runner", "week", reset, before)
	if err := ForgetWindows(state, "claude", config.Project{}); err != nil {
		t.Fatal(err)
	}
	if s.hitLimit("runner", "runner", "week", reset, before) {
		t.Error("the old credential's turn says it holds the new one")
	}
	s.saw("runner", "runner", &client.Windows{}, before)
	if _, held := s.held("runner", before); held {
		t.Error("held after the credential changed")
	}
	if _, _, seen := s.Status(); len(seen) != 0 {
		t.Errorf("seen of the new credential: %+v", seen)
	}
	if !s.hitLimit("runner", "runner", "week", reset, time.Now()) {
		t.Error("the new credential's own turn sets no hold")
	}
}

// With a limit hold and percentage limits on one sign-in, the one that
// resets last is reported, a limit hold where they reset together; without
// one, the first window over its percentage, as before.
func TestALimitHoldBesideAPercentage(t *testing.T) {
	now := time.Now()
	soon, late := now.Add(time.Hour), now.Add(72*time.Hour)
	for _, tc := range []struct {
		name           string
		hit            string // the limit hit; "": none
		reset          time.Time
		fiveHour, week int
		window         string
		limit          int
	}{
		{"percentages alone", "", time.Time{}, 80, 80, "five_hour", 80},
		{"the week's percentage resets last", "session", soon, 0, 80, "seven_day", 80},
		{"both percentages, the week's last", "session", soon, 80, 80, "seven_day", 80},
		{"the limit hold resets last", "week", late.Add(time.Hour), 80, 80, "seven_day", 100},
		{"together", "session", soon, 80, 0, "five_hour", 100},
	} {
		s := NewSubscription(t.TempDir(), "claude", discard())
		s.SetLimits(tc.fiveHour, tc.week)
		s.saw("runner", "runner", &client.Windows{
			FiveHour: &client.Window{Utilization: 0.9, ResetsAt: soon}, SevenDay: &client.Window{Utilization: 0.85, ResetsAt: late},
		}, now)
		s.hitLimit("runner", "runner", tc.hit, tc.reset, now)
		if h, held := s.held("runner", now); !held || h.Name != tc.window || h.Limit != tc.limit {
			t.Errorf("%s: %v %+v, want %s at %d", tc.name, held, h, tc.window, tc.limit)
		}
	}
}
