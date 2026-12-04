package cli

import (
	"fmt"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/web"
)

// debugMCP prints the command that adds the daemon's debug MCP server to
// Claude Code, with the server's token, which it makes when there is none:
// until then the server refuses every request (decision 2026-12-04-debug-mcp).
func (c *CLI) debugMCP(args []string) int {
	f := c.flags("debug-mcp", "[--new-token]")
	newToken := f.Bool("new-token", false, "replace the server's token first")
	if !c.parsed(f, args, 0) {
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	if !cfg.WebOn() {
		return c.fail(fmt.Errorf("the debug MCP server is served with the web page, which is off; turn it on with `%s web on`", name.Name))
	}
	if *newToken {
		if err := web.NewDebugToken(c.Paths.State); err != nil {
			return c.fail(fmt.Errorf("replace the debug token: %w", err))
		}
	}
	tok, err := web.DebugToken(c.Paths.State)
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stderr, "The token is a password to what this %s's runs printed. Add the server to Claude Code with:\n", name.Name)
	fmt.Fprintf(c.Stdout, "claude mcp add --transport http %s-debug http://%s/mcp --header \"Authorization: Bearer %s\"\n", name.Name, cfg.WebAddr(), tok)
	return 0
}
