package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// RunnerLogins are the clients that can sign in once for the whole runner
// (decision 2026-11-30-runner-wide-credentials): every client with a sign-in.
var RunnerLogins = []string{"claude", "codex", "agy"}

// LoginVolume is the volume client's sign-in is on: the project's state
// volume of that client, or for project "" the runner's sign-in volume. That
// one holds only the sign-in and has no project label, so remove, recovery
// and session tidying never touch it; uninstall removes it by name.
func LoginVolume(project, client string) string {
	if project == "" {
		return name.Name + "-signin-" + client
	}
	return StateVolume(project, client)
}

// runnerLoginMount mounts the runner's sign-in of client into a container
// whose credential it is; the rest of the state volume (sessions, config,
// history) stays the project's own. For Claude Code its sign-in file, as a
// volume-subpath file mount over the place it reads it on its state volume:
// it writes a refreshed token to a temporary file and renames it over the
// old, which would replace a link with a private copy, while a rename onto a
// mount point fails and it then writes the file in place (read in Claude
// Code 2.1.326's bundle), so the refresh reaches every project. Antigravity
// CLI gets the same file mount: it writes a refreshed token into the file in
// place, never by a rename (1.5.26: a refresh behind a fake token endpoint
// kept the file's inode). For Codex the whole volume at runnerSignIn, which
// codexShell links to.
func runnerLoginMount(client string) []string {
	if client == "codex" {
		return []string{"-v", LoginVolume("", client) + ":" + runnerSignIn}
	}
	return []string{"--mount", "type=volume,src=" + LoginVolume("", client) + ",dst=" + loginFiles[client] +
		",volume-subpath=" + strings.TrimPrefix(loginFiles[client], StatePath+"/")}
}

// hideLoginMount covers the project's sign-in of client with an empty file, in
// a container that runs on a key. Only for a sign-in that exists: Docker would
// make a missing file on the project's volume as the mount point, and Codex
// refused to sign in over an empty auth.json it could not write (0.179.0).
func hideLoginMount(client string, t tools.Mount) []string {
	return []string{"--mount", t.Empty + ",dst=" + loginFiles[client]}
}

// runnerSignIn is where a container whose credential is the runner's
// sign-in has the runner's sign-in volume of Codex (runnerLoginMount).
const runnerSignIn = "/signin"

// LoginArgv returns the docker argv that runs the CLI's own sign-in in an
// interactive container with LoginVolume mounted: the project's, or for
// project "" the runner's. The credentials land on the volume; the runner
// never reads or copies them.
func LoginArgv(client, project, image string, t tools.Mount) ([]string, error) {
	prefix := []string{
		"docker", "run", "--rm", "--interactive", "--tty",
		"--user", workspace.AgentUser,
		"-v", LoginVolume(project, client) + ":" + StatePath,
	}
	prefix = append(prefix, t.Args...)
	for _, kv := range t.Env {
		prefix = append(prefix, "-e", kv)
	}

	switch client {
	case "claude":
		argv := append(prefix,
			"-e", claudeHome,
			image, tools.Path+"/bin/claude", "auth", "login")
		return argv, nil

	case "codex":
		argv := append(prefix,
			"-e", codexHome,
			image, "sh", "-c", codexLoginShell,
			tools.Path+"/bin/codex", "login", "--device-auth")
		return argv, nil

	case "gemini":
		// Google no longer serves Gemini CLI on a personal Google account's
		// sign-in (Code Assist for individuals, Google AI Pro and Ultra), so
		// the runner has none (Willem on CLR-394, answer B; decision
		// 2026-12-08-no-gemini-sign-in).
		return nil, fmt.Errorf("no Gemini CLI sign-in here: Google no longer serves Gemini CLI on a Google account's sign-in (Code Assist for individuals, Google AI Pro or Ultra); set a Gemini API key or a Vertex AI key with `%s key set gemini` instead", name.Name)

	case "agy":
		// acp --login prints the Google sign-in link, takes the code pasted
		// back, saves the token and exits, without a model turn.
		argv := append(prefix,
			image, "sh", "-c", agyHome+` && exec "$0" "$@"`,
			agyBin, "acp", "--login")
		return argv, nil

	case "opencode":
		return nil, fmt.Errorf("OpenCode has no sign-in of its own here; its runs use the project's OpenRouter key, set with `add`")

	default:
		return nil, fmt.Errorf("%s has no sign-in of its own here; supported clients: claude, codex, agy", client)
	}
}

// loginFiles are where each CLI's own sign-in leaves its credentials on its
// state volume, under the config dirs of claudeHome and codexHome and
// Antigravity CLI's agyGemini. Without D-Bus, as in a container, Antigravity
// CLI keeps its token in this file, not in a keyring. Gemini CLI's
// oauth_creds.json from an earlier sign-in is ignored: no sign-in.
var loginFiles = map[string]string{
	"claude": StatePath + "/claude/.credentials.json",
	"codex":  StatePath + "/codex/auth.json",
	"agy":    agyGemini + "/antigravity-cli/antigravity-oauth-token",
}

// LoginExists reports whether the client's sign-in file is on LoginVolume,
// the project's or for project "" the runner's; false for a client without a
// sign-in. An empty file is none: Docker leaves one on the project's volume
// as the mount point of Claude Code's runner's sign-in
// (runnerLoginMount).
// Codex's link to the runner's sign-in (codexShell) is none either: its
// target is not mounted here.
func LoginExists(ctx context.Context, x workspace.Exec, project, client string) (bool, error) {
	file := loginFiles[client]
	if file == "" {
		return false, nil
	}
	_, err := x(ctx, nil, "docker", "run", "--rm", "--network", "none",
		"-v", LoginVolume(project, client)+":"+StatePath,
		"--entrypoint", "test", workspace.GitImage, "-s", file)
	return workspace.ExitedZero(err)
}
