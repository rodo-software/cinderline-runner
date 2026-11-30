package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

var (
	versionArgv = "docker version --format {{.Server.Version}}"
	dfArgv      = "docker run --rm --network none --entrypoint df " + workspace.GitImage + " -Pk /"
)

// dfOut is df -Pk output with avail KiB available.
func dfOut(avail int) string {
	return fmt.Sprintf("Filesystem     1024-blocks      Used Available Capacity Mounted on\noverlay          61202244  20414012  %d      36%% /\n", avail)
}

var errNotFound = fmt.Errorf("docker version: %w", &exec.Error{Name: "docker", Err: exec.ErrNotFound})
var errNoDaemon = errors.New("docker version: exit status 1\nCannot connect to the Docker daemon at unix:///var/run/docker.sock")

// scriptedDocker answers versionArgv with versionErrs in turn (nil once they run out)
// and dfArgv with df; it records every call.
type scriptedDocker struct {
	calls       []string
	versionErrs []error
	version     string // "" means 27.3.1
	df          string
}

func (s *scriptedDocker) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	a := strings.Join(argv, " ")
	s.calls = append(s.calls, a)
	switch a {
	case versionArgv:
		if len(s.versionErrs) > 0 {
			err := s.versionErrs[0]
			s.versionErrs = s.versionErrs[1:]
			if err != nil {
				return "", err
			}
		}
		if s.version != "" {
			return s.version + "\n", nil
		}
		return "27.3.1\n", nil
	case dfArgv:
		return s.df, nil
	}
	return "", fmt.Errorf("unexpected docker call: %s", a)
}

// healthyDocker is a docker with its daemon up and 40 GB free.
func healthyDocker(ctx context.Context, env []string, argv ...string) (string, error) {
	return (&scriptedDocker{df: dfOut(40 << 20)}).exec(ctx, env, argv...)
}

func TestAddChecksDockerFirst(t *testing.T) {
	c, out, errb := newCLI(t, "")
	c.exec = (&scriptedDocker{versionErrs: []error{errNotFound}}).exec
	if code := c.Run([]string{"add"}); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "not on PATH") || strings.Contains(out.String(), "URL of the") {
		t.Fatalf("stdout %q stderr %q: want the docker message before any question", out.String(), errb.String())
	}
}

func TestAddFailsOnDaemonWithoutWaiting(t *testing.T) {
	c, _, errb := newCLI(t, "")
	c.exec = func(context.Context, []string, ...string) (string, error) { return "", errNoDaemon }
	if code := c.Run([]string{"add"}); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "not running: start it") {
		t.Fatalf("stderr %q, want what to do about a Docker that is not running", errb.String())
	}
}

// Decision 2026-11-30-runner-starts-without-docker: run serves without a
// docker command, its status saying Docker is not installed, and status
// prints that sentence.
func TestRunServesWithoutDocker(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	saveConfig(t, c)
	c.exec = (&scriptedDocker{versionErrs: []error{errNotFound}}).exec
	ran := make(chan int, 1)
	go func() { ran <- c.Run([]string{"run"}) }()
	sc := localapi.Client{Socket: c.Paths.Socket}
	waitFor(t, "Docker's state", func() bool {
		s, err := sc.Status(context.Background())
		return err == nil && s.Docker != nil && s.Docker.State == environment.DockerNotInstalled
	})
	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), "Docker is not installed, or not on PATH") {
		t.Errorf("status: code %d, stdout %q; want the sentence for a missing Docker", code, out.String())
	}
	if code := c.Run([]string{"stop"}); code != 0 {
		t.Fatalf("stop: code %d, stderr %q", code, errb.String())
	}
	if code := <-ran; code != 0 {
		t.Fatalf("run: code %d, stderr %q", code, errb.String())
	}
}
