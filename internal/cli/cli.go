// Package cli is the command line: the dispatcher and one function per command.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLI is what a command runs with. Tests set Paths and Secrets to temp ones.
type CLI struct {
	Version string
	Paths   config.Paths
	Secrets *secrets.Secrets
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer

	exec          workspace.Exec
	http          *http.Client                                   // the tools downloads; nil means http.DefaultClient
	removeService func(exe string) error                         // nil means uninstallService
	startService  func(exe string) (bool, error)                 // nil means startService; update restarts the service with it
	processGone   func(pid int) bool                             // nil means processGone; drainAndWait waits with it until the daemon's process has exited
	tty           func(ctx context.Context, argv []string) error // nil means runOnTerminal; login runs the CLI's sign-in with it
	open          func(file string) error                        // nil means openBrowser; web opens the page with it
	pathsErr      error                                          // from config.DefaultPaths; only commands that need the paths fail on it
	WindowsBuild  uint32                                         // OS build on Windows, 0 elsewhere; Main sets it
	exe           string                                         // the binary update replaces; "" means os.Executable()
}

// command is one subcommand. A new command is one function and one entry in commands.
type command struct {
	name, args, help string
	run              func(c *CLI, args []string) int
}

// commands is a function, not a var: version prints the usage, which lists commands.
func commands() []command {
	return []command{
		{"add", "", "add a project, asking for its details", (*CLI).add},
		{"setup-code", setupCodeUsage, "make a setup code valid 1 or 24 hours, asking for the address of the Cinderline instance; until it ends, the runner asks Cinderline with it whether an admin added something for this runner there, such as a project; a new code ends the earlier one, and close ends it at once", (*CLI).setupCode},
		{"remove", "[-url URL] [-workspace SLUG] KEY", "remove a project and its secrets", (*CLI).remove},
		{"rename", projectUsage, "set a project's key to the one Cinderline gives it after a rename there; its secrets move to the new name, its Docker volumes and sessions are removed", (*CLI).rename},
		{"run", "[-v]", "run in the foreground until Ctrl-C; -v also logs to stderr, with Debug lines", (*CLI).run},
		{"status", "", "show the running " + name.Name + " and its projects", (*CLI).status},
		{"logs", "[-n LINES]", "print the log's last lines, then follow it", (*CLI).logs},
		{"stop", "[--drain]", "stop the running " + name.Name + " at once, or with --drain once its runs have finished", (*CLI).stopDaemon},
		{"update", "", "update to the latest release, then restart the running " + name.Name + " once its runs have finished", (*CLI).update},
		{"service", "install|uninstall", "install or remove the user-level service that runs " + name.Name + " at login", (*CLI).service},
		{"uninstall", "[-yes]", "remove the service, containers, volumes, images, config and secrets of " + name.Name, (*CLI).uninstall},
		{"login", loginUsage, "sign a client CLI in with its own login, in a container; the credentials stay on the project's state volume, or without --project on the runner's sign-in volume, which every project without a key or sign-in of its own uses", (*CLI).login},
		{"key", keyUsage, "list which secrets a project has, or set (read from stdin, hidden on a terminal) or delete its runner-token, git-token or the model key of a client (claude, opencode, codex, gemini, vibe); a client keeps its key and its sign-in side by side, and a login does not delete the key: a step that names neither uses the first of the project's key, the project's sign-in, the runner's key and the runner's sign-in; without --project, a client's key is the runner's; provider:NAME is the runner-wide API key of a model provider's first server, and provider:NAME@URL that of its server at URL, without --project", (*CLI).key},
		{"add-repo", projectUsage, "add a repository the project's runs can read, read-only, asking for its URL, ref and git token", (*CLI).addRepo},
		{"list-repos", projectUsage, "list the project's extra repositories", (*CLI).listRepos},
		{"remove-repo", projectUsage + " URL|NAME", "remove an extra repository and its git token", (*CLI).removeRepo},
		{"allow-host", allowHostUsage, "add, list or remove an extra host:port a project's runs may reach (its allow_hosts in config.json), or all current and future projects when --project is omitted, never the runner's own machine", (*CLI).allowHost},
		{"allow-skill", allowSkillUsage, "add, list or remove a skill package, by its name and the URL of its repository, that a project's runs may load with the strict host policy (its allow_skills in config.json), or all current and future projects' when --project is omitted; under another policy, runs load the packages Cinderline names", (*CLI).allowSkill},
		{"forge", forgeUsage, "show, set (github, gitlab, forgejo or bitbucket) or clear the forge a project's repository is on (its forge in config.json), for its pull requests and merges; cleared, it is told from the repository's host: github.com, gitlab.com and bitbucket.org are theirs, any other host is forgejo", (*CLI).forgeCmd},
		{"memory", memoryUsage, "show, set or clear the memory limit of a project's agent containers (its memory in config.json), such as 8g or 512m, at least 256m; the default is 4g, and a mem_limit on the agent service of its compose file wins", (*CLI).memory},
		{"parallel", parallelUsage, "show, set (1 to 10) or clear the most workflow runs of each project at once (max_parallel_runs in config.json), runner-wide or, with --project, that project's own, which wins; the default is 1, and the Project Manager's run comes on top", (*CLI).parallel},
		{"add-provider", "[--free] [--max-agents N] [--lookahead N] NAME URL", "add an OpenAI-compatible model provider for the OpenCode agents of every project, which name a model as NAME/<model id>, asking for its optional API key; --free marks its models as costing nothing per token, which the runner tells Cinderline; --max-agents limits the agent turns on it at once, over every project, and the runs Cinderline starts on it to that many plus --lookahead", (*CLI).addProvider},
		{"set-provider", setProviderUsage, "mark a model provider free or not, or set the most agent turns at once (0: no limit) or the lookahead of its first server, keeping its key", (*CLI).setProvider},
		{"list-providers", "", "list the runner's model providers, a line per server, whether each server has a key, which providers are free, and the servers' agent limits and lookaheads", (*CLI).listProviders},
		{"check-provider", "NAME MODEL", "ask a model provider, from this machine, which model answers under MODEL: whether its /models lists it, and the model id, system_fingerprint and provider of one small chat completion, with the time it took; a provider with several servers is asked on each, and the one that fails is named; exits 1 when the answer names another id", (*CLI).checkProvider},
		{"remove-provider", "NAME", "remove a model provider and the keys of all its servers", (*CLI).removeProvider},
		{"add-server", addServerUsage, "add another server of the same models to a model provider, at URL, asking for its optional API key; a run on the provider takes the server with a free place and the fewest runs, and keeps it until it ends; --max-agents and --lookahead are the server's own", (*CLI).addServer},
		{"set-server", setServerUsage, "set the most agent turns at once (0: no limit) or the lookahead of a model provider's server, keeping its key", (*CLI).setServer},
		{"remove-server", "NAME URL", "remove a server of a model provider and its key; the provider's last server goes with remove-provider", (*CLI).removeServer},
		{"pin", pinUsage, "hold an agent CLI (claude, codex, gemini, opencode, vibe) at a version for every project, for when its vendor ships a broken release, or let it follow its vendor again (Claude Code its stable channel, ahead to latest for a new model, the others their latest release); without arguments, show each one's version and pin", (*CLI).pin},
		{"claude-limits", limitsUsage, "show, or set (1 to 100) or turn off, the percent of a Claude subscription's 5-hour or weekly window at which the runner starts no new run with a Claude agent, runner-wide (claude_five_hour_limit and claude_week_limit in config.json); runs already going carry on, and an API key is never held back; off by default. It also shows each sign-in held because a run hit the subscription's own limit, or only for a model at its own weekly limit, and until when", (*CLI).claudeLimits},
		{"codex-limits", limitsUsage, "show, or set (1 to 100) or turn off, the percent of a ChatGPT subscription's 5-hour or weekly window at which the runner starts no new run with a Codex agent, runner-wide (codex_five_hour_limit and codex_week_limit in config.json); the runner reads the windows with each Codex model list, every 10 minutes; runs already going carry on, and an API key is never held back; off by default. It also shows each sign-in held because a run hit the subscription's own limit, and until when", (*CLI).codexLimits},
		{"host-policy", hostPolicyUsage, "set or clear what agents may reach besides allow_hosts, for the whole runner, one project or the runs on one model provider, or list them: a run takes the strictest set; log lets them reach any public host and logs each one; consent, the default, lets a person open a host the egress proxy refused for one issue's runs in Cinderline; strict opens only allow_hosts in config.json, which allow-host sets", (*CLI).hostPolicy},
		{"auto-update", "[on|off]", "turn auto-update on or off for this " + name.Name + ", or show it: when on, the default, it installs a new release by itself when nothing runs", (*CLI).autoUpdate},
		{"web", webUsage, "open the local web page on 127.0.0.1 in the browser, signed in, or with --no-open only print its URL; turn it on or off for this " + name.Name + ", or set its port (1024 to 65535, default 7420); --new-token replaces its token, so open pages must be opened again", (*CLI).web},
		{"debug-mcp", "[--new-token]", "print the command that adds this " + name.Name + "'s debug MCP server to Claude Code, with its bearer token: read-only tools that say where the time of the last runs went, step by step, served with the web page on 127.0.0.1 and refusing every request until this command has made the token; --new-token replaces the token first", (*CLI).debugMCP},
		{"transcripts", transcriptsUsage, "show or set how many days each run is kept for the web page (transcript_days in config.json, 0 to 365, default 14; 0 keeps a run only while it runs), runner-wide or, with --project, that project's own, which wins; clear returns to the runner-wide value or the default; --max-size sets the most disk all transcripts take, runner-wide only, such as 512m or 2g, at least 100m, default 1g", (*CLI).transcripts},
		{"rotate-ca", "", "replace the runner's own CA, which the egress proxy signs certificates with for the hosts it refuses, so Cinderline can show the URL an agent tried; agent containers started afterwards trust the new one", (*CLI).rotateCA},
		{"version", "", "print the version", (*CLI).version},
	}
}

