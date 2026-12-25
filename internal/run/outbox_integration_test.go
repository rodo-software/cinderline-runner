//go:build integration

package run

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-610: on real Docker, what an agent's container left in folders it made
// in the outbox, and the runner's user may not delete, goes with the tidy
// and before the next turn. The folder without a mode keeps the case real
// when the runner's user has the agent's uid too.
func TestIntegrationOutboxOfAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may delete everything")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	project := "ITO" + strconv.Itoa(os.Getpid())
	ref := project + "-1"
	p := &Project{Config: config.Project{Key: project}, State: t.TempDir(), Log: discard()}
	p.emptyOutbox = func(ctx context.Context, ref, dir string) error {
		return emptyOutbox(ctx, workspace.RunCommand, project, ref, dir)
	}
	dir := outboxDir(p.State, p.Config, ref)
	leave := func() {
		t.Helper()
		if err := p.resetOutbox(ctx, ref); err != nil {
			t.Fatal(err)
		}
		docker(t, ctx, "run", "--rm", "--network", "none", "--user", workspace.AgentUser, "-v", dir+":"+workspace.OutboxPath,
			"--entrypoint", "sh", workspace.GitImage, "-ec",
			"cd /outbox; mkdir -p shots/inner closed; touch shots/a.png shots/inner/b.png closed/c.png; chmod 0 closed")
		if err := os.RemoveAll(dir); err == nil {
			t.Fatal("the runner's user deleted the agent's folders itself: the test shows nothing")
		}
	}

	leave()
	leave() // its reset is the one before a turn
	if err := p.dropAttachments(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("outbox folder kept: %v", err)
	}
}
