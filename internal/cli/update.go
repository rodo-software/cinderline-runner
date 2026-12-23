package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// update installs the latest release and refreshes the tools (manage.Update),
// and restarts a running runner once its runs have finished. It also finishes
// an earlier update that failed between the two.
func (c *CLI) update(args []string) int {
	f := c.flags("update", "[--refresh]")
	refresh := f.Bool("refresh", false, "only refresh the tools volume and default image; update runs the new binary with it")
	if !c.parsed(f, args, 0) {
		return 2
	}
	if c.pathsErr != nil {
		return c.fail(c.pathsErr)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *refresh {
		if _, _, err := c.agentImage(ctx, ""); err != nil {
			return c.fail(err)
		}
		fmt.Fprintln(c.Stdout, "Refreshed the tools volume and the default image")
		return 0
	}

	exe := c.exe
	if exe == "" {
		var err error
		if exe, err = manage.Exe(); err != nil {
			return c.fail(err)
		}
	}
	newVersion, err := manage.Update(ctx, c.exec, exe, c.Version)
	if err != nil {
		return c.fail(err)
	}
	from := c.Version
	if newVersion == from {
		// An earlier update may have replaced the binary and then failed its
		// refresh: the daemon still runs the old version (CLR-563).
		st, err := c.daemon().Status(ctx)
		if err != nil && !errors.Is(err, localapi.ErrNotRunning) {
			return c.fail(fmt.Errorf("asking the running %s its version: %w", name.Name, err))
		}
		if err != nil || st.Version == newVersion {
			fmt.Fprintf(c.Stdout, "Already at %s\n", newVersion)
			return 0
		}
		if st.Update == "running" {
			// It restarts in place, keeping its PID, so a wait for its exit would never end.
			fmt.Fprintf(c.Stdout, "The running %s is already updating from %s and restarts itself once its runs have finished\n", name.Name, st.Version)
			return 0
		}
		from = st.Version
		if _, err := c.exec(ctx, nil, exe, "update", "--refresh"); err != nil {
			return c.fail(fmt.Errorf("update --refresh: %w", err))
		}
	}
	fmt.Fprintf(c.Stdout, "Updated %s from %s to %s\n", name.Name, from, newVersion)

	err = c.drainAndWait(ctx, true)
	if errors.Is(err, localapi.ErrNotRunning) {
		return 0 // a runner someone stopped stays stopped
	}
	if err != nil {
		return c.fail(fmt.Errorf("the drain failed: %w", err))
	}
	start := c.startService
	if start == nil {
		start = startService
	}
	installed, err := start(exe)
	if err != nil {
		return c.fail(fmt.Errorf("starting the service failed: %w", err))
	}
	if installed {
		fmt.Fprintf(c.Stdout, "Started the %s service with %s\n", name.Name, newVersion)
	} else {
		fmt.Fprintf(c.Stdout, "The running %s finished its runs and stopped; start it again with `%s run`\n", name.Name, name.Name)
	}
	return 0
}
