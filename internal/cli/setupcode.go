package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

const setupCodeUsage = "1|24|close"

// setupTimeout bounds the closing request, best effort.
const setupTimeout = 10 * time.Second

// setupCode makes a setup code valid 1 or 24 hours, asking the app's
// address, or with close ends the setup window at once (decision
// 2026-12-21-setup-window). The code is printed once, and is never an
// argument.
func (c *CLI) setupCode(args []string) int {
	f := c.flags("setup-code", setupCodeUsage)
	if !c.parsed(f, args, 1) {
		return 2
	}
	if f.Arg(0) == "close" {
		return c.closeSetupCode()
	}
	hours, err := strconv.Atoi(f.Arg(0))
	if err != nil || manage.CheckSetupHours(hours) != nil {
		fmt.Fprintf(c.Stderr, "error: %q: a setup code is valid 1 or 24 hours\n", f.Arg(0))
		f.Usage()
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	now := time.Now()
	if old, ok, err := manage.StoredSetupCode(c.Secrets, now); err != nil {
		return c.fail(err)
	} else if ok {
		fmt.Fprintf(c.Stdout, "A setup code for %s is open until %s; a new one ends it.\n", old.URL, when(old.ExpiresAt))
	}
	offer := ""
	if len(cfg.Projects) > 0 {
		offer = cfg.Projects[0].URL
	}
	ask := c.lineAsk()
	var url string
	for url == "" {
		prompt := "URL of the Cinderline instance: "
		if offer != "" {
			prompt = "URL of the Cinderline instance [Enter for " + offer + "]: "
		}
		v, err := ask(prompt)
		if err != nil {
			return c.fail(err)
		}
		if v == "" {
			v = offer
		}
		if url, err = manage.CheckInstanceURL(v); err != nil {
			fmt.Fprintf(c.Stdout, "%v.\n", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	sc, err := manage.MakeSetupCode(ctx, c.Secrets, c.Version, url, hours, time.Now())
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "\nSetup code, shown only this once:\n\n  %s\n\n", sc.Code)
	fmt.Fprintf(c.Stdout, "It ends at %s. Until then Cinderline at %s may add a project to this runner.\n", when(sc.ExpiresAt), sc.URL)
	fmt.Fprintf(c.Stdout, "Enter it in Cinderline → Runners → \"Enter a setup code\". Close it sooner with `%s setup-code close`.\n", name.Name)
	if _, err := (localapi.Client{Socket: c.Paths.Socket}).Status(context.Background()); errors.Is(err, localapi.ErrNotRunning) {
		fmt.Fprintf(c.Stdout, "The runner is not running, so nothing asks Cinderline with this code until it runs: start it with `%s run` or `%s service install`.\n", name.Name, name.Name)
	}
	return 0
}

// closeSetupCode ends the setup window at once.
func (c *CLI) closeSetupCode() int {
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	sc, notTold, err := manage.CloseSetupCode(ctx, c.Secrets, c.Version, time.Now())
	if err != nil {
		return c.fail(err)
	}
	if sc.Code == "" {
		fmt.Fprintln(c.Stdout, "No setup code is open.")
		return 0
	}
	fmt.Fprintf(c.Stdout, "Closed the setup window for %s; this runner no longer asks with its code.\n", sc.URL)
	if notTold != nil {
		fmt.Fprintf(c.Stdout, "Cinderline could not be told (%s): it shows the window until %s or until an admin closes it there, and nothing comes through it.\n", redact.String(notTold.Error()), when(sc.ExpiresAt))
	}
	return 0
}

// when is t as status shows times, in the machine's zone.
func when(t time.Time) string { return t.Local().Format(time.DateTime) }

// setupLine is status's line for the setup window w.
func setupLine(w *localapi.SetupWindow) string {
	switch {
	case w.Unknown:
		return fmt.Sprintf("Setup window: Cinderline at %s does not know setup codes; the runner keeps asking until %s, as an update may bring them", w.URL, when(w.Until))
	case w.State == "open":
		return fmt.Sprintf("Setup window: open for workspace %s at %s until %s; it may add a project to this runner", w.Workspace, w.URL, when(w.Until))
	}
	return fmt.Sprintf("Setup window: waiting for its code to be entered at %s, until %s", w.URL, when(w.Until))
}
