package cli

import (
	"fmt"
	"slices"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// hostPolicies says what each host policy lets agents reach (CLR-341).
var hostPolicies = map[string]string{
	config.HostsLog:     "agents reach any public host, and each one on no allowlist is logged",
	config.HostsConsent: "a person can open a host the egress proxy refused for one issue's runs in Cinderline",
	config.HostsStrict:  "only allow_hosts in config.json opens a host, which `" + name.Name + " allow-host` sets",
}

// hostPolicy sets the host policy of the whole runner, or says which it is.
func (c *CLI) hostPolicy(args []string) int {
	f := c.flags("host-policy", "[log|consent|strict]")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if f.NArg() > 1 || f.NArg() == 1 && !slices.Contains([]string{config.HostsLog, config.HostsConsent, config.HostsStrict}, f.Arg(0)) {
		f.Usage()
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	if f.NArg() == 0 {
		fmt.Fprintf(c.Stdout, "The host policy is %s: %s\n", cfg.Hosts(), hostPolicies[cfg.Hosts()])
		return 0
	}
	if err := manage.SetHostPolicy(c.Paths, f.Arg(0)); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "The host policy is %s for every project of this %s: %s\n", f.Arg(0), name.Name, hostPolicies[f.Arg(0)])
	c.reload()
	return 0
}
