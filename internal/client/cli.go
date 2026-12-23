package client

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLI is the Client of every agent CLI: one container per turn through the
// Environment (decision 2026-11-06-container-per-turn), the binary from the
// tools volume. Name picks what differs per CLI, from kinds.
type CLI struct {
	Name       string                  // claude, codex, opencode, gemini, vibe or agy
	Project    string                  // project key, for its volumes
	Env        environment.Environment // where the turn runs
	Exec       workspace.Exec          // prepares the state volume
	Credential string                  // the project's or the runner's key for the CLI's provider (or a `claude setup-token` token); empty: the stored sign-in
	// RunnerLogin: the stored sign-in is the runner's, not the project's
	// (decision 2026-11-30-runner-wide-credentials); Credential is empty.
	RunnerLogin bool
	BaseURL     string // Codex: an OpenAI-compatible base URL; empty: OpenAI's API
	Vertex      bool   // Gemini: Credential is a Vertex AI express-mode key; false: the Gemini API
	MCPURL      string // Cinderline's MCP endpoint, as the agent container reaches it
	// Tools is from tools.Tools.Mount for the Environment's image, for a
	// turn without its own; never changed once the CLI is shared.
	Tools tools.Mount
	// Providers are the runner's model providers by name, for OpenCode
	// (decision 2026-11-17-local-model-providers).
	Providers map[string]Provider
	// prepared: PrepareState succeeded for this CLI's state volume and no
	// turn failed since. Guarded by stateMu, which is held while preparing,
	// so parallel runs prepare once.
	prepared bool
	// hideLogin: that preparation found a sign-in of the project's that is
	// not this CLI's credential. Guarded by stateMu too.
	hideLogin bool
	stateMu   sync.Mutex
}

var _ Client = (*CLI)(nil)

// Provider is a model provider of the project's: an OpenAI-compatible base
// URL as configured, and its key; empty: none.
type Provider struct{ BaseURL, Key string }

// ErrNotStarted is a turn the CLI did not start, as its model's provider is
// missing: no container ran.
var ErrNotStarted = errors.New("turn not started")

// limitGrace is how long a turn at the usage limit keeps running after its
// limit line, for the CLI's result line with the usage and cost to arrive
// (CLR-459). Var for tests.
var limitGrace = 15 * time.Second

// kind is what differs between the agent CLIs.
type kind struct {
	env   func(c *CLI, t Turn) []string                 // the CLI's own environment
	cmd   func(c *CLI, t Turn, session string) []string // the argv in the container
	stdin func(t Turn) string                           // what the CLI reads on stdin; nil: the prompt
	parse func(out string) Result
	// timeLine times the tool calls of the turn, one JSON line of its
	// output at a time, as the line arrived (app decision 2026-11-29-time-per-prompt).
	timeLine func(cs *calls, at time.Time, line string)
	// limited makes a turn's watcher of its JSON lines as they arrive, true
	// once the CLI gave up at its usage limit and true again when the
	// CLI's output is done (Claude Code's result line, which holds the
	// usage and cost the turn is kept for, CLR-459). The runner ends the
	// turn at the second true or after limitGrace, whichever comes first,
	// as the CLI may not exit by itself (CLR-435); nil: the CLI exits at
	// its limit.
	limited func() func(line string) bool
	// hosts are the provider host:port pairs a turn needs, for its network
	// allowlist. Without a key the turn uses the stored sign-in (CSR-58),
	// which also needs the provider's sign-in hosts: decision
	// 2026-11-09-network-allowlist point 5, unchecked against the CLIs; a
	// missing one shows up as a refused host. The CLI's own background
	// traffic is switched off where it can be, and only otherwise added
	// here, per client (decision 2026-11-25-client-own-traffic).
	hosts      func(c *CLI, t Turn) []string
	check      func(c *CLI, t Turn) error // nil: every turn can start
	ownSession bool                       // the runner picks a fresh turn's session ID
	libs       bool                       // needs Tools.OpenCodeEnv: on musl, the libraries from the tools volume
	// skillMounts are the turn's mounts for its skill packages and library
	// skills in the CLI's own folders, next to each package at
	// workspace.SkillsPath and the library skills at
	// workspace.LibrarySkillsPath; nil: none, the CLI reads them there.
	skillMounts func(t Turn) []string
	// stateDirs are folders of the state volume, parents first, that
	// PrepareState makes for the agent user: skillMounts mounts into them,
	// and docker would make a missing one for root.
	stateDirs []string
}

