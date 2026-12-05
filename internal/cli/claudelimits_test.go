package cli

import (
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-362: claude-limits shows, sets and turns off each runner-wide limit
// through manage, refuses values outside 1 to 100, and reloads the runner
// after a change.
func TestClaudeLimits(t *testing.T) {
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
		return c.Run(append([]string{"claude-limits"}, args...))
	}
	limits := func() (int, int) {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.ClaudeFiveHourLimit, cfg.ClaudeWeekLimit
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
