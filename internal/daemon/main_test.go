package daemon

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/loopback"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// TestMain keeps the package's tests off the network (CLR-202), gives
// the memory budget a Docker of 16 GiB, as without one no slot is offered,
// and has the clients' sign-in checks find none, so a project's clients
// are built whether this machine has Docker or not (a project with unbuilt
// clients is built again once Docker is fine).
func TestMain(m *testing.M) {
	dockerMemory = func(context.Context) (int64, error) { return 16 << 30, nil }
	projectExec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if slices.Contains(argv, "test") && slices.Contains(argv, "-s") {
			return "", exitOne{}
		}
		return workspace.RunCommand(ctx, env, argv...)
	}
	os.Exit(loopback.Run(m))
}

// exitOne is a command that exited with 1.
type exitOne struct{}

func (exitOne) Error() string { return "exit status 1" }
func (exitOne) ExitCode() int { return 1 }
