package run

import (
	"bytes"
	"log/slog"
	"path/filepath"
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
	file := filepath.Join(t.TempDir(), SubscriptionFile)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	now := time.Now()
	s := NewSubscription(file, log)
	s.saw("runner", "runner", &client.Windows{
		FiveHour: &client.Window{Utilization: 0.29, ResetsAt: now.Add(time.Hour)},
		SevenDay: &client.Window{Utilization: 0.9, ResetsAt: now.Add(-time.Minute)}, // reset passed: 0
	})
	s.saw("runner", "runner", nil) // a turn without an event changes nothing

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

	again := NewSubscription(file, log)
	again.SetLimits(29, 0)
	if _, held := again.held("runner", now); !held {
		t.Error("a restart forgot what was seen")
	}

	again.saw("runner", "runner", &client.Windows{})
	again.saw("project WEB", "WEB", &client.Windows{})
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

// CLR-362, CL-604: while the project's sign-in is at a limit, the report
// has claude usage_held with its window, and ready again once the window
// resets; the hold starts and ends with one log line each. Other clients
// and a project on an API key are never held.
func TestTheReportHoldsClaudeAtItsLimit(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready"}, {Name: "codex", State: "ready"}}
	f.p.Subscription = NewSubscription(filepath.Join(t.TempDir(), SubscriptionFile), f.p.Log)
	f.p.Subscription.SetLimits(80, 0)
	f.p.claudeAccount = "runner"
	reset := time.Now().Add(time.Second).Truncate(time.Second)
	f.p.Subscription.saw("runner", "runner", &client.Windows{FiveHour: &client.Window{Utilization: 0.82, ResetsAt: reset}})
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}

	for range 2 {
		c := l.report().Clients
		want := &cinderline.ClientHeld{Window: "five_hour", Utilization: 82, Limit: 80, ResetsAt: reset.UTC().Format(time.RFC3339)}
		if c[0].State != "usage_held" || !reflect.DeepEqual(c[0].Held, want) || c[1].State != "ready" || c[1].Held != nil {
			t.Fatalf("clients %+v, held %+v", c, c[0].Held)
		}
	}
	if f.p.clients[0].State != "ready" {
		t.Error("the hold changed the detected state")
	}
	f.p.claudeAccount = "" // an API key
	if c := l.report().Clients; c[0].State != "ready" {
		t.Errorf("an API key held: %+v", c[0])
	}
	f.p.claudeAccount = "runner"
	l.report()
	time.Sleep(time.Until(reset) + 10*time.Millisecond)
	if c := l.report().Clients; c[0].State != "ready" || c[0].Held != nil {
		t.Errorf("held after the reset: %+v", c[0])
	}
	if s, e := strings.Count(logs.String(), "no new Claude runs"), strings.Count(logs.String(), "Claude runs start again"); s != 2 || e != 2 {
		t.Errorf("%d start and %d end lines, want 2 each (the API key let go once):\n%s", s, e, logs.String())
	}
}

// CLR-384: a new sign-in or key forgets its windows at once in a running
// runner and in the file, and no other sign-in's.
func TestForgetClaudeWindows(t *testing.T) {
	state := t.TempDir()
	s := NewSubscription(filepath.Join(state, SubscriptionFile), slog.New(slog.DiscardHandler))
	s.SetLimits(0, 80)
	now := time.Now()
	full := &client.Windows{SevenDay: &client.Window{Utilization: 0.9, ResetsAt: now.Add(72 * time.Hour)}}
	s.saw("runner", "runner", full)
	s.saw("project WEB", "WEB", full)

	for _, p := range []config.Project{{}, testCfg} { // the runner's, then a project's without windows
		if err := ForgetClaudeWindows(state, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, held := s.held("runner", now); held {
		t.Error("the runner's sign-in still held")
	}
	if _, held := s.held("project WEB", now); !held {
		t.Error("another sign-in's windows forgotten")
	}
	if _, _, seen := NewSubscription(s.file, s.log).Status(); len(seen) != 1 || seen[0].Label != "WEB" {
		t.Errorf("file holds %+v, want WEB's alone", seen)
	}
	if err := ForgetClaudeWindows(state, config.Project{Key: "WEB", Workspace: config.DefaultWorkspace}); err != nil {
		t.Fatal(err)
	}
	if _, _, seen := s.Status(); len(seen) != 0 {
		t.Errorf("after the project's: %+v", seen)
	}
}
