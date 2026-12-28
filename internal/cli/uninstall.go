package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// uninstall removes the service, the runner's containers, networks, volumes
// and images, and the config and state folders with the secrets in them.
// Docker failure stops it before anything is deleted, so a second uninstall
// can finish the job once Docker runs.
func (c *CLI) uninstall(args []string) int {
	f := c.flags("uninstall", "[-yes]")
	yes := f.Bool("yes", false, "proceed without asking for confirmation")
	if !c.parsed(f, args, 0) {
		return 2
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	exe, err := os.Executable()
	if err != nil {
		return c.fail(err)
	}
	if !*yes {
		fmt.Fprint(c.Stdout, "This removes "+name.Name+"'s service, containers, volumes, images, config and secrets. Type yes to continue: ")
		sc := bufio.NewScanner(c.Stdin)
		sc.Scan()
		switch strings.ToLower(strings.TrimSpace(sc.Text())) {
		case "yes", "y":
		default:
			fmt.Fprintln(c.Stderr, "Cancelled")
			return 1
		}
	}
	removeService := c.removeService
	if removeService == nil {
		removeService = uninstallService
	}
	if err := removeService(exe); err != nil {
		fmt.Fprintln(c.Stderr, "warning: could not remove the service (it may not be installed):", err)
	}
	err = manage.RemoveLabelled(context.Background(), c.exec, "label="+name.Name+".project")
	if err == nil {
		// The tools volumes carry no label, nor does a state volume Docker made for a mount.
		err = manage.DockerRemove(context.Background(), c.exec, []string{"volume", "ls", "--quiet", "--filter", "name=" + name.Name + "-"}, []string{"volume", "rm", "--force"}, unlabelledVolume.MatchString)
	}
	if err == nil {
		// The default image, also under its fixed name or as older runners pulled it, the proxy's, and those compose built for an agent service.
		err = manage.DockerRemove(context.Background(), c.exec, []string{"image", "ls", "--quiet",
			"--filter", "reference=" + name.Name + "-default", "--filter", "reference=" + name.Name + "-proxy",
			"--filter", "reference=" + name.Name + "-*-agent", "--filter", "reference=" + environment.PublishedImage,
		}, []string{"image", "rm", "--force"}, nil)
	}
	if err != nil {
		return c.fail(fmt.Errorf("start Docker and run %s uninstall again: %w", name.Name, err))
	}
	for _, p := range cfg.Projects {
		for _, k := range secrets.Kinds(p) {
			if err := c.Secrets.Delete(p, k); err != nil {
				return c.fail(err)
			}
		}
	}
	runnerKinds := append(slices.Clone(secrets.ModelCredentials), secrets.SetupCode)
	for _, pr := range cfg.Providers {
		runnerKinds = append(runnerKinds, secrets.ServerKeys(pr)...)
	}
	for _, k := range runnerKinds {
		if err := c.Secrets.Delete(secrets.Runner, k); err != nil {
			return c.fail(err)
		}
	}
	for _, dir := range []string{c.Paths.Dir, c.Paths.State} {
		if err := os.RemoveAll(dir); err != nil {
			return c.fail(err)
		}
	}
	fmt.Fprintf(c.Stdout, "Removed %s's service, containers, volumes, images, config and secrets\n", name.Name)
	if len(cfg.Projects) > 0 {
		fmt.Fprintln(c.Stdout, "Revoke the runner token of each project in Cinderline:")
		for _, p := range cfg.Projects {
			fmt.Fprintf(c.Stdout, "  %s at %s\n", p.Key, p.URL)
		}
	}
	fmt.Fprintf(c.Stdout, "Delete the binary yourself: %s\n", exe)
	fmt.Fprintf(c.Stdout, "If the installer added %s to your PATH, remove it from your shell profile or user PATH yourself\n", filepath.Dir(exe))
	return 0
}

// unlabelledVolume matches the runner's volumes that removeLabelled misses:
// the tools volumes, the skill packages' volumes, which every project shares
// (CLR-257), the runner's sign-in volumes (client.LoginVolume) and the
// projects' state volumes, per client or not.
var unlabelledVolume = regexp.MustCompile("^" + name.Name + `-(tools-.+|skill-.+|signin-[a-z]+|.+-state(-[a-z]+)?)$`)
