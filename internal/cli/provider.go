package cli

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// providerFlags parses a provider command, which has no --project: a
// provider is the runner's, for every project (decision 2026-11-17-local-model-providers).
// A non-nil free, maxAgents and lookahead get the command's --free,
// --max-agents and --lookahead flags.
func (c *CLI) providerFlags(cmd, usage string, args []string, nargs int, free *bool, maxAgents, lookahead *int) (*config.Config, []string, int) {
	f := c.flags(cmd, usage)
	if free != nil {
		f.BoolVar(free, "free", false, freeHelp)
	}
	if maxAgents != nil {
		f.IntVar(maxAgents, "max-agents", 0, maxAgentsHelp)
	}
	if lookahead != nil {
		f.IntVar(lookahead, "lookahead", 0, lookaheadHelp)
	}
	if !c.parsed(f, args, nargs) {
		return nil, nil, 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return nil, nil, c.fail(err)
	}
	return cfg, f.Args(), 0
}

// freeHelp is the help of --free (decision 2026-11-19-free-model-providers).
const freeHelp = "the provider's models cost nothing per token, such as a model on your own machine; Cinderline then prices them at $0"

// maxAgentsHelp is the help of --max-agents (CLR-243).
const maxAgentsHelp = "the most agent turns on the provider at once, over every project of this runner; a turn past it waits for one to end; 0 is no limit"

// lookaheadHelp is the help of --lookahead (CLR-253).
const lookaheadHelp = "how many runs past --max-agents may be in play on the provider, waiting at their turns; 0, the default, starts a run only when a place is free, for a server that keeps one conversation cached"

// agentLimit says what a provider's max_agents allows, after "has".
func agentLimit(n int) string {
	switch n {
	case 0:
		return "no agent limit"
	case 1:
		return "at most 1 agent at once"
	}
	return fmt.Sprintf("at most %d agents at once", n)
}

// providerIndex is the index of the runner's provider n, or an error.
func providerIndex(cfg *config.Config, n string) (int, error) {
	j := slices.IndexFunc(cfg.Providers, func(q config.Provider) bool { return q.Name == n })
	if j < 0 {
		return j, fmt.Errorf("this runner has no provider %s; list them with list-providers", n)
	}
	return j, nil
}

// addProvider adds a model provider for every project's OpenCode agents
// and asks for its optional key.
func (c *CLI) addProvider(args []string) int {
	var free bool
	var maxAgents, lookahead int
	cfg, rest, code := c.providerFlags("add-provider", "[--free] [--max-agents N] [--lookahead N] NAME URL", args, 2, &free, &maxAgents, &lookahead)
	if code != 0 {
		return code
	}
	pr := config.Provider{Name: rest[0], BaseURL: rest[1], Free: free, MaxAgents: maxAgents, Lookahead: lookahead}
	if err := manage.CheckProvider(cfg, pr); err != nil {
		return c.fail(err)
	}
	key, err := c.secretAsk("API key for " + pr.Name + " [empty for none]: ")
	if err != nil {
		return c.fail(err)
	}
	store, err := manage.AddProvider(c.Paths, c.Secrets, pr, key)
	if err != nil {
		return c.fail(err)
	}
	if key != "" {
		fmt.Fprintf(c.Stdout, "Stored the key of %s in %s\n", pr.Name, c.storeName(store))
	}
	fmt.Fprintf(c.Stdout, "Added %s at %s; OpenCode agents of every project use it as %s/<model id>\n", pr.Name, pr.BaseURL, pr.Name)
	c.reload()
	return 0
}

// listProviders prints the runner's providers, one per line, and whether
// each has a key, never the key.
func (c *CLI) listProviders(args []string) int {
	cfg, _, code := c.providerFlags("list-providers", "", args, 0, nil, nil, nil)
	if code != 0 {
		return code
	}
	for _, pr := range cfg.Providers {
		for _, s := range pr.Servers() { // a line per server (decision 2026-12-16-provider-servers)
			key := "key set"
			if _, _, err := c.Secrets.Get(secrets.Runner, secrets.ServerKey(pr, s.BaseURL)); errors.Is(err, secrets.ErrNotFound) {
				key = "no key"
			} else if err != nil {
				return c.fail(err)
			}
			if pr.Free {
				key += "\tfree"
			}
			switch s.MaxAgents {
			case 0:
			case 1:
				key += "\tmax 1 agent"
			default:
				key += fmt.Sprintf("\tmax %d agents", s.MaxAgents)
			}
			if s.Lookahead > 0 {
				key += fmt.Sprintf("\tlookahead %d", s.Lookahead)
			}
			fmt.Fprintf(c.Stdout, "%s\t%s\t%s\n", pr.Name, s.BaseURL, key)
		}
	}
	return 0
}