var kinds = map[string]kind{"claude": claude, "codex": codex, "opencode": opencode, "gemini": gemini, "vibe": vibe, "agy": agy}

// Run runs one turn. The turn limit is an error with HitTurnLimit set. A
// turn that printed no session keeps the one it resumed, never the ID the
// runner picked for a fresh one: a turn that failed before the CLI printed
// anything made no session to resume.
func (c *CLI) Run(ctx context.Context, t Turn) (Result, error) {
	k, ok := kinds[c.Name]
	if !ok {
		return Result{}, fmt.Errorf("unknown client %q", c.Name)
	}
	if k.check != nil {
		if err := k.check(c, t); err != nil {
			return Result{}, fmt.Errorf("%w: %w", ErrNotStarted, err)
		}
	}
	mount := c.Tools
	if t.Tools != nil {
		mount = *t.Tools
	}
	mounts, err := c.agentMounts(t, mount)
	if err != nil {
		return Result{}, err
	}
	hide, err := c.prepareState(ctx)
	if err != nil {
		return Result{}, err
	}
	switch {
	case t.OwnState:
		// Holds no sign-in to hide.
		if err := c.prepareOwnState(ctx, path.Base(t.Dir)); err != nil {
			return Result{}, err
		}
	case hide:
		mounts = append(mounts, hideLoginMount(c.Name, mount)...)
	}
	session := t.SessionID
	if session == "" && k.ownSession {
		session = newSessionID()
	}
	stdin := t.Prompt
	if k.stdin != nil {
		stdin = k.stdin(t)
	}
	var libs []string
	if k.libs {
		libs = mount.OpenCodeEnv
	}
	if t.Attachments != "" {
		mounts = append(mounts, "-v", t.Attachments+":"+workspace.AttachmentsPath+":ro")
	}
	if t.Outbox != "" {
		// Writable: the agent's files go to the app after the turn (CL-648).
		mounts = append(mounts, "-v", t.Outbox+":"+workspace.OutboxPath)
	}
	for _, s := range t.Skills {
		mounts = append(mounts, s.mount(workspace.SkillRepo, workspace.SkillsPath+"/"+s.Name)...)
	}
	if t.Library != "" {
		mounts = append(mounts, "-v", t.Library+":"+workspace.LibrarySkillsPath+":ro")
	}
	if k.skillMounts != nil {
		mounts = append(mounts, k.skillMounts(t)...)
	}
	// The calls are timed as their lines arrive, not by a clock inside the CLI.
	// shortcut: a line over the Environment's line limit never reaches
	// OnLine, so a call that line ends counts until the turn ends; hand the
	// timer such lines' start if reports show it.
	var cs calls
	began := time.Now()
	var limited func(string) bool
	if k.limited != nil {
		limited = k.limited()
	}
	runCtx, endTurn := context.WithCancel(ctx)
	defer endTurn()
	atLimit := false // set by onLine, read after Env.Run has returned
	var grace *time.Timer
	onLine := func(line string) {
		if strings.HasPrefix(line, "{") {
			k.timeLine(&cs, time.Now(), line)
			if limited != nil && limited(line) {
				if !atLimit {
					atLimit = true
					// Not at once: the CLI's result line, which follows
					// the limit message and holds the usage and cost
					// (CLR-459), ends the turn itself; the grace ends it
					// when the CLI never prints one.
					grace = time.AfterFunc(limitGrace, endTurn)
				} else {
					grace.Stop()
					endTurn()
				}
			}
		}
		if t.OnLine != nil {
			t.OnLine(line)
		}
	}
	out, err := c.Env.Run(runCtx, environment.Spec{
		Issue:     path.Base(t.Dir), // the clone is RunsPath/<REF>
		Dir:       t.Dir,
		Mounts:    mounts,
		Compose:   t.Compose,
		Env:       slices.Concat(mount.Env, libs, k.env(c, t), workspace.Identity(t.Author)),
		Cmd:       k.cmd(c, t, session),
		Stdin:     stdin,
		Timeout:   time.Duration(t.MaxMinutes) * time.Minute,
		Idle:      t.Idle,
		Allow:     k.hosts(c, t),
		AppAllow:  t.Allow,
		OpenHosts: t.OpenHosts,
		Gateway:   t.Gateway,
		OnLine:    onLine,
		OnStart:   t.OnStart,
	})
	if grace != nil {
		grace.Stop()
	}
	ended := time.Now()
	if err != nil {
		c.forgetState()
	}
	res := k.parse(out)
	if !sessionID.MatchString(res.SessionID) {
		res.SessionID = "" // a hook's or MCP server's, never one to resume or delete by (CLR-559)
	}
	res.SessionID = cmp.Or(res.SessionID, t.SessionID)
	res.Tail = environment.Tail(out)
	res.CommandSeconds, res.Commands = cs.report(began, ended)
	if atLimit && ctx.Err() == nil && res.HitUsageLimit {
		err = nil // the runner ended it, at the usage limit below
	}
	if err == nil && res.HitUsageLimit {
		err = text.Wrap(fmt.Errorf("%s: usage limit reached", c.Name), "usage_limit", text.Values{"client": c.Name})
	}
	if err == nil && res.HitTurnLimit {
		err = text.Wrap(fmt.Errorf("%s: stopped at the turn limit", c.Name), "turn_limit", text.Values{"client": c.Name})
	}
	if err == nil && res.SignedOut {
		// A client that exits 0 on a refused sign-in still fails the turn:
		// the credential is dead (CLR-424).
		err = text.Wrap(fmt.Errorf("%s: sign-in or key refused", c.Name), "signed_out", text.Values{"client": c.Name})
	}
	return res, err
}

