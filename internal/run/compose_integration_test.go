//go:build integration

package run

// CLR-400 on real Docker: what one turn writes into a compose service's
// named volume is there in the issue's next turn, though every container
// of the first is gone, and Drop removes it (decision
// 2026-12-09-compose-volumes-per-issue). The integration CI job runs it with
// -run Integration ./internal/run/.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// storeCompose has a service that appends what port 9000 receives to its
// named volume and serves the file on port 9001: state a turn's setup puts
// in a service, as a database's.
const storeCompose = `services:
  agent:
    image: busybox:1.37
  store:
    image: busybox:1.37
    command: ["sh", "-c", "touch /data/log; while true; do nc -l -p 9000 >> /data/log; done & while true; do nc -l -p 9001 < /data/log; done"]
    volumes: ["data:/data"]
volumes:
  data: {}
`

func TestIntegrationComposeVolumesOutliveTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	var logs lockedBuffer
	project := "ITV" + strconv.Itoa(os.Getpid())
	issue := project + "-1"
	env := &environment.Docker{
		Project: project,
		Exec:    workspace.RunCommand,
		Log:     slog.New(slog.NewTextHandler(&logs, nil)),
		Memory:  256 << 20,
	}
	repo := workspace.Volume(project, "repo")
	t.Cleanup(func() {
		ctx := context.WithoutCancel(ctx)
		_, rerr := workspace.RunCommand(ctx, nil, "docker", "volume", "rm", "--force", repo)
		if err := errors.Join(env.Drop(ctx, issue), env.Cleanup(ctx), rerr); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		t.Log(logs.String())
	})

	// The base branch with the compose file, in the repo volume where the
	// workspace keeps its bare repository.
	if _, err := workspace.RunCommand(ctx, nil, append(append([]string{"docker", "volume", "create"}, workspace.Labels(project, "")...), repo)...); err != nil {
		t.Fatal(err)
	}
	git := "set -e; git init -q --bare -b main " + workspace.RepoPath + "; git init -q -b main /w; cd /w; mkdir .cinderline; printf '%s' \"$COMPOSE\" > .cinderline/compose.yml; " +
		"git add .; git -c user.name=t -c user.email=t@t.invalid commit -qm compose; git push -q " + workspace.RepoPath + " main"
	if out, err := workspace.RunCommand(ctx, nil, "docker", "run", "--rm", "-e", "COMPOSE="+storeCompose, "-v", repo+":"+workspace.RepoPath, "--entrypoint", "sh", workspace.GitImage, "-c", git); err != nil {
		t.Fatalf("base branch: %v\n%s", err, out)
	}
	compose := &environment.Compose{Base: "main", File: environment.DefaultComposeFile, Service: environment.DefaultAgentService}
	turn := func(script string) (string, error) {
		return env.Run(ctx, environment.Spec{Issue: issue, Dir: "/tmp", Compose: compose, Cmd: []string{"sh", "-c", script}, Timeout: 5 * time.Minute})
	}

	// Retries: up --wait returns once the service runs, maybe before nc
	// listens. The first turn reads its write back, so neither turn rests
	// on nc's exit status, which differs between busybox's two builds.
	read := `case "$(nc -w 2 store 9001 </dev/null)" in *kept*) echo read:kept; exit 0;; esac`
	if out, err := turn(`for i in 1 2 3 4 5 6 7 8 9 10; do echo kept | nc -w 2 store 9000; ` + read + `; sleep 1; done; exit 1`); err != nil {
		t.Fatalf("first turn: %v\n%s", err, out)
	}
	out, err := turn(`for i in 1 2 3 4 5 6 7 8 9 10; do ` + read + `; sleep 1; done; exit 1`)
	if err != nil || !strings.Contains(out, "read:kept") {
		t.Errorf("second turn = %v, want what the first wrote\n%s", err, out)
	}

	left, err := workspace.RunCommand(ctx, nil, "docker", "ps", "--all", "--quiet", "--filter", "label="+workspace.ProjectLabel(project))
	if err != nil || strings.TrimSpace(left) != "" {
		t.Errorf("containers left between turns = %q, %v; want none", left, err)
	}
	if err := env.Drop(ctx, issue); err != nil {
		t.Fatal(err)
	}
	vols, err := workspace.RunCommand(ctx, nil, "docker", "volume", "ls", "--quiet", "--filter", "label="+name.Name+".issue="+issue)
	if err != nil || strings.TrimSpace(vols) != "" {
		t.Errorf("volumes after Drop = %q, %v; want none", vols, err)
	}
}
