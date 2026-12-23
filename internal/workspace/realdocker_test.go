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
