package cli

import (
	"fmt"
	"strconv"

	"github.com/rodo-software/cinderline-runner/internal/manage"
)

const claudeLimitsUsage = "[5h|week N|off]"

// claudeLimits shows the runner-wide Claude subscription limits, or sets or
// clears one, through manage as the page does, and reloads a running runner,
// which takes them at once (CLR-362).
func (c *CLI) claudeLimits(args []string) int {
	f := c.flags("claude-limits", claudeLimitsUsage)
	if err := f.Parse(args); err != nil {
		return 2
	}
	if n := f.NArg(); n != 0 && (n != 2 || f.Arg(0) != "5h" && f.Arg(0) != "week") {
		f.Usage()
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	fiveHour, week := orNil(cfg.ClaudeFiveHourLimit), orNil(cfg.ClaudeWeekLimit)
	if f.NArg() == 2 {
		value := &fiveHour
		if f.Arg(0) == "week" {
			value = &week
		}
		*value = nil
		if f.Arg(1) != "off" {
			n, err := strconv.Atoi(f.Arg(1))
			if err != nil {
				return c.fail(fmt.Errorf("%s limit %q must be 1 to 100, or off", f.Arg(0), f.Arg(1)))
			}
			*value = &n // manage refuses one outside 1 to 100
		}
		if err := manage.SetClaudeLimits(c.Paths, fiveHour, week); err != nil {
			return c.fail(err)
		}
		defer c.reload()
	}
	fmt.Fprintf(c.Stdout, "No new Claude runs at %s of the 5-hour window and %s of the weekly window of a subscription\n", percent(fiveHour), percent(week))
	return 0
}

// orNil is n, or nil for 0: no limit.
func orNil(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

// percent is "80%", or "no limit" for nil.
func percent(n *int) string {
	if n == nil {
		return "no limit"
	}
	return strconv.Itoa(*n) + "%"
}
