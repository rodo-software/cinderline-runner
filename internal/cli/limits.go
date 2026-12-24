package cli

import (
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/run"
)

const limitsUsage = "[5h|week N|off]"

// claudeLimits and codexLimits are limits of Claude's (CLR-362) and of
// Codex's ChatGPT sign-ins (decision 2026-12-08-codex-usage-limits).
func (c *CLI) claudeLimits(args []string) int { return c.limits("claude", "Claude", args) }
func (c *CLI) codexLimits(args []string) int  { return c.limits("codex", "Codex", args) }

// limits shows the runner-wide subscription limits of client, or sets or
// clears one, through manage as the page does, and reloads a running runner,
// which takes them at once. It also says which sign-ins are held at the
// subscription's own limit, or for which models (decision
// 2026-12-24-limit-hold).
func (c *CLI) limits(client, label string, args []string) int {
	f := c.flags(client+"-limits", limitsUsage)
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
	setFiveHour, setWeek := cfg.Limits(client)
	fiveHour, week := orNil(*setFiveHour), orNil(*setWeek)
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
		if err := manage.SetLimits(c.Paths, client, fiveHour, week); err != nil {
			return c.fail(err)
		}
		defer c.reload()
	}
	fmt.Fprintf(c.Stdout, "No new %s runs at %s of the 5-hour window and %s of the weekly window of a subscription\n", label, percent(fiveHour), percent(week))
	_, _, seen := run.NewSubscription(c.Paths.State, client, slog.New(slog.DiscardHandler)).Status()
	for _, s := range seen {
		who := "The sign-in of project " + s.Label
		if s.Label == "runner" {
			who = "The runner's sign-in"
		}
		for _, h := range s.AtLimit(time.Now()) {
			fmt.Fprintf(c.Stdout, "%s is held at its %s limit: no new %s runs on it until %s\n", who, map[string]string{"five_hour": "5-hour", "seven_day": "weekly"}[h.Name], label, when(h.ResetsAt))
		}
		for _, m := range s.HeldModels(time.Now()) {
			fmt.Fprintf(c.Stdout, "%s is held at the weekly limit of %s: no new runs on that model until %s\n", who, m, when(s.ModelHolds[m].ResetsAt))
		}
	}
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
