package cli

import (
	"fmt"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/manage"
)

const forgeUsage = "show|set KIND|clear " + projectUsage

// forgeCmd shows, sets or clears the forge of one project, its forge in
// config.json, and reloads a running runner after a change (decision
// 2026-12-08-runner-owns-repository).
func (c *CLI) forgeCmd(args []string) int {
	// The kind comes before the flags, as memory's size does: flag parsing stops at it.
	nargs := 0
	if len(args) > 0 && args[0] == "set" {
		nargs = 1
	}
	if len(args) < 1+nargs || nargs == 0 && args[0] != "show" && args[0] != "clear" || nargs == 1 && strings.HasPrefix(args[1], "-") {
		c.flags("forge", forgeUsage).Usage()
		return 2
	}
	verb := args[0]
	cfg, i, _, code := c.repoFlags("forge", forgeUsage, args[1+nargs:], 0)
	if code != 0 {
		return code
	}
	p := &cfg.Projects[i]
	if !p.HasRepository() {
		return c.fail(fmt.Errorf("%s has no repository, so no forge", p.Key))
	}
	switch verb {
	case "show":
		if p.Forge != "" {
			fmt.Fprintf(c.Stdout, "%s is on %s\n", p.Key, p.Forge)
			return 0
		}
		kind, _ := forge.Kind("", p.Repository) // config.Load checked the repository
		fmt.Fprintf(c.Stdout, "%s is on %s, told from the repository's host\n", p.Key, kind)
		return 0
	case "set":
		p.Forge = strings.ToLower(args[1])
	default:
		if p.Forge == "" {
			fmt.Fprintf(c.Stdout, "Project %s has no forge setting; nothing changed\n", p.Key)
			return 0
		}
		p.Forge = ""
	}
	if err := manage.SetForge(c.Paths, manage.Project{Key: p.Key, URL: p.URL, Workspace: p.Workspace}, p.Forge); err != nil {
		return c.fail(err)
	}
	if p.Forge == "" {
		kind, _ := forge.Kind("", p.Repository)
		fmt.Fprintf(c.Stdout, "%s is on %s, told from the repository's host, from its next run\n", p.Key, kind)
	} else {
		fmt.Fprintf(c.Stdout, "%s is on %s from its next run\n", p.Key, p.Forge)
	}
	c.reload()
	return 0
}
