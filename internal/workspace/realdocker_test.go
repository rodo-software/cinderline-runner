package workspace

import (
	"context"
	"fmt"
	"os/exec"
	"testing"
	"time"
)

// CLR-451: on real Docker, the runner's git as the agent's user can write
// a fresh, empty clone folder. Docker copies the image's mount point (made
// as root) onto an empty volume it mounts, unless the mount says
// volume-nocopy. The host-git tests never run Docker, so they missed it.
// CLR-579: the helper fetches a commit from it with only that folder mounted.
func TestRealDockerGitWritesAnEmptyCloneFolder(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	ctx := context.Background()
	d := &Docker{Project: fmt.Sprintf("CLR451T%d", time.Now().UnixNano()), Exec: RunCommand}
	t.Cleanup(func() {
		_ = exec.Command("docker", "volume", "rm", "-f", d.volume("runs"), d.volume("repo")).Run()
	})
	if err := d.runsVolume(ctx); err != nil {
		t.Fatal(err)
	}
	dir := RunsPath + "/CSR-1"
	if err := d.emptyDir(ctx, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.git(ctx, dir, "init", "--quiet"); err != nil {
		t.Fatalf("git init in an empty clone folder: %v", err)
	}
	if _, err := d.git(ctx, dir, "commit", "--quiet", "--allow-empty", "-m", "c"); err != nil {
		t.Fatal(err)
	}
	head, err := d.Head(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.helper(ctx, nil, false, "", "init", "--quiet", "--bare", RepoPath); err != nil {
		t.Fatal(err)
	}
	if err := d.fetchFromClone(ctx, nil, dir, "+"+head+":refs/push/x"); err != nil {
		t.Fatalf("fetch from the clone's folder: %v", err)
	}
	if got, err := d.repoCommit(ctx, nil, "refs/push/x"); got != head || err != nil {
		t.Errorf("fetched %q, %v; want %s", got, err, head)
	}
}

// CLR-582: on real Docker, docker ps finds a container still on the clone by
// its volume, so the lock it may hold stays; once it is gone the lock goes.
func TestRealDockerLeavesTheLockOfARunningContainer(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	ctx := context.Background()
	d := &Docker{Project: fmt.Sprintf("CLR582T%d", time.Now().UnixNano()), Exec: RunCommand}
	agent := "cinderline-" + d.Project + "-CSR-1-agent"
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", agent).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", d.volume("runs"), d.volume("repo")).Run()
	})
	if err := d.runsVolume(ctx); err != nil {
		t.Fatal(err)
	}
	dir := RunsPath + "/CSR-1"
	if err := d.emptyDir(ctx, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.git(ctx, dir, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	mounts, err := CloneMounts(d.Project, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"docker", "run", "--detach", "--name", agent, "--user", AgentUser}, d.labels("CSR-1")...)
	argv = append(append(argv, mounts...), "-w", dir, "--entrypoint", "sh", GitImage, "-c", ": > .git/index.lock; exec sleep 300")
	if _, err := RunCommand(ctx, nil, argv...); err != nil {
		t.Fatal(err)
	}
	locked := func() bool {
		_, err := d.runsShell(ctx, "CSR-1", `test -e "$1/.git/index.lock"`, dir)
		return err == nil
	}
	for i := 0; !locked(); i++ {
		if i == 20 {
			t.Fatal("the container made no lock")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := d.clearLocks(ctx, dir); err != nil || !locked() {
		t.Fatalf("clearLocks = %v; want the lock of a running container left", err)
	}
	if err := d.run(ctx, nil, "docker", "rm", "-f", agent); err != nil {
		t.Fatal(err)
	}
	if err := d.clearLocks(ctx, dir); err != nil || locked() {
		t.Fatalf("clearLocks = %v; want the leftover lock removed", err)
	}
}
