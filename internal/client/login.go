package client

import (
	"context"
	"fmt"
	"slices"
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

// signInMount mounts the sign-in of client on LoginVolume(project, client)
// into a container whose credential it is and whose state folder is another:
// the runner's sign-in (project ""), or the project's for a turn with
// Turn.OwnState. The rest of the state (sessions, config, history) stays
// the container's own. For Claude Code its sign-in file, as a
// volume-subpath file mount over the place it reads it on its state volume:
// it writes a refreshed token to a temporary file and renames it over the
// old, which would replace a link with a private copy, while a rename onto a
// mount point fails and it then writes the file in place (read in Claude
// Code 2.1.326's bundle), so the refresh reaches every turn on that sign-in.
// Antigravity CLI gets the same file mount: it writes a refreshed token into
// the file in place, never by a rename (1.5.26: a refresh behind a fake token
// endpoint kept the file's inode). For Codex a folder at signInPath, which
// codexShell links to: the runner's whole volume, or the folder of the
// project's volume that codexSignInMove keeps the sign-in in.
func signInMount(project, client string) []string {
	vol := LoginVolume(project, client)
	switch {
	case client == "codex" && project == "":
		return []string{"-v", vol + ":" + signInPath}
	case client == "codex":
		return []string{"--mount", "type=volume,src=" + vol + ",dst=" + signInPath + ",volume-subpath=" + codexSignInDir}
	}
	return []string{"--mount", "type=volume,src=" + vol + ",dst=" + loginFiles[client] +
		",volume-subpath=" + strings.TrimPrefix(loginFiles[client], StatePath+"/")}
}

// hideLoginMount covers the project's sign-in of client with an empty file, in
// a container that runs on a key. Only for a sign-in that exists: Docker would
// make a missing file on the project's volume as the mount point, and Codex
// refused to sign in over an empty auth.json it could not write (0.179.0).
func hideLoginMount(client string, t tools.Mount) []string {
	return []string{"--mount", t.Empty + ",dst=" + loginFiles[client]}
}

// signInPath is where a container has the Codex sign-in it runs on when that
// is not on its own state folder (signInMount), and login's container the
// volume it saves a sign-in on (LoginArgv).
const signInPath = "/signin"

// LoginArgv returns the docker argv that runs the CLI's own sign-in in an
// interactive container that then saves it on LoginVolume: the project's, or
// for project "" the runner's. The runner itself never reads the credentials.
// The CLI starts on an empty state, as an agent may have written the project's:
// a BROWSER in Claude Code's settings.json ran, and it and a .env of Codex's
// chose the proxy of the sign-in (seen with 2.1.354 and 0.180.0; decision
// 2026-12-23-no-agent-state).
func LoginArgv(client, project, image string, t tools.Mount) ([]string, error) {
	prefix := slices.Concat([]string{
		"docker", "run", "--rm", "--init", "--interactive", "--tty",
		"--user", workspace.AgentUser,
	}, emptyStateMounts(client), []string{"-v", LoginVolume(project, client) + ":" + signInPath}, t.Args)
	for _, kv := range t.Env {
		prefix = append(prefix, "-e", kv)
	}

	switch client {
	case "claude":
		argv := append(prefix,
			"-e", claudeHome,
			image, "sh", "-c", loginShell(client),
			tools.Path+"/bin/claude", "auth", "login")
		return argv, nil

	case "codex":
		argv := append(prefix,
			"-e", codexHome,
			image, "sh", "-c", loginShell(client),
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
			image, "sh", "-c", agyHome+" && "+loginShell(client),
			agyBin, "acp", "--login")
		return argv, nil

	case "opencode":
		return nil, fmt.Errorf("OpenCode has no sign-in of its own here; its runs use the project's OpenRouter key, set with `add`")

	default:
		return nil, fmt.Errorf("%s has no sign-in of its own here; supported clients: claude, codex, agy", client)
	}
}

// loginShell runs the sign-in and, once it succeeded, saves its file on the
// volume at signInPath; one that fails or saves nothing keeps the old sign-in.
// It writes in place, not with cp, busybox's replaces the file: turns may have
// it mounted, and the project's Codex sign-in may be a link to the moved one
// (codexSignInMove). What it cannot write to it removes first: the empty file
// docker made for root as a mount point, and a link a turn on the runner's
// Codex sign-in left (codexShell), whose target is not on this volume.
func loginShell(client string) string {
	file := loginFiles[client]
	saved := signInPath + strings.TrimPrefix(file, StatePath)
	return `"$0" "$@" && { [ -s ` + file + ` ] || { echo "the sign-in saved no credentials" >&2; exit 1; }; } && umask 077 && ` +
		`{ [ -w ` + saved + ` ] || rm -f ` + saved + `; } && cat ` + file + ` > ` + saved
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
// as the mount point of Claude Code's runner's sign-in (signInMount).
// Codex's link to the runner's sign-in (codexShell) is none either: its
// target is not mounted here. A link to the project's own moved sign-in
// (codexSignInMove) is one.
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
