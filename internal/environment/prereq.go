package environment

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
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

// dockerDown is the sentence for a Docker that does not answer, per OS.
func dockerDown(goos string) string {
	switch goos {
	case "darwin", "windows":
		return "Docker Desktop is not running: start it and wait until it says it is running"
	default:
		return `The Docker daemon is not running: start it with "sudo systemctl start docker" (or "systemctl --user start docker" for rootless Docker)`
	}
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

// CheckDocker finds Docker's state: installed, answering, Engine 26.0 or
// later, and at least 5 GB free for its data. Unless the state is
// DockerFine, sentence says in plain words what is wrong and what to do.
func CheckDocker(ctx context.Context, x workspace.Exec) (state, sentence string) {
	out, err := x(ctx, nil, "docker", "version", "--format", "{{.Server.Version}}")
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return DockerNotInstalled, "Docker is not installed, or not on PATH: install it from https://docs.docker.com/get-docker/"
	case err != nil:
		return DockerNotRunning, dockerDown(runtime.GOOS)
	}
	if engine := strings.TrimSpace(out); !engineOK(engine) {
		return DockerTooOld, fmt.Sprintf("The Docker Engine, %s, is too old: %s needs 26.0 or later, to mount only an issue's own clone in its agent's container and to keep the agents' DNS lookups inside their network (CVE-2024-29018); update Docker Engine, or Docker Desktop to 4.29 or later", engine, name.Name)
	}

	out, err = x(ctx, nil, "docker", "run", "--rm", "--network", "none", "--entrypoint", "df", workspace.GitImage, "-Pk", "/")
	if err != nil {
		return DockerUnchecked, "Docker's free disk could not be measured: " + err.Error()
	}
	free, err := workspace.ParseDF(out)
	if err != nil {
		return DockerUnchecked, "Docker's free disk could not be measured: " + err.Error()
	}
	if free < minFree {
		return DockerLowDisk, fmt.Sprintf("Only %.1f GB free for Docker's data, %s needs at least 5 GB: free space with \"docker system prune\" or give Docker more disk", float64(free)/(1<<30), name.Name)
	}
	return DockerFine, ""
}
