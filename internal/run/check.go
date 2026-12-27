package run

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// runCheck runs check in dir, with the agent's clone mounts (isolated: an
// isolated clone's) and in the run's environment, compose, but without its client state, tools or credentials,
// limited to maxMinutes; it reaches the project's hosts and allow, or with
// open any public host (the log host policy), gets env (changeFacts), hands
// each line it prints to onLine and calls onStart as its container starts.
// failed is why a check that ran failed, with the tail of its output; err
// is a stop or a check that could not run.
func (p *Project) runCheck(ctx context.Context, dir string, isolated bool, compose *environment.Compose, check string, maxMinutes int, allow []string, open bool, env []string, onLine func(line string), onStart func()) (failed error, tail string, err error) {
	mounts, err := workspace.CloneMounts(p.Config.ID(), dir, isolated)
	if err != nil {
		return nil, "", notRun(err)
	}
	out, err := p.Env.Run(ctx, environment.Spec{
		Issue:     path.Base(dir),
		Dir:       dir,
		Mounts:    mounts,
		Compose:   compose,
		Env:       env,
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

// The check's two variables (decision 2026-12-27-check-change-facts).
var (
	baseCommitVar   = strings.ToUpper(name.Name) + "_BASE_COMMIT"
	changedFilesVar = strings.ToUpper(name.Name) + "_CHANGED_FILES"
)

// maxChangedFiles is the most bytes changedFilesVar holds. Docker's command
// carries it in its environment, where Windows allows 32,767 characters for
// a variable; Linux allows 128 KiB, in the container too.
const maxChangedFiles = 32_000

// changeFacts is what the clone at dir changed since base, as the check's
// environment: the merge base's hash and the paths, one per line. A fact that
// cannot be given whole and exactly is logged and left out, never empty or
// cut: a script reads an empty list as "nothing changed". It never fails the
// check.
func (p *Project) changeFacts(ctx context.Context, dir, base string) []string {
	log := p.Log.With("project", p.Config.Key, "issue", path.Base(dir))
	from, files, err := p.Workspace.ChangedFiles(ctx, dir, base)
	if err != nil {
		log.Warn("the check is not told all of what changed", "base", base, "err", err)
	}
	if from == "" {
		return nil
	}
	env := []string{baseCommitVar + "=" + from}
	list := strings.Join(files, "\n")
	switch {
	case err != nil:
	case len(list) > maxChangedFiles:
		log.Info("the check gets no list of changed files: it is too long", "files", len(files), "bytes", len(list))
	// Docker would replace bytes that are not UTF-8, so the path would be another.
	case !utf8.ValidString(list) || slices.ContainsFunc(files, func(f string) bool { return strings.Contains(f, "\n") }):
		log.Info("the check gets no list of changed files: a path has a newline or is not UTF-8")
	default:
		env = append(env, changedFilesVar+"="+list)
	}
	return env
}

// notRun is the error of a check that could not run because of err.
func notRun(err error) error {
	return text.Wrap(fmt.Errorf("the check could not run: %w", err), "check_not_run", text.Values{"error": err.Error()})
}
