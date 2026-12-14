package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

func (c *CLI) login(args []string) int {
	if len(args) == 0 || args[0] == "" {
		c.flags("login", loginUsage).Usage()
		return 2
	}
	clientName := args[0]
	// Validate the client name before any docker call.
	if _, err := client.LoginArgv(clientName, "", "", tools.Mount{}); err != nil {
		return c.fail(err)
	}
	if len(args) == 1 {
		return c.runnerLogin(clientName)
	}
	cfg, i, _, code := c.repoFlags("login", loginUsage, args[1:], 0)
	if code != 0 {
		return code
	}
	p := cfg.Projects[i]
	// p.ID() names the state volume the credentials go on.
	if code := c.signIn(clientName, p.ID()); code != 0 {
		return code
	}
	if err := manage.NewCredential(c.Paths, p, clientName); err != nil {
		fmt.Fprintf(c.Stdout, "Warning: %v.\n", err) // the sign-in stands, and the reload below still runs
	}
	fmt.Fprintf(c.Stdout, "%s is signed in for project %s; the credentials are on its %s state volume\n", clientName, p.Key, clientName)
	if line := c.accessLine(p, p.ID(), clientName, "for project "+p.Key, "--project "+p.Key); line != "" {
		fmt.Fprintln(c.Stdout, line)
	}
	c.reload()
	return 0
}

const loginUsage = "CLIENT [" + projectUsage + "]"

// runnerLogin signs client in once for the runner, on its sign-in volume
// (decision 2026-11-30-runner-wide-credentials), for every project without a
// key or sign-in of its own.
func (c *CLI) runnerLogin(clientName string) int {
	if code := c.signIn(clientName, ""); code != 0 {
		return code
	}
	if err := manage.NewCredential(c.Paths, config.Project{}, clientName); err != nil {
		fmt.Fprintf(c.Stdout, "Warning: %v.\n", err) // as in login
	}
	own := clientName + " key or sign-in"
	if _, ok := secrets.ClientKeys[clientName]; !ok {
		own = clientName + " sign-in"
	}
	line := c.accessLine(secrets.Runner, "", clientName, "for the runner", "")
	if line == "" {
		line = "Every project without a " + own + " of its own now uses, and bills, this account"
	}
	fmt.Fprintf(c.Stdout, "%s is signed in for the runner; the credentials are on the %s volume. %s\n", clientName, client.LoginVolume("", clientName), line)
	c.reload()
	return 0
}

// signIn runs client's own sign-in on the volume of project, or the
// runner's for "" (client.LoginVolume), and checks that it left its
// credentials there.
func (c *CLI) signIn(clientName, project string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	image, mount, err := c.agentImage(ctx, project)
	if err != nil {
		return c.fail(err)
	}
	if err := client.PrepareState(ctx, c.exec, project, clientName); err != nil {
		return c.fail(err)
	}

	argv, err := client.LoginArgv(clientName, project, image, mount)
	if err != nil {
		return c.fail(err)
	}

	tty := c.tty
	if tty == nil {
		tty = runOnTerminal
	}
	if err := tty(ctx, argv); err != nil {
		return c.fail(fmt.Errorf("%s login: %w", clientName, err))
	}
	// A CLI can end its sign-in with success and still save nothing where
	// the runs look (CLR-199), so success is the file on the volume.
	vol := client.LoginVolume(project, clientName)
	saved, err := client.LoginExists(ctx, c.exec, project, clientName)
	if err != nil {
		return c.fail(fmt.Errorf("%s login: credentials not checked on %s: %w", clientName, vol, err))
	}
	if !saved {
		return c.fail(fmt.Errorf("%s login ended, but its credentials are not on %s; the runs cannot use it, sign in again", clientName, vol))
	}
	return 0
}

// accessLine says what clientName has for owner, a project or
// secrets.Runner, once it has both a key and a sign-in there, which it
// holds at once (decision 2026-12-14-key-and-sign-in-at-once), for the
// success lines of login and key set; volume is owner's sign-in volume as
// client.LoginVolume takes it, of how the line names owner and flag how the
// key command does. "": it has not both, or a sign-in that could not be
// checked, or one kind only.
func (c *CLI) accessLine(owner config.Project, volume, clientName, of, flag string) string {
	kind, keyed := secrets.ClientKeys[clientName]
	if !keyed || !slices.Contains(client.RunnerLogins, clientName) {
		return ""
	}
	v, _, err := c.Secrets.Get(owner, kind)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if signedIn, err := client.LoginExists(ctx, c.exec, volume, clientName); !signedIn || err != nil {
		return ""
	}
	if clientName == "claude" && client.ClaudeOAuth(v) {
		return fmt.Sprintf("claude has a setup-token token and a login %s, both sign-ins: its runs use the token until `%s` deletes it", of,
			strings.TrimSpace(name.Name+" key delete claude "+flag))
	}
	return fmt.Sprintf("%s now has a key and a sign-in %s: a step that names one runs on it, and a step that names neither on the key", clientName, of)
}

// runOnTerminal runs argv on the real terminal: --tty needs it, not
// c.Stdin/c.Stdout.
func runOnTerminal(ctx context.Context, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// agentImage returns the default image and the tools mount for it, with a
// line on Stdout before each slow first-time step and the image's warnings
// on Stderr, so an interactive command doesn't look hung (CSR-149).
func (c *CLI) agentImage(ctx context.Context, project string) (string, tools.Mount, error) {
	env := &environment.Docker{
		Project: project, Exec: c.exec,
		Log: slog.New(slog.NewTextHandler(c.Stderr, nil)),
		OnFetch: func() {
			fmt.Fprintln(c.Stdout, "Fetching the agent image (first time only, this can take a few minutes)…")
		},
	}
	image, err := env.Image(ctx)
	if err != nil {
		return "", tools.Mount{}, err
	}
	t := &tools.Tools{State: c.Paths.State, Exec: c.exec, HTTP: c.http, OnFill: func() {
		fmt.Fprintln(c.Stdout, "Installing the agent tools (first time only)…")
	}}
	mount, err := t.Mount(ctx, image)
	return image, mount, err
}
