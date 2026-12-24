package run

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/zalando/go-keyring"
)

// CLR-362: a sign-in is held at or over a limit until its window resets,
// never without a limit or for another sign-in, and what was seen outlives
// a restart. Windows that could not be read hold nothing and warn once.
func TestSubscription(t *testing.T) {
	state := t.TempDir()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	now := time.Now()
	s := NewSubscription(state, "claude", log)
	s.saw("runner", "runner", &client.Windows{
		FiveHour: &client.Window{Utilization: 0.29, ResetsAt: now.Add(time.Hour)},
		SevenDay: &client.Window{Utilization: 0.9, ResetsAt: now.Add(-time.Minute)}, // reset passed: 0
	}, now)
	s.saw("runner", "runner", nil, now) // a turn without an event changes nothing

	for _, tc := range []struct {
		fiveHour, week int
		held           bool
	}{{0, 0, false}, {30, 0, false}, {29, 0, true}, {0, 1, false}} {
		s.SetLimits(tc.fiveHour, tc.week)
		h, held := s.held("runner", now)
		if held != tc.held || held && (h.Name != "five_hour" || h.Limit != 29) {
			t.Errorf("limits %d, %d: held %v %+v, want %v", tc.fiveHour, tc.week, held, h, tc.held)
		}
	}
	s.SetLimits(29, 0)
	if _, held := s.held("runner", now.Add(2*time.Hour)); held {
		t.Error("held after the window reset")
	}
	if _, held := s.held("project WEB", now); held {
		t.Error("another sign-in held")
	}

	again := NewSubscription(state, "claude", log)
	again.SetLimits(29, 0)
	if _, held := again.held("runner", now); !held {
		t.Error("a restart forgot what was seen")
	}

	again.saw("runner", "runner", &client.Windows{}, now)
	again.saw("project WEB", "WEB", &client.Windows{}, now)
	if _, held := again.held("runner", now); held {
		t.Error("held on windows that could not be read")
	}
	if n := strings.Count(logs.String(), "could not be read"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, logs.String())
	}
	if _, _, seen := again.Status(); len(seen) != 2 || seen[0].Label != "WEB" || !seen[1].Unknown {
		t.Errorf("status %+v", seen)
	}
}

// CLR-362: a project's Claude turns use the runner's subscription, the
// project's own, or none on an API key.
func TestClaudeAccount(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	own := "project " + testCfg.ID()
	for _, tc := range []struct {
		name, cred  string
		runnerLogin bool
		want        string
	}{
		{"runner's sign-in", "", true, "runner"},
		{"project's sign-in", "", false, own},
		{"runner's setup token", "sk-ant-oat01-x", false, "runner"},
		{"API key", "sk-ant-api03-x", false, ""},
	} {
		if got := claudeAccount(sec, testCfg, tc.cred, tc.runnerLogin); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if _, err := sec.Set(testCfg, secrets.ClientKeys["claude"], "sk-ant-oat01-x"); err != nil {
		t.Fatal(err)
	}
	if got := claudeAccount(sec, testCfg, "sk-ant-oat01-x", false); got != own {
		t.Errorf("project's setup token: %q, want %q", got, own)
	}
}

// CLR-362, CL-604, decision 2026-12-08-codex-usage-limits: while the
// project's sign-in of a client is at that client's limit, the report has
// the client usage_held with its window, and ready again once the window
// resets; the hold starts and ends with one log line each. Other clients,
// another client's limit and a project on an API key are never held.
func TestTheReportHoldsAClientAtItsLimit(t *testing.T) {
	for _, held := range []string{"claude", "codex"} {
		other := map[string]string{"claude": "codex", "codex": "claude"}[held]
		f := newFixture(t)
		var logs bytes.Buffer
		f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
		f.p.clients = []cinderline.ReportClient{{Name: held, State: "ready"}, {Name: other, State: "ready"}, {Name: "gemini", State: "ready"}}
		state := t.TempDir()
		f.p.Subscriptions = map[string]*Subscription{held: NewSubscription(state, held, f.p.Log), other: NewSubscription(state, other, f.p.Log)}
		f.p.Subscriptions[held].SetLimits(80, 0)
		f.p.Subscriptions[other].SetLimits(0, 0)
		f.p.accounts = map[string]string{held: "runner", other: "runner"}
		reset := time.Now().Add(2 * time.Second).Truncate(time.Second) // 1 to 2 seconds away: with 1 it could pass before the first report
		full := &client.Windows{FiveHour: &client.Window{Utilization: 0.82, ResetsAt: reset}}
		f.p.sawWindows(held, "runner", full, time.Now())
		f.p.sawWindows(other, "runner", full, time.Now()) // seen, but no limit
		l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}

		for range 2 {
			c := l.report().Clients
			want := &cinderline.ClientHeld{Window: "five_hour", Utilization: 82, Limit: 80, ResetsAt: reset.UTC().Format(time.RFC3339)}
			if c[0].State != "usage_held" || !reflect.DeepEqual(c[0].Held, want) || c[1].State != "ready" || c[1].Held != nil || c[2].State != "ready" {
				t.Fatalf("%s: clients %+v, held %+v", held, c, c[0].Held)
			}
		}
		if f.p.clients[0].State != "ready" {
			t.Errorf("%s: the hold changed the detected state", held)
		}
		f.p.accounts[held] = "" // an API key
		if c := l.report().Clients; c[0].State != "ready" {
			t.Errorf("%s: an API key held: %+v", held, c[0])
		}
		f.p.accounts[held] = "runner"
		l.report()
		time.Sleep(time.Until(reset) + 10*time.Millisecond)
		if c := l.report().Clients; c[0].State != "ready" || c[0].Held != nil {
			t.Errorf("%s: held after the reset: %+v", held, c[0])
		}
		if s, e := strings.Count(logs.String(), "no new runs of a client"), strings.Count(logs.String(), "start again"); s != 2 || e != 2 || strings.Count(logs.String(), "client="+held) != 4 {
			t.Errorf("%s: %d start and %d end lines, want 2 each (the API key let go once), all of it:\n%s", held, s, e, logs.String())
		}
	}
}