// withToken ends a CLI's environment: the scoped token for agents with
// Cinderline access, and for a turn that does not read the repository's own
// instruction files without, which is what makes the CLI skip them.
func withToken(env []string, t Turn, without ...string) []string {
	if t.Token != "" {
		env = append(env, tokenVar+"="+t.Token)
	}
	if !t.readsRepository() {
		env = append(env, without...)
	}
	return env
}

// jsonLines are the lines of out that are a JSON object: stdout and stderr
// are mixed, so the rest is noise.
func jsonLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "{") && json.Valid([]byte(line)) {
			lines = append(lines, line)
		}
	}
	return lines
}

// agentMounts mounts the issue's clone dir, the repo volume that holds the
// objects the clone's alternates point at unless the clone is isolated, the
// client's state volume, or the issue's own folder of it, and the tools.
func (c *CLI) agentMounts(t Turn, tm tools.Mount) ([]string, error) {
	clone, err := workspace.CloneMounts(c.Project, t.Dir, t.Isolated)
	if err != nil {
		return nil, err
	}
	state := stateMounts(c.Project, c.Name, c.RunnerLogin)
	if t.OwnState {
		state = c.ownStateMounts(path.Base(t.Dir))
	}
	return slices.Concat(clone, state, tm.Args), nil
}

// stateMounts mounts the client's state volume of the project and, when
// runnerLogin, the runner's sign-in over its own: only into a container
// whose credential it is.
func stateMounts(project, client string, runnerLogin bool) []string {
	m := []string{"-v", StateVolume(project, client) + ":" + StatePath}
	if runnerLogin {
		m = append(m, signInMount("", client)...)
	}
	return m
}

// ownStateDir is the folder of a state volume with a folder per issue that
// keeps its client state apart: a comparison's entries and judges (decision
// 2026-12-22-own-client-state).
const ownStateDir = "own"

// ownStateMounts mounts issue ref's own folder of the state volume where
// other turns have the whole volume, and the sign-in the turn runs on, if it
// does. volume-nocopy as for a clone (workspace.CloneMounts).
func (c *CLI) ownStateMounts(ref string) []string {
	return append([]string{"--mount", "type=volume,src=" + StateVolume(c.Project, c.Name) + ",dst=" + StatePath + ",volume-subpath=" + ownStateDir + "/" + ref + ",volume-nocopy"}, c.ownSignInMount()...)
}

