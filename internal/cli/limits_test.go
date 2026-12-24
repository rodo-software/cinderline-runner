package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/run"
)

// CLR-362, decision 2026-12-08-codex-usage-limits: claude-limits and
// codex-limits show, set and turn off each runner-wide limit of their
// client through manage, refuse values outside 1 to 100, and reload the
// runner after a change.
func TestLimits(t *testing.T) {
	for _, client := range config.LimitClients {
		t.Run(client, func(t *testing.T) { testLimits(t, client) })
	}
}

func testLimits(t *testing.T, client string) {
	c, out, _ := reloadCLI(t, "")
	errb := &strings.Builder{}
	c.Stderr = errb
	saveConfig(t, c, config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"})
	f := serveFakeRunner(t, c, "", false)
	reloaded := func() bool {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		r := f.reloaded
		f.reloaded = false
		return r
	}
	run := func(args ...string) int {
		t.Helper()
		out.Reset()
		errb.Reset()
		return c.Run(append([]string{client + "-limits"}, args...))
	}
	limits := func() (int, int) {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		fiveHour, week := cfg.Limits(client)
		return *fiveHour, *week
	}

	if code := run(); code != 0 || reloaded() || !strings.Contains(out.String(), "no limit of the 5-hour window and no limit of the weekly") {
		t.Errorf("show: code %d, %q", code, out.String())
	}
	if code := run("5h", "80"); code != 0 || !reloaded() || !strings.Contains(out.String(), "at 80% of the 5-hour window and no limit") {
		t.Errorf("set 5h: code %d, %q, stderr %q", code, out.String(), errb.String())
	}
	if code := run("week", "95"); code != 0 || !reloaded() {
		t.Errorf("set week: code %d, stderr %q", code, errb.String())
	}
	if fh, wk := limits(); fh != 80 || wk != 95 {
		t.Errorf("limits %d, %d; want 80, 95", fh, wk)
	}
	for _, bad := range [][]string{{"5h", "0"}, {"5h", "101"}, {"week", "-1"}, {"week", "half"}} {
		if code := run(bad...); code != 1 || !strings.Contains(errb.String(), "1 to 100") || reloaded() {
			t.Errorf("%q: code %d, stderr %q; want 1 and the range", bad, code, errb.String())
		}
	}
	if code := run("5h", "off"); code != 0 || !reloaded() {
		t.Errorf("off: code %d, stderr %q", code, errb.String())
	}
	if fh, wk := limits(); fh != 0 || wk != 95 {
		t.Errorf("limits %d, %d after off; want 0, 95", fh, wk)
	}
	for _, usage := range [][]string{{"5h"}, {"day", "50"}, {"5h", "50", "x"}} {
		if code := run(usage...); code != 2 {
			t.Errorf("%q: code %d, want 2", usage, code)
		}
	}
}

// Decisions 2026-12-24-limit-hold and 2026-12-24-codex-limit-hold:
// claude-limits and codex-limits name each sign-in held at its limit and
// until when, and each model held at its own (CLR-593), not one whose limit
// has reset.
func TestLimitsShowsLimitHolds(t *testing.T) {
	for client, label := range map[string]string{"claude": "Claude", "codex": "Codex"} {
		t.Run(client, func(t *testing.T) { testLimitsShowsLimitHolds(t, client, label) })
	}
}

func testLimitsShowsLimitHolds(t *testing.T, client, label string) {
	c, out, _ := newCLI(t, "")
	saveConfig(t, c)
	reset := time.Now().Add(time.Hour)
	b, _ := json.Marshal(map[string]run.Seen{
		"runner": {Label: "runner", LimitHolds: map[string]run.LimitHold{"five_hour": {ResetsAt: reset}, "seven_day": {ResetsAt: time.Now().Add(-time.Hour)}},
			ModelHolds: map[string]run.LimitHold{"sonnet-5": {ResetsAt: reset}, "opus-5": {ResetsAt: reset}, "haiku-5": {ResetsAt: time.Now().Add(-time.Hour)}}},
		"project WEB": {Label: "WEB", LimitHolds: map[string]run.LimitHold{"seven_day": {ResetsAt: reset}}},
	})
	if err := config.WriteFile(filepath.Join(c.Paths.State, run.WindowsFile(client)), b); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{client + "-limits"}); code != 0 {
		t.Fatalf("code %d", code)
	}
	until := reset.Local().Format(time.DateTime)
	want := "The sign-in of project WEB is held at its weekly limit: no new " + label + " runs on it until " + until +
		"\nThe runner's sign-in is held at its 5-hour limit: no new " + label + " runs on it until " + until +
		"\nThe runner's sign-in is held at the weekly limit of opus-5: no new runs on that model until " + until +
		"\nThe runner's sign-in is held at the weekly limit of sonnet-5: no new runs on that model until " + until + "\n"
	if !strings.HasSuffix(out.String(), want) || strings.Count(out.String(), "held at") != 4 {
		t.Errorf("stdout %q, want it to end with %q", out.String(), want)
	}
}
