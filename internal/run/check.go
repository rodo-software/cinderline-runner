package run

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// runCheck runs check in dir, with the agent's clone mounts (isolated: an
// isolated clone's) and in the run's environment, compose, but without its client state, tools or credentials,
// limited to maxMinutes; it reaches the project's hosts and allow, or with
// open any public host (the log host policy), hands
// each line it prints to onLine and calls onStart as its container starts.
// failed is why a check that ran failed, with the tail of its output; err
// is a stop or a check that could not run.
func (p *Project) runCheck(ctx context.Context, dir string, isolated bool, compose *environment.Compose, check string, maxMinutes int, allow []string, open bool, onLine func(line string), onStart func()) (failed error, tail string, err error) {
	mounts, err := workspace.CloneMounts(p.Config.ID(), dir, isolated)
	if err != nil {
		return nil, "", notRun(err)
	}
	out, err := p.Env.Run(ctx, environment.Spec{
		Issue:     path.Base(dir),
		Dir:       dir,
		Mounts:    mounts,
		Compose:   compose,
		Cmd:       []string{"sh", "-c", check},
		Timeout:   time.Duration(maxMinutes) * time.Minute,
		AppAllow:  allow,
		OpenHosts: open,
		OnLine:    onLine,
		OnStart:   onStart,
	})
	var exit interface{ ExitCode() int }
	switch {
	case err == nil:
		return nil, "", nil
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case !errors.As(err, &exit) && !errors.Is(err, environment.ErrTimeout) && !errors.As(err, new(*environment.OutOfMemoryError)):
		return nil, "", notRun(err)
	}
	return err, environment.Tail(out), nil
}

// notRun is the error of a check that could not run because of err.
func notRun(err error) error {
	return text.Wrap(fmt.Errorf("the check could not run: %w", err), "check_not_run", text.Values{"error": err.Error()})
}