// ownSignInMount mounts the sign-in the CLI runs on, if it does, into a
// container that has not the project's whole state volume.
func (c *CLI) ownSignInMount() []string {
	switch {
	case c.RunnerLogin:
		return signInMount("", c.Name)
	case c.projectLogin():
		return signInMount(c.Project, c.Name)
	}
	return nil
}

// emptyStateMounts gives a container that runs client outside a turn an empty
// state folder, gone with the container, where a turn has the state volume:
// an agent can write that volume in any turn, and the CLIs run commands and
// take a proxy from the config on it (decision 2026-12-23-no-agent-state).
// Never a folder of the volume (ownStateDir), which an agent can write too. A
// tmpfs for each of the stateDirs as well: docker would make the folders
// above a sign-in's mount point for root.
func emptyStateMounts(client string) []string {
	var m []string
	for _, dir := range append([]string{""}, kinds[client].stateDirs...) {
		m = append(m, "--mount", "type=tmpfs,dst="+path.Join(StatePath, dir)+",tmpfs-mode=1777")
	}
	return m
}

// projectLogin reports whether the CLI runs on the project's own sign-in.
func (c *CLI) projectLogin() bool {
	return c.Credential == "" && !c.RunnerLogin && loginFiles[c.Name] != ""
}

// StateVolume is the name of the volume with one client's sessions, config
// dir and sign-in for a project. One per client, so a run can read only its
// own client's sign-in (decision 2026-11-11-audit-fixes).
func StateVolume(project, client string) string {
	return workspace.Volume(project, "state-"+client)
}

// prepareState runs PrepareState unless it succeeded before on this CLI, as
// it costs a container, about a second, and a run has many turns (CLR-260).
// hide: the CLI runs on a key and the project also has a sign-in, which its
// containers must not read (decision 2026-12-22-key-turn-hides-sign-in).
//
// shortcut: a sign-in made while a run is going stays readable to that run's
// key turns, until one fails; check before each turn if that matters.
func (c *CLI) prepareState(ctx context.Context) (hide bool, err error) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.prepared {
		return c.hideLogin, nil
	}
	if err := PrepareState(ctx, c.Exec, c.Project, c.Name); err != nil {
		return false, err
	}
	if c.Credential != "" {
		if hide, err = LoginExists(ctx, c.Exec, c.Project, c.Name); err != nil {
			return false, fmt.Errorf("sign-in to hide from a turn on a key: %w", err)
		}
	}
	c.prepared, c.hideLogin = true, hide
	return hide, nil
}

// ownStateMu is held while an own folder or a model list's sign-in is
// prepared: an entry's and a judge's run at once, and codexSignInMove must not
// run twice at a time.
var ownStateMu sync.Mutex

// prepareOwnState makes issue ref's own folder of the state volume, which
// prepareState made, as PrepareState does the volume's root. Before every
// turn, not once: tidying may have deleted it since the last.
func (c *CLI) prepareOwnState(ctx context.Context, ref string) error {
	root := `"/s/` + ownStateDir + `/$1"`
	script := "mkdir -p " + root + " && " + stateScript(c.Name, root)
	if c.Name == "codex" && c.projectLogin() {
		script += " && " + codexSignInMove
	}
	if err := c.inStateVolume(ctx, script, ref); err != nil {
		return fmt.Errorf("the issue's own client state: %w", err)
	}
	return nil
}

// inStateVolume runs script on the state volume at /s, with args as $1 and on,
// one at a time (ownStateMu).
func (c *CLI) inStateVolume(ctx context.Context, script string, args ...string) error {
	ownStateMu.Lock()
	defer ownStateMu.Unlock()
	_, err := c.Exec(ctx, nil, append([]string{"docker", "run", "--rm", "--network", "none", "-v", StateVolume(c.Project, c.Name) + ":/s", "--entrypoint", "sh", workspace.GitImage, "-c", script, "sh"}, args...)...)
	return err
}

// stateScript hands root, a state folder as the shell reads it, and the
// client's stateDirs in it to the agent user.
func stateScript(client, root string) string {
	script := "chown " + workspace.AgentUser + " " + root
	if dirs := strings.Join(kinds[client].stateDirs, " "); dirs != "" {
		script += " && cd " + root + " && mkdir -p " + dirs + " && chown " + workspace.AgentUser + " " + dirs
	}
	return script
}

