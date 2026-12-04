package environment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Docker's states, as CheckDocker finds them (decision 2026-11-30-runner-starts-without-docker).
const (
	DockerFine         = "fine"
	DockerNotInstalled = "not_installed"
	DockerNotRunning   = "not_running"
	DockerTooOld       = "too_old"
	DockerLowDisk      = "low_disk"
	DockerUnchecked    = "unchecked" // the free disk could not be measured
)

// minFree is the free disk Docker needs: 5 GiB.
const minFree = 5 << 30

// dockerDown is why a Docker that does not answer is not fine, per OS.
func dockerDown(goos string) error {
	switch goos {
	case "darwin", "windows":
		return coded("docker_desktop_not_running", nil, "Docker Desktop is not running: start it and wait until it says it is running")
	default:
		return coded("docker_daemon_not_running", nil, `The Docker daemon is not running: start it with "sudo systemctl start docker" (or "systemctl --user start docker" for rootless Docker)`)
	}
}

// coded is a sentence with its code and values (decision 2026-12-01-runner-text-codes).
func coded(code string, values text.Values, sentence string) error {
	return text.Wrap(errors.New(sentence), code, values)
}

// engineOK reports whether Docker Engine version v is 26.0 or later:
// volume-subpath, which mounts only an issue's own clone in its agent's
// container (CLR-207, decision 2026-11-19-docker-26), needs 26.0, which also
// has the fix for CVE-2024-29018 (older engines answer DNS lookups from an
// --internal network through the host's resolver, a way out past the egress
// proxy). A version it cannot read is too old.
func engineOK(v string) bool {
	var major int
	n, _ := fmt.Sscanf(v, "%d.", &major)
	return n == 1 && major >= 26
}

// DockerAnswers asks Docker's engine its version: nil when it answers.
func DockerAnswers(ctx context.Context, x workspace.Exec) error {
	_, err := x(ctx, nil, "docker", "version", "--format", "{{.Server.Version}}")
	return err
}

// CheckDocker finds Docker's state: installed, answering, Engine 26.0 or
// later, and at least 5 GB free for its data. Unless the state is
// DockerFine, why's text says in plain words what is wrong and what to do,
// with its code.
func CheckDocker(ctx context.Context, x workspace.Exec) (state string, why error) {
	out, err := x(ctx, nil, "docker", "version", "--format", "{{.Server.Version}}")
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return DockerNotInstalled, coded("docker_not_installed", nil, "Docker is not installed, or not on PATH: install it from https://docs.docker.com/get-docker/")
	case err != nil:
		return DockerNotRunning, dockerDown(runtime.GOOS)
	}
	if engine := strings.TrimSpace(out); !engineOK(engine) {
		return DockerTooOld, coded("docker_too_old", text.Values{"engine": engine}, fmt.Sprintf("The Docker Engine, %s, is too old: %s needs 26.0 or later, to mount only an issue's own clone in its agent's container and to keep the agents' DNS lookups inside their network (CVE-2024-29018); update Docker Engine, or Docker Desktop to 4.29 or later", engine, name.Name))
	}

	out, err = x(ctx, nil, "docker", "run", "--rm", "--network", "none", "--entrypoint", "df", workspace.GitImage, "-Pk", "/")
	if err != nil {
		return DockerUnchecked, coded("docker_unchecked", text.Values{"error": err.Error()}, "Docker's free disk could not be measured: "+err.Error())
	}
	free, err := workspace.ParseDF(out)
	if err != nil {
		return DockerUnchecked, coded("docker_unchecked", text.Values{"error": err.Error()}, "Docker's free disk could not be measured: "+err.Error())
	}
	if free < minFree {
		gb := fmt.Sprintf("%.1f", float64(free)/(1<<30))
		return DockerLowDisk, coded("docker_low_disk", text.Values{"free": gb}, fmt.Sprintf("Only %s GB free for Docker's data, %s needs at least 5 GB: free space with \"docker system prune\" or give Docker more disk", gb, name.Name))
	}
	return DockerFine, nil
}

// StartDocker tries to start a Docker that does not answer, where the
// runner can without sudo (decision 2026-12-04-docker-watched): Docker
// Desktop, with "docker desktop start" (Docker Desktop 4.37 or later) or
// else as an app, and Linux rootless Docker. tried is false for any other
// Docker, such as Linux system Docker, Colima or OrbStack, whose sentence
// says what to run. err is what the start said.
func StartDocker(ctx context.Context, x workspace.Exec, goos string) (tried bool, err error) {
	run := func(argv ...string) error { _, err := x(ctx, nil, argv...); return err }
	desktop := []string{"docker", "desktop", "start", "--detach"} // the 10 s checks wait, not the command
	switch goos {
	case "linux":
		switch {
		case run("systemctl", "--user", "cat", "docker-desktop.service") == nil:
			return true, run(desktop...)
		case run("systemctl", "--user", "cat", "docker.service") == nil:
			return true, run("systemctl", "--user", "start", "docker")
		}
	case "darwin", "windows":
		// Colima, OrbStack and a remote Docker have contexts of their own.
		c, err := x(ctx, nil, "docker", "context", "show")
		if c = strings.TrimSpace(c); err != nil || c != "default" && !strings.HasPrefix(c, "desktop-") {
			return false, nil
		}
		if err = run(desktop...); err == nil {
			return true, nil
		}
		if goos == "darwin" { // a Docker Desktop before 4.37 has no "docker desktop"
			return true, run("open", "-g", "-a", "Docker")
		}
		exe := filepath.Join(os.Getenv("ProgramFiles"), "Docker", "Docker", "Docker Desktop.exe")
		if _, serr := os.Stat(exe); serr == nil {
			return true, run("cmd", "/c", "start", "", exe) // start returns: the app runs on, and its exe would hold the check
		}
		return true, err
	}
	return false, nil
}

// StartFailed is why a Docker the runner tried to start is not fine: it
// still does not answer. err is what the start or the check after it said.
func StartFailed(err error) error {
	msg := strings.TrimSpace(err.Error())
	return coded("docker_start_failed", text.Values{"error": msg}, "The runner tried to start Docker, and it is still not running: "+msg)
}
