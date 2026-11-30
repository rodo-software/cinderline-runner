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
var RunnerLogins = []string{"claude", "codex", "gemini"}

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
// history) stays the project's own. For Claude Code and Gemini CLI their
// sign-in file, as a volume-subpath file mount over the place they read it
// on their state volume: both write a refreshed token to a temporary file
// and rename it over the old, which would replace a link with a private
// copy, while a rename onto a mount point fails and both then write the
// file in place (read in Claude Code 2.1.326's bundle, and in Gemini CLI
// 0.67.0's and 0.71.1's cacheCredentials), so the refresh reaches every
// project. For Codex the whole volume at runnerSignIn, which codexShell
// links to. Gemini CLI also gets the whole volume there, read-only, for the
// cached Google account geminiShell copies.
func runnerLoginMount(client string) []string {
	if client == "codex" {
		return []string{"-v", LoginVolume("", client) + ":" + runnerSignIn}
	}
	m := []string{"--mount", "type=volume,src=" + LoginVolume("", client) + ",dst=" + loginFiles[client] +
		",volume-subpath=" + strings.TrimPrefix(loginFiles[client], StatePath+"/")}
	if client == "gemini" {
		m = append(m, "-v", LoginVolume("", client)+":"+runnerSignIn+":ro")
	}
	return m
}

// runnerSignIn is where a container whose credential is the runner's
// sign-in has the runner's sign-in volume of Codex and Gemini CLI
// (runnerLoginMount).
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
		// headless Gemini CLI refuses a manual sign-in, so the login starts the
		// interactive CLI with the Google login preselected.
		for _, kv := range t.OpenCodeEnv {
			prefix = append(prefix, "-e", kv)
		}
		argv := append(prefix,
			"-e", geminiHome,
			image, "sh", "-c", geminiShell(`'{"security":{"auth":{"selectedType":"oauth-personal"}}}'`, false),
			tools.Path+"/bin/node", tools.Path+"/gemini/bundle/gemini.js")
		return argv, nil

	case "opencode":
		return nil, fmt.Errorf("OpenCode has no sign-in of its own here; its runs use the project's OpenRouter key, set with `add`")

	default:
		return nil, fmt.Errorf("%s has no sign-in of its own here; supported clients: claude, codex, gemini", client)
	}
}

// loginFiles are where each CLI's own sign-in leaves its credentials on its
// state volume, under the config dirs of claudeHome, codexHome and geminiHome.
var loginFiles = map[string]string{
	"claude": StatePath + "/claude/.credentials.json",
	"codex":  StatePath + "/codex/auth.json",
	"gemini": StatePath + "/gemini/.gemini/oauth_creds.json",
}

// LoginExists reports whether the client's sign-in file is on LoginVolume,
// the project's or for project "" the runner's; false for a client without a
// sign-in. An empty file is none: Docker leaves one on the project's volume
// as the mount point of Claude Code's and Gemini CLI's runner's sign-in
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
