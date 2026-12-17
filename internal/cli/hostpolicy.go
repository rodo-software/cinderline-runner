package cli

import (
	"fmt"
	"slices"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

const hostPolicyUsage = "[log|consent|strict|clear [" + projectUsage + " | --provider NAME]]"

// hostPolicies says what each host policy lets agents reach (CLR-341).
var hostPolicies = map[string]string{
	config.HostsLog:     "agents reach any public host, and each one on no allowlist is logged",
	config.HostsConsent: "a person can open a host the egress proxy refused for one issue's runs in Cinderline",
	config.HostsStrict:  "only allow_hosts in config.json opens a host, which `" + name.Name + " allow-host` sets",
}

// strictestRule is the rule that merges the levels (CLR-446).
const strictestRule = "A run takes the strictest of the runner's, its project's and its agent's provider's host policy: log, then consent, then strict."

// hostPolicy sets or clears the host policy of the whole runner, or with
// --project or --provider that one's own (CLR-446), or without arguments
// lists the runner's and every project's and provider's own.
func (c *CLI) hostPolicy(args []string) int {
	f := c.flags("host-policy", hostPolicyUsage)
	if len(args) == 0 {
		cfg, err := c.loadConfig()
		if err != nil {
			return c.fail(err)
		}
		if cfg.HostPolicy == "" {
			fmt.Fprintf(c.Stdout, "The runner-wide host policy is not set, so it is %s (the default): %s\n", config.HostsConsent, hostPolicies[config.HostsConsent])
		} else {
			fmt.Fprintf(c.Stdout, "The runner-wide host policy is %s: %s\n", cfg.HostPolicy, hostPolicies[cfg.HostPolicy])
		}
		for _, p := range cfg.Projects {
			if p.HostPolicy != "" {
				fmt.Fprintf(c.Stdout, "  project %s: %s\n", p.Label(), p.HostPolicy)
			}
		}
		for _, p := range cfg.Providers {
			if p.HostPolicy != "" {
				fmt.Fprintf(c.Stdout, "  provider %s: %s\n", p.Name, p.HostPolicy)
			}
		}
		fmt.Fprintln(c.Stdout, strictestRule)
		return 0
	}
	// The policy comes before the flags, as parallel's N does: flag parsing stops at it.
	policy := args[0]
	if !slices.Contains([]string{config.HostsLog, config.HostsConsent, config.HostsStrict, "clear"}, policy) {
		f.Usage()
		return 2
	}
	project := f.String("project", "", "project key (omit for the whole runner)")
	instance, ws := projectFlags(f)
	provider := f.String("provider", "", "model provider name (omit for the whole runner)")
	if !c.parsed(f, args[1:], 0) {
		return 2
	}
	if *project == "" && (*instance != "" || *ws != "") || *project != "" && *provider != "" {
		f.Usage()
		return 2
	}
	if policy == "clear" {
		policy = ""
	}
	if err := manage.SetHostPolicy(c.Paths, manage.Project{Key: *project, URL: *instance, Workspace: *ws}, *provider, policy); err != nil {
		return c.fail(err)
	}
	who := "Provider " + *provider
	if *project != "" {
		who = "Project " + *project
	}
	switch {
	case *project == "" && *provider == "":
		if policy == "" {
			fmt.Fprintf(c.Stdout, "The runner-wide host policy is not set, so it is %s (the default)\n", config.HostsConsent)
		} else {
			fmt.Fprintf(c.Stdout, "The runner-wide host policy is %s: %s\n", policy, hostPolicies[policy])
		}
	case policy == "":
		fmt.Fprintf(c.Stdout, "%s has no host policy of its own\n", who)
	default:
		fmt.Fprintf(c.Stdout, "%s's own host policy is %s\n", who, policy)
	}
	fmt.Fprintln(c.Stdout, strictestRule)
	c.reload()
	return 0
}