// Main runs the command in args with this machine's paths and secrets and returns the exit code.
func Main(version string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	home, _ := os.UserHomeDir() // without one, only ~/.docker/bin is left out
	os.Setenv("PATH", darwinPath(os.Getenv("PATH"), home, runtime.GOOS))
	c := &CLI{Version: version, Stdin: stdin, Stdout: stdout, Stderr: stderr, exec: workspace.RunCommand}
	c.WindowsBuild = windowsBuild()
	c.Paths, c.pathsErr = config.DefaultPaths()
	if c.pathsErr == nil {
		c.Secrets = secrets.New(c.Paths.State)
	}
	return c.Run(args)
}

// Run dispatches args to a command: exit 0 ok, 1 failure, 2 usage error.
func (c *CLI) Run(args []string) int {
	if len(args) > 0 {
		for _, cmd := range commands() {
			if cmd.name == args[0] {
				if cmd.name != "version" {
					if err := checkWindowsBuild(c.WindowsBuild); err != nil {
						return c.fail(err)
					}
				}
				return cmd.run(c, args[1:])
			}
		}
	}
	c.usage()
	return 2
}

func (c *CLI) usage() {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: %s <command>\n\ncommands:\n", name.Name)
	for _, cmd := range commands() {
		fmt.Fprintf(&b, "  %-24s %s\n", strings.TrimSpace(cmd.name+" "+cmd.args), cmd.help)
	}
	io.WriteString(c.Stderr, b.String())
}