// Decision 2026-12-08-codex-usage-limits: a project's Codex agents use the
// runner's ChatGPT sign-in, the project's own, or none on an API key.
func TestCodexAccount(t *testing.T) {
	for _, tc := range []struct {
		name, cred  string
		runnerLogin bool
		want        string
	}{
		{"runner's sign-in", "", true, "runner"},
		{"project's sign-in", "", false, "project " + testCfg.ID()},
		{"API key", "sk-proj-x", false, ""},
	} {
		if got := codexAccount(testCfg, tc.cred, tc.runnerLogin); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// CLR-384: a new sign-in or key forgets its windows at once in a running
// runner and in the file, and no other sign-in's nor another client's.
func TestForgetWindows(t *testing.T) {
	state := t.TempDir()
	s := NewSubscription(state, "claude", slog.New(slog.DiscardHandler))
	codex := NewSubscription(state, "codex", slog.New(slog.DiscardHandler))
	s.SetLimits(0, 80)
	now := time.Now()
	full := &client.Windows{SevenDay: &client.Window{Utilization: 0.9, ResetsAt: now.Add(72 * time.Hour)}}
	s.saw("runner", "runner", full, now)
	s.saw("project WEB", "WEB", full, now)
	codex.saw("runner", "runner", full, now)

	for _, p := range []config.Project{{}, testCfg} { // the runner's, then a project's without windows
		if err := ForgetWindows(state, "claude", p); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, seen := codex.Status(); len(seen) != 1 {
		t.Errorf("Codex's windows forgotten with Claude's: %+v", seen)
	}
	if _, held := s.held("runner", now); held {
		t.Error("the runner's sign-in still held")
	}
	if _, held := s.held("project WEB", now); !held {
		t.Error("another sign-in's windows forgotten")
	}
	if _, _, seen := NewSubscription(state, "claude", s.log).Status(); len(seen) != 1 || seen[0].Label != "WEB" {
		t.Errorf("file holds %+v, want WEB's alone", seen)
	}
	if err := ForgetWindows(state, "claude", config.Project{Key: "WEB", Workspace: config.DefaultWorkspace}); err != nil {
		t.Fatal(err)
	}
	if _, _, seen := s.Status(); len(seen) != 0 {
		t.Errorf("after the project's: %+v", seen)
	}
}

// CLR-569: windows that cannot be encoded leave the file, and so what was
// seen of every other sign-in, as it was.
func TestWindowsThatCannotBeEncodedAreNotWritten(t *testing.T) {
	s := NewSubscription(t.TempDir(), "codex", discard())
	s.SetLimits(80, 0)
	now := time.Now()
	s.saw("runner", "runner", &client.Windows{FiveHour: &client.Window{Utilization: 0.9, ResetsAt: now.Add(time.Hour)}}, now)
	s.saw("project WEB", "WEB", &client.Windows{FiveHour: &client.Window{Utilization: 0.9, ResetsAt: time.UnixMilli(now.UnixMilli() * 1000)}}, now)
	if _, held := s.held("runner", now); !held {
		t.Error("the runner's windows were lost")
	}
}
