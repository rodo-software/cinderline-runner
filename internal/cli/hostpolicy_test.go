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
	stored := func() string {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.HostPolicy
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
		if code := c.Run([]string{"host-policy", p}); code != 0 || policy() != p || stored() != p {
			t.Fatalf("%s: code %d, policy %s, stderr %q", p, code, policy(), errb.String())
		}
		out.Reset()
		if code := c.Run([]string{"host-policy"}); code != 0 || !strings.Contains(out.String(), "is "+p) || strings.Contains(out.String(), "not set") {
			t.Errorf("host-policy = %d, %q; want %s", code, out.String(), p)
		}
	}
	// CLR-471: clear removes the runner's own policy, and the listing says
	// it is not set, so it is only the default consent.
	if code := c.Run([]string{"host-policy", "clear"}); code != 0 || stored() != "" || policy() != config.HostsConsent {
		t.Fatalf("clear: code %d, stored %q, stderr %q", code, stored(), errb.String())
	}
	out.Reset()
	if code := c.Run([]string{"host-policy"}); code != 0 || !strings.Contains(out.String(), "not set") || !strings.Contains(out.String(), "is consent") {
		t.Errorf("host-policy after clear = %d, %q; want not set, consent", code, out.String())
	}
	if len(projects(t, c)) != 1 {
		t.Error("the project was lost")
	}
}

// CLR-446: host-policy POLICY --project KEY or --provider NAME sets that
// one's own policy and clear removes it, leaving the runner-wide one; the
// listing names each one set; a bad combination is a usage error.
func TestHostPolicyPerLevel(t *testing.T) {
	sbah := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "SBAH", Repository: "https://git.example.com/o/sbah"}
	c, out, errb := newCLI(t, "")
	cfg := &config.Config{Projects: []config.Project{sbah}, Providers: []config.Provider{{Name: "lan", BaseURL: "http://localhost:11434/v1"}}, HostPolicy: config.HostsLog}
	if err := cfg.Save(c.Paths.File); err != nil {
		t.Fatal(err)
	}
	load := func() *config.Config {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, bad := range [][]string{{"strict", "--project", "SBAH", "--provider", "lan"}, {"strict", "-url", "https://a.example.com"}, {"strict", "--project", "SBAH", "extra"}, {"--provider", "lan"}} {
		if code := c.Run(append([]string{"host-policy"}, bad...)); code != 2 {
			t.Errorf("host-policy %q: code %d, want 2", bad, code)
		}
	}
	if code := c.Run([]string{"host-policy", "strict", "--project", "NOPE"}); code != 1 {
		t.Errorf("unknown project: code %d, want 1", code)
	}
	if code := c.Run([]string{"host-policy", "strict", "--project", "SBAH"}); code != 0 || load().Projects[0].HostPolicy != config.HostsStrict {
		t.Fatalf("--project: code %d, stderr %q", code, errb.String())
	}
	if code := c.Run([]string{"host-policy", "consent", "--provider", "lan"}); code != 0 || load().Providers[0].HostPolicy != config.HostsConsent {
		t.Fatalf("--provider: code %d, stderr %q", code, errb.String())
	}
	if got := load(); got.HostPolicy != config.HostsLog {
		t.Errorf("runner-wide policy %q, want log kept", got.HostPolicy)
	}
	out.Reset()
	if code := c.Run([]string{"host-policy"}); code != 0 || !strings.Contains(out.String(), "is log") || !strings.Contains(out.String(), "project SBAH: strict") || !strings.Contains(out.String(), "provider lan: consent") || !strings.Contains(out.String(), "strictest") {
		t.Errorf("listing = %d, %q", code, out.String())
	}
	if code := c.Run([]string{"host-policy", "clear", "--project", "SBAH"}); code != 0 || load().Projects[0].HostPolicy != "" {
		t.Errorf("clear: code %d, stderr %q", code, errb.String())
	}
	out.Reset()
	if c.Run([]string{"host-policy"}); strings.Contains(out.String(), "SBAH") {
		t.Errorf("listing after clear = %q", out.String())
	}
}
