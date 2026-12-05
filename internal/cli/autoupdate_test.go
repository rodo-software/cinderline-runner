package cli

import (
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-370: auto-update turns auto-update on and off, runner-wide, keeps the
// projects, and without an argument says which it is: on when unset.
func TestAutoUpdate(t *testing.T) {
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	c, out, errb := newCLI(t, "")
	saveConfig(t, c, web)
	on := func() bool {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.AutoUpdateOn()
	}
	for _, bad := range [][]string{{"yes"}, {"on", "off"}, {"--project", "WEB", "off"}} {
		if code := c.Run(append([]string{"auto-update"}, bad...)); code != 2 {
			t.Errorf("auto-update %q: code %d, want 2", bad, code)
		}
	}
	if code := c.Run([]string{"auto-update"}); code != 0 || !strings.HasPrefix(out.String(), "Auto-update is on") {
		t.Errorf("auto-update = %d, %q; want it on", code, out.String())
	}
	if code := c.Run([]string{"auto-update", "off"}); code != 0 || on() {
		t.Fatalf("off: code %d, on %v, stderr %q", code, on(), errb.String())
	}
	if len(projects(t, c)) != 1 {
		t.Error("the project was lost")
	}
	out.Reset()
	if code := c.Run([]string{"auto-update"}); code != 0 || !strings.HasPrefix(out.String(), "Auto-update is off") {
		t.Errorf("auto-update = %d, %q; want it off", code, out.String())
	}
	if code := c.Run([]string{"auto-update", "on"}); code != 0 || !on() {
		t.Errorf("on: code %d, on %v", code, on())
	}
}

// auto-update reloads a running runner, as the other config commands do.
func TestAutoUpdateReloads(t *testing.T) {
	c, _, _ := reloadCLI(t, "")
	f := serveFakeRunner(t, c, "", false)
	if code := c.Run([]string{"auto-update", "off"}); code != 0 {
		t.Fatalf("code %d", code)
	}
	if _, _, reloaded := f.state(); !reloaded {
		t.Error("the runner was not reloaded")
	}
}