// forgetState makes the next turn prepare the state volume again. After
// any failed turn: a volume removed meanwhile, which docker makes anew for
// root, or one the agent user cannot write, shows only as each CLI's own
// error text (CLR-260).
func (c *CLI) forgetState() {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.prepared = false
}

// PrepareState makes the client's state volume for the project, or for
// project "" the runner's sign-in volume without a label (LoginVolume), and
// hands its root and the client's stateDirs to the agent user: a new volume
// belongs to root, and the CLI writes its config dir and sessions in it.
// Running it again repairs the volume.
func PrepareState(ctx context.Context, x workspace.Exec, project, client string) error {
	vol := LoginVolume(project, client)
	var labels []string
	if project != "" {
		labels = workspace.Labels(project, "")
	}
	if _, err := x(ctx, nil, slices.Concat([]string{"docker", "volume", "create"}, labels, []string{vol})...); err != nil {
		return fmt.Errorf("state volume: %w", err)
	}
	if _, err := x(ctx, nil, "docker", "run", "--rm", "--network", "none", "-v", vol+":/s", "--entrypoint", "sh", workspace.GitImage, "-c", stateScript(client, "/s")); err != nil {
		return fmt.Errorf("state volume: %w", err)
	}
	return nil
}

// refName is what an issue ref may hold before it goes into a find pattern:
// no glob or path characters.
var refName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// sessionID is the shape of every client's session IDs: OpenCode's ses_ and
// 26 characters (at least 20, as a shorter one could be the start of
// several), the others' a UUID, of any version as Mistral Vibe's is random
// hex (read in 3.2.9). Any other value came from a hook or MCP server
// on the turn's output, and may be part of the name of a sign-in or of every
// session's folder (CLR-559).
var sessionID = regexp.MustCompile(`^([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|ses_[0-9A-Za-z]{20,})$`)

// DeleteSession removes a finished issue's client files from the project's
// state volumes: the issue's own folder (ownStateDir), every file or folder
// whose name holds session, if that is a sessionID, and Claude Code's folder
// for the issue's clone /runs/<ref>, which also holds its workers' sessions.
// Every client's volume is searched, as an issue's agents run on several
// clients, but only those that exist: mounting a missing volume would create
// it.
//
// shortcut: by name, so Gemini CLI's chat files (named by an ID prefix) and
// OpenCode's message parts or database rows stay; delete per client when
// those grow large.
func DeleteSession(ctx context.Context, x workspace.Exec, project, ref, session string) error {
	if !refName.MatchString(ref) {
		return fmt.Errorf("delete session: %q is not an issue ref", ref)
	}
	if !sessionID.MatchString(session) {
		session = "" // not an error: a note from before CLR-559 may hold one, and the rest must still go
	}
	out, err := x(ctx, nil, "docker", "volume", "ls", "--quiet", "--filter", "name="+StateVolume(project, ""))
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	existing := strings.Fields(out)
	argv := []string{"docker", "run", "--rm", "--network", "none"}
	for _, client := range slices.Sorted(maps.Keys(kinds)) {
		if vol := StateVolume(project, client); slices.Contains(existing, vol) {
			argv = append(argv, "-v", vol+":/s/"+client)
		}
	}
	if len(argv) == 5 {
		return nil
	}
	match := `-name "-runs-$1"`
	if session != "" {
		match = `\( ` + match + ` -o -name "*$2*" \)`
	}
	// -mindepth 2: never a volume's mount point itself.
	_, err = x(ctx, nil, append(argv, "--entrypoint", "sh", workspace.GitImage, "-c", `rm -rf -- /s/*/`+ownStateDir+`/"$1" && find /s -mindepth 2 `+match+` -prune -exec rm -rf -- {} +`, "sh", ref, session)...)
	return err
}

// StatePath is where the agent container mounts its client's state volume,
// which holds the client's sessions and config dir (decision
// 2026-11-05-runner-state-location, 0116).
const StatePath = "/state"

// tokenVar holds the run's scoped token in the agent container. The MCP
// config names it, so the token never appears in an argv (Claude Code
// expands ${VAR} in --mcp-config, checked with 2.1.316).
var tokenVar = strings.ToUpper(name.Name) + "_TOKEN"
