package cli

import (
	"context"
	"errors"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// checkDocker fails add and add-repo at once unless Docker is fine; the
// daemon waits for it instead (decision 2026-11-30-runner-starts-without-docker).
func (c *CLI) checkDocker(ctx context.Context) error {
	if state, sentence := environment.CheckDocker(ctx, c.exec); state != environment.DockerFine {
		return errors.New(sentence)
	}
	return nil
}
