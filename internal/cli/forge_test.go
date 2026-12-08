package cli

import (
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-392: forge shows, sets and clears one project's forge, refuses a kind
// config.json does not take, and reloads the runner after each change.
func TestForge(t *testing.T) {
	c, out, _ := reloadCLI(t, "")
	errb := &strings.Builder{}
	c.Stderr = errb
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	api := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "API", Repository: "https://github.com/o/api", Forge: "github"}
	saveConfig(t, c, web, api)
	f := serveFakeRunner(t, c, "", false)
	reloaded := func() bool {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		r := f.reloaded
		f.reloaded = false
		return r
	}
	forges := func() (web, api string) {
		t.Helper()
		ps := projects(t, c)
		return ps[0].Forge, ps[1].Forge
	}
	run := func(args ...string) int {
		t.Helper()
		out.Reset()
		errb.Reset()
		return c.Run(append([]string{"forge"}, args...))
	}

	if code := run("show", "--project", "WEB"); code != 0 || out.String() != "WEB is on forgejo, told from the repository's host\n" {
		t.Errorf("show from the host: code %d, %q", code, out.String())
	}
	if code := run("show", "--project", "API"); code != 0 || out.String() != "API is on github\n" {
		t.Errorf("show set: code %d, %q", code, out.String())
	}
	if code := run("set", "GitLab", "--project", "WEB"); code != 0 || !reloaded() || !strings.Contains(out.String(), "WEB is on gitlab") {
		t.Fatalf("set: code %d, %q, stderr %q", code, out.String(), errb.String())
	}
	if w, a := forges(); w != "gitlab" || a != "github" {
		t.Errorf("after set: WEB %q, API %q", w, a)
	}
	for _, bad := range []string{"gitea", "bitbucket"} {
		if code := run("set", bad, "--project", "WEB"); code != 1 || errb.Len() == 0 || reloaded() {
			t.Errorf("set %s: code %d, stderr %q; want 1", bad, code, errb.String())
		}
	}
	if w, _ := forges(); w != "gitlab" {
		t.Errorf("refused sets changed the setting: %q", w)
	}
	if code := run("clear", "--project", "WEB"); code != 0 || !reloaded() || !strings.Contains(out.String(), "forgejo, told from the repository's host") {
		t.Errorf("clear: code %d, %q, stderr %q", code, out.String(), errb.String())
	}
	if w, a := forges(); w != "" || a != "github" {
		t.Errorf("after clear: WEB %q, API %q", w, a)
	}
	if code := run("clear", "--project", "WEB"); code != 0 || reloaded() || !strings.Contains(out.String(), "nothing changed") {
		t.Errorf("clear again: code %d, %q", code, out.String())
	}
	for _, usage := range [][]string{{}, {"show"}, {"set", "--project", "WEB"}, {"set", "-x", "--project", "WEB"}, {"set", "gitlab"}, {"move", "--project", "WEB"}, {"clear", "gitlab", "--project", "WEB"}} {
		if code := run(usage...); code != 2 {
			t.Errorf("forge %q: code %d, want 2", usage, code)
		}
	}
}