// flags returns the flag set of a command; its parse errors and usage go to stderr.
func (c *CLI) flags(cmd, args string) *flag.FlagSet {
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	f.SetOutput(c.Stderr)
	f.Usage = func() {
		fmt.Fprintf(c.Stderr, "usage: %s\n", strings.TrimSpace(name.Name+" "+cmd+" "+args))
		f.PrintDefaults()
	}
	return f
}

// parsed parses args into f and reports whether they are valid, with nargs
// arguments after the flags; when not, the usage is on stderr.
func (c *CLI) parsed(f *flag.FlagSet, args []string, nargs int) bool {
	if err := f.Parse(args); err != nil {
		return false // Parse printed the usage
	}
	if f.NArg() != nargs {
		f.Usage()
		return false
	}
	return true
}

// fail prints err on stderr and returns exit code 1.
func (c *CLI) fail(err error) int {
	fmt.Fprintln(c.Stderr, "error:", err)
	return 1
}

// daemon is the client of this machine's running daemon.
func (c *CLI) daemon() localapi.Client {
	return localapi.Client{Socket: c.Paths.Socket, OldSocket: c.Paths.OldSocket}
}

// loadConfig returns the config, or an empty one when the file does not exist yet.
func (c *CLI) loadConfig() (*config.Config, error) {
	if c.pathsErr != nil {
		return nil, c.pathsErr
	}
	cfg, err := config.Load(c.Paths.File)
	if errors.Is(err, fs.ErrNotExist) {
		return &config.Config{}, nil
	}
	if err == nil && len(cfg.Dropped) > 0 {
		fmt.Fprintf(c.Stderr, "warning: %s holds %s, which an older %s wrote and this one ignores\n", c.Paths.File, strings.Join(cfg.Dropped, ", "), name.Name)
	}
	return cfg, err
}

func (c *CLI) version(args []string) int {
	if !c.parsed(c.flags("version", ""), args, 0) {
		return 2
	}
	fmt.Fprintln(c.Stdout, name.Name+" "+c.Version)
	return 0
}

// storeName says where a secret went, for the person reading the output.
func (c *CLI) storeName(s secrets.Store) string {
	if s == secrets.Keychain {
		return "the keychain"
	}
	return "the fallback file in " + c.Paths.State
}