// addServer adds a server to a provider and asks for its optional key
// (decision 2026-12-16-provider-servers).
func (c *CLI) addServer(args []string) int {
	var s config.Server
	_, rest, code := c.providerFlags("add-server", addServerUsage, args, 2, nil, &s.MaxAgents, &s.Lookahead)
	if code != 0 {
		return code
	}
	n := rest[0]
	s.BaseURL = rest[1]
	key, err := c.secretAsk("API key for " + n + " at " + s.BaseURL + " [empty for none]: ")
	if err != nil {
		return c.fail(err)
	}
	store, err := manage.AddServer(c.Paths, c.Secrets, n, s, key)
	if err != nil {
		return c.fail(err)
	}
	if key != "" {
		fmt.Fprintf(c.Stdout, "Stored the key of %s at %s in %s\n", n, s.BaseURL, c.storeName(store))
	}
	fmt.Fprintf(c.Stdout, "Added the server %s to %s; each run on %s takes one of its servers and keeps it\n", s.BaseURL, n, n)
	c.reload()
	return 0
}

// addServerUsage is add-server's arguments.
const addServerUsage = "[--max-agents N] [--lookahead N] NAME URL"

// setServerUsage is set-server's arguments.
const setServerUsage = "NAME URL [--max-agents N] [--lookahead N]"

// setServer sets the agent limit and lookahead of a provider's server; its
// key stays.
func (c *CLI) setServer(args []string) int {
	// NAME and URL come before the flags, as set-provider's NAME does.
	f := c.flags("set-server", setServerUsage)
	maxAgents := f.Int("max-agents", 0, maxAgentsHelp)
	lookahead := f.Int("lookahead", 0, lookaheadHelp)
	if len(args) < 2 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		f.Usage()
		return 2
	}
	if !c.parsed(f, args[2:], 0) {
		return 2
	}
	var ma, la *int
	f.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "max-agents":
			ma = maxAgents
		case "lookahead":
			la = lookahead
		}
	})
	if ma == nil && la == nil {
		f.Usage()
		return 2
	}
	n, url := args[0], args[1]
	changed, err := manage.SetServer(c.Paths, n, url, ma, la)
	if err != nil {
		return c.fail(err)
	}
	if !changed {
		fmt.Fprintf(c.Stdout, "%s at %s is already so\n", n, url)
		return 0
	}
	if ma != nil {
		fmt.Fprintf(c.Stdout, "%s at %s now has %s\n", n, url, agentLimit(*ma))
	}
	if la != nil {
		fmt.Fprintf(c.Stdout, "%s at %s now has a lookahead of %d\n", n, url, *la)
	}
	c.reload()
	return 0
}

// removeServer removes a server of a provider and its key; the provider's
// last server goes only with remove-provider.
func (c *CLI) removeServer(args []string) int {
	_, rest, code := c.providerFlags("remove-server", "NAME URL", args, 2, nil, nil, nil)
	if code != 0 {
		return code
	}
	if err := manage.RemoveServer(c.Paths, c.Secrets, rest[0], rest[1]); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "Removed the server %s of %s\n", rest[1], rest[0])
	c.reload()
	return 0
}

// setProviderUsage is set-provider's arguments.
const setProviderUsage = "NAME [--free=true|false] [--max-agents N] [--lookahead N]"

// setProvider marks a provider free or not and sets its agent limit and
// lookahead; its key stays.
func (c *CLI) setProvider(args []string) int {
	// NAME comes before the flags, as key's NAME does: flag parsing stops at it.
	f := c.flags("set-provider", setProviderUsage)
	free := f.Bool("free", false, freeHelp)
	maxAgents := f.Int("max-agents", 0, maxAgentsHelp)
	lookahead := f.Int("lookahead", 0, lookaheadHelp)
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		f.Usage()
		return 2
	}
	if !c.parsed(f, args[1:], 0) {
		return 2
	}
	set := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if len(set) == 0 {
		f.Usage()
		return 2
	}
	var fr *bool
	var ma, la *int
	if set["free"] {
		fr = free
	}
	if set["max-agents"] {
		ma = maxAgents
	}
	if set["lookahead"] {
		la = lookahead
	}
	changed, err := manage.SetProvider(c.Paths, args[0], fr, ma, la)
	if err != nil {
		return c.fail(err)
	}
	n, state := args[0], "not free"
	if *free {
		state = "free"
	}
	if !changed {
		// No reload: it would drain the runs in flight for nothing.
		if set["free"] {
			fmt.Fprintf(c.Stdout, "%s is already %s\n", n, state)
		}
		if set["max-agents"] {
			fmt.Fprintf(c.Stdout, "%s already has %s\n", n, agentLimit(*maxAgents))
		}
		if set["lookahead"] {
			fmt.Fprintf(c.Stdout, "%s already has a lookahead of %d\n", n, *lookahead)
		}
		return 0
	}
	if set["free"] {
		fmt.Fprintf(c.Stdout, "Marked %s %s\n", n, state)
	}
	if set["max-agents"] {
		fmt.Fprintf(c.Stdout, "%s now has %s\n", n, agentLimit(*maxAgents))
	}
	if set["lookahead"] {
		fmt.Fprintf(c.Stdout, "%s now has a lookahead of %d\n", n, *lookahead)
	}
	c.reload()
	return 0
}

// removeProvider removes a provider and its key.
func (c *CLI) removeProvider(args []string) int {
	_, rest, code := c.providerFlags("remove-provider", "NAME", args, 1, nil, nil, nil)
	if code != 0 {
		return code
	}
	if err := manage.RemoveProvider(c.Paths, c.Secrets, rest[0]); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "Removed %s\n", rest[0])
	c.reload()
	return 0
}
