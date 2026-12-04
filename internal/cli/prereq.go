package cli

import (
	"context"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// checkDocker fails add and add-repo at once unless Docker is fine; the
// daemon watches it instead (decision 2026-12-04-docker-watched).
func (c *CLI) checkDocker(ctx context.Context) error {
	_, why := environment.CheckDocker(ctx, c.exec)
	return why
}
