package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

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
	replaced, code := c.replaceKey(p, clientName, fmt.Sprintf("for project %s", p.Key), "--project "+p.Key)
	if code != 0 {
		return code
	}
	if err := manage.NewCredential(c.Paths, p, clientName); err != nil {
		fmt.Fprintf(c.Stdout, "Warning: %v.\n", err) // the sign-in stands, and the reload below still runs
	}
	fmt.Fprintf(c.Stdout, "%s is signed in for project %s; the credentials are on its %s state volume%s\n", clientName, p.Key, clientName, replaced)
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
	replaced, code := c.replaceKey(secrets.Runner, clientName, "for the runner", "")
	if code != 0 {
		return code
	}
	if err := manage.NewCredential(c.Paths, config.Project{}, clientName); err != nil {
		fmt.Fprintf(c.Stdout, "Warning: %v.\n", err) // as in login
	}
	fmt.Fprintf(c.Stdout, "%s is signed in for the runner; the credentials are on the %s volume%s. Every project without a %s key or sign-in of its own now uses, and bills, this account\n",
		clientName, client.LoginVolume("", clientName), replaced, clientName)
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

	if clientName == "gemini" {
		// In a container Gemini CLI takes a pasted code and never prints
		// "Authentication succeeded"; a sign-in Google refuses for the account
		// ends in its auth menu, whose API key the runs never use (CLR-389).
		fmt.Fprintln(c.Stdout, "Open the link Gemini CLI prints, sign in and paste the code back. Once it shows its prompt, type /quit to finish.\n"+
			"If it shows its sign-in menu or asks for an API key instead, Google did not accept this account for Gemini CLI (the line above the menu says why): press Ctrl+C twice and set a Gemini API key with `"+name.Name+" key set gemini` instead.")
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

// replaceKey deletes owner's key of client, the project's or the runner's:
// a stored key wins over a login of the same owner in detection and runs,
// so the login replaces it (CLR-210, decision 2026-11-19-login-replaces-key).
// replaced is what the success line adds; of names the owner, flag how the
// key command names it.
func (c *CLI) replaceKey(owner config.Project, clientName, of, flag string) (replaced string, code int) {
	kind := secrets.ClientKeys[clientName]
	switch _, _, err := c.Secrets.Get(owner, kind); {
	case err == nil:
		if err := c.Secrets.Delete(owner, kind); err != nil {
			return "", c.fail(fmt.Errorf("%s is signed in, but the %s key stored %s, which wins over the login, is not deleted: %w; delete it with `%s`",
				clientName, clientName, of, err, strings.TrimSpace(name.Name+" key delete "+clientName+" "+flag)))
		}
		return fmt.Sprintf(" and replace the %s key stored %s, now deleted", clientName, of), 0
	case !errors.Is(err, secrets.ErrNotFound):
		return "", c.fail(fmt.Errorf("%s is signed in, but the %s key stored %s, which wins over the login, is not checked: %w", clientName, clientName, of, err))
	}
	return "", 0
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
