package environment

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrSignedOut is Gateway.Token's error for a connection that has no sign-in,
// or no longer; an admin has to sign in.
var ErrSignedOut = errors.New("no sign-in")

// Pipe runs argv and calls talk with its standard output and input, until
// talk returns or ctx ends.
type Pipe func(ctx context.Context, talk func(in io.Reader, out io.Writer), argv ...string) error

func pipeCommand(ctx context.Context, talk func(in io.Reader, out io.Writer), argv ...string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	in, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	talk(in, out)
	_ = out.Close()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// channelRetry is the pause before a token channel that broke is opened
// again. Variable for tests.
var channelRetry = 5 * time.Second

// serveTokens runs the token channel of issue's turn until stop, which waits
// for its end: a docker exec in the turn's proxy container, whose standard
// input and output carry the gateway's asks and g.Token's answers (decision
// 2026-12-22-connection-sign-in). Nothing listens on this machine and no
// secret opens the channel: who may use it is who runs in that container.
// Neither docker's log nor any argument holds what it carries.
func (d *Docker) serveTokens(ctx context.Context, issue string, g *Gateway) (stop func()) {
	log := d.log().With("project", d.Project, "issue", issue)
	pipe := d.Pipe
	if pipe == nil {
		pipe = pipeCommand
	}
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	running.Go(func() {
		for {
			err := pipe(ctx, func(in io.Reader, out io.Writer) { g.answerTokens(ctx, log, in, out) },
				"docker", "exec", "--interactive", d.network(issue)+"-proxy", "/proxy", "tokens")
			if ctx.Err() != nil {
				return
			}
			log.Warn("the gateway's token channel ended during the turn, opening it again", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(channelRetry):
			}
		}
	})
	return func() { cancel(); running.Wait() }
}

// answerTokens answers each ask of the gateway on in, a JSON line as
// images/proxy/cmd's tokenAsk, with a tokenAnswer on out, until in ends.
// Only g's own sign-in connections get a token. Each ask is answered beside
// the others, as a renewal takes a while.
func (g *Gateway) answerTokens(ctx context.Context, log *slog.Logger, in io.Reader, out io.Writer) {
	var writing sync.Mutex
	var asked sync.WaitGroup
	defer asked.Wait()
	for lines := bufio.NewScanner(in); lines.Scan(); {
		var ask struct {
			ID                  int
			Connection, Refused string
		}
		if err := json.Unmarshal(lines.Bytes(), &ask); err != nil {
			log.Warn("the gateway's token channel sent no ask") // not the line: it may hold a token
			return
		}
		asked.Go(func() {
			answer := struct {
				ID        int    `json:"id"`
				Token     string `json:"token"`
				SignedOut bool   `json:"signed_out"`
			}{ID: ask.ID}
			if i := slices.IndexFunc(g.Connections, func(c Connection) bool { return c.SignIn && c.Name == ask.Connection }); i >= 0 {
				var err error
				answer.Token, err = g.Token(ctx, g.Connections[i], ask.Refused)
				answer.SignedOut = errors.Is(err, ErrSignedOut)
				if err != nil && !answer.SignedOut && ctx.Err() == nil {
					log.Warn("no access token for the gateway", "connection", ask.Connection, "err", err)
				}
			}
			writing.Lock()
			defer writing.Unlock()
			_ = json.NewEncoder(out).Encode(answer) // a channel that ended is noticed on in
		})
	}
}
