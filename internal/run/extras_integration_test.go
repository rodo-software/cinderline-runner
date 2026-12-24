//go:build integration

package run

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-587: on real Docker, the clean-up at start removes the copies of the
// extra and linked repositories a crash left and the volumes all runs shared
// before, and no other volume of the project.
func TestIntegrationCleanupRemovesCopies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	project := "ITX" + strconv.Itoa(os.Getpid())
	repo := workspace.Volume(project, "repo")
	left := func() []string {
		return strings.Fields(docker(t, ctx, "volume", "ls", "--quiet", "--filter", "label="+workspace.ProjectLabel(project)))
	}
	t.Cleanup(func() {
		_, _ = workspace.RunCommand(context.WithoutCancel(ctx), nil, "docker", "volume", "rm", "--force", repo)
	})
	kinds := []string{"repo", "extra", "linked", "extra-" + project + "-1", "linked-" + project + "-1"}
	for _, kind := range kinds {
		docker(t, ctx, append(append([]string{"volume", "create"}, workspace.Labels(project, "")...), workspace.Volume(project, kind))...)
	}
	if got := left(); len(got) != len(kinds) {
		t.Fatalf("made %q, want %d volumes", got, len(kinds))
	}
	if err := (&environment.Docker{Project: project, Exec: workspace.RunCommand}).Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := left(); !slices.Equal(got, []string{repo}) {
		t.Errorf("volumes left %q, want only %s", got, repo)
	}
}
