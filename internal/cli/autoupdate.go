package cli

import (
	"fmt"

	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// autoUpdate turns auto-update on or off for the whole runner, or says
// which it is; on unless turned off (decision 2026-12-05-auto-update).
func (c *CLI) autoUpdate(args []string) int {
	f := c.flags("auto-update", "[on|off]")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if f.NArg() > 1 || f.NArg() == 1 && f.Arg(0) != "on" && f.Arg(0) != "off" {
		f.Usage()
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	if f.NArg() == 0 {
		state := "off: this " + name.Name + " updates only when told to, with `" + name.Name + " update`"
		if cfg.AutoUpdateOn() {
			state = "on: this " + name.Name + " installs a new release by itself when nothing runs"
		}
		fmt.Fprintln(c.Stdout, "Auto-update is "+state)
		return 0
	}
	if err := manage.SetAutoUpdate(c.Paths, f.Arg(0) == "on"); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "Auto-update is %s for this %s\n", f.Arg(0), name.Name)
	c.reload()
	return 0
}
