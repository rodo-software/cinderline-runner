package cli

import (
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-341: host-policy sets the host policy, runner-wide, keeps the
// projects, and without an argument says which it is.
func TestHostPolicy(t *testing.T) {
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	c, out, errb := newCLI(t, "")
	saveConfig(t, c, web)
	policy := func() string {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Hosts()
	}
	for _, bad := range [][]string{{"on"}, {"open"}, {"log", "strict"}, {"--project", "WEB", "log"}} {
		if code := c.Run(append([]string{"host-policy"}, bad...)); code != 2 {
			t.Errorf("host-policy %q: code %d, want 2", bad, code)
		}
	}
	if code := c.Run([]string{"host-policy"}); code != 0 || !strings.Contains(out.String(), "is consent") {
		t.Errorf("host-policy = %d, %q; want consent", code, out.String())
	}
	for _, p := range []string{config.HostsStrict, config.HostsLog, config.HostsConsent} {
		if code := c.Run([]string{"host-policy", p}); code != 0 || policy() != p {
			t.Fatalf("%s: code %d, policy %s, stderr %q", p, code, policy(), errb.String())
		}
		out.Reset()
		if code := c.Run([]string{"host-policy"}); code != 0 || !strings.Contains(out.String(), "is "+p) {
			t.Errorf("host-policy = %d, %q; want %s", code, out.String(), p)
		}
	}
	if len(projects(t, c)) != 1 {
		t.Error("the project was lost")
	}
}
