package daemon

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// autoEvery is how often the automatic update looks whether it may run,
// autoClock its clock, inFlight whether a project's loop has work in flight
// and updateLimit how long an update may take, with the download of every
// tool and the default image on a slow line; variables so tests fake them.
var (
	autoEvery   = time.Minute
	autoClock   = time.Now
	inFlight    = (*run.Project).InFlight
	updateLimit = 2 * time.Hour
)

// autoWait is how long the automatic update waits for a moment without
// runs; then it installs anyway and drains, as the Update button does
// (Willem, CLR-368, answer 3B).
const autoWait = 24 * time.Hour

// startUpdate starts installing the latest release, to when it is known,
// unless an update runs already: the page's button and the automatic update
// share one (decision 2026-12-05-auto-update).
func (d *daemon) startUpdate(to string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.update == "running" {
		return false
	}
	d.update = "running"
	go d.runUpdate(to, webExec, updateLimit)
	return true
}

// runUpdate installs the latest release and, when it is new, has the daemon
// restart with it once its runs have finished. It fails after limit, so that
// one that hangs does not hold back the next. The outcome goes to the log
// and to d.update, which stays "running" after a restart is asked for, until
// the new binary runs.
func (d *daemon) runUpdate(to string, x workspace.Exec, limit time.Duration) {
	from := d.o.Version
	d.log.Info("update started", "from", from, "to", cmp.Or(to, "the latest release"))
	exe, err := manage.Exe()
	v := ""
	if err == nil {
		// shortcut: not cancelled when the daemon stops; the process ends it, the install script may run on to its end.
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		v, err = manage.Update(ctx, x, exe, from)
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("not finished after %s: %w", limit, err) // the command's own error is only "signal: killed"
		}
	}
	state := ""
	switch {
	case err != nil:
		d.log.Error("update failed", "from", from, "err", err)
		state = "failed: " + err.Error()
	case v == from:
		d.log.Info("update: already at the latest release", "version", v)
	default:
		d.log.Info("updated; restarting with the new binary once the runs have finished", "from", from, "to", v)
		state = "running"
	}
	d.mu.Lock()
	d.update = state
	d.mu.Unlock()
	if state == "running" {
		d.restart()
	}
}

// autoUpdateOn is the config's setting; before the first config is
// applied, absent is on.
func (d *daemon) autoUpdateOn() bool {
	cfg := d.shown.Load()
	return cfg == nil || cfg.AutoUpdateOn()
}

// reportUpdate is the poll report's update: the setting, the last release
// check's result, nulls before the first, and whether it drains for an update.
func (d *daemon) reportUpdate() cinderline.ReportUpdate {
	u := cinderline.ReportUpdate{AutoUpdate: d.autoUpdateOn(), Restarting: d.updating.Load()}
	if rel := d.releases.Latest(); rel != nil {
		u.LatestVersion, u.PublishedAt = &rel.Latest, &rel.Published
	}
	return u
}

// autoUpdate installs a newer release by itself, while the config has
// auto-update on, once no project has anything in flight, or after autoWait
// anyway, until ctx is done or the daemon drains (decision
// 2026-12-05-auto-update). An update that failed or brought no new version
// is tried again at the next release check.
func (d *daemon) autoUpdate(ctx context.Context, drain <-chan struct{}) {
	var since time.Time         // when this process first saw it is behind
	var tried *localapi.Release // the check whose release was tried; each check gives a new one
	waiting, forced := false, false
	tick := time.NewTicker(autoEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-drain:
			return
		case <-tick.C:
		}
		rel, cfg := d.releases.Latest(), d.shown.Load()
		if rel == nil || !rel.Behind || rel == tried || cfg == nil || !cfg.AutoUpdateOn() {
			continue
		}
		if since.IsZero() {
			since = autoClock()
		}
		late := autoClock().Sub(since) >= autoWait
		if !late && d.busy() {
			if !waiting {
				d.log.Info("update waits for the runs in flight", "from", d.o.Version, "to", rel.Latest)
				waiting = true
			}
			continue
		}
		if late && !forced {
			d.log.Info("update forced after 24 hours of runs in flight; they finish before the restart", "from", d.o.Version, "to", rel.Latest)
			forced = true
		}
		if d.startUpdate(rel.Latest) {
			tried = rel
		}
	}
}

// busy says whether any project's loop has work in flight, also one that
// drains after a reload.
func (d *daemon) busy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.slots {
		if inFlight(s.proj) {
			return true
		}
	}
	return false
}
