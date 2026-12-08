package client

// Acceptance tests for CSR-58: `cinderline login <client>` runs the CLI's own
// sign-in in an interactive container with the project's state volume at the
// client's config dir (review item 5: the docker argv per client).

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

var loginMount = tools.Mount{Args: []string{"-v", "tools:" + tools.Path + ":ro"}, Env: []string{"DISABLE_AUTOUPDATER=1"}}

func loginPrefix(project, client string) []string {
	return []string{
		"docker", "run", "--rm", "--interactive", "--tty",
		"--user", workspace.AgentUser,
		"-v", StateVolume(project, client) + ":" + StatePath,
		"-v", "tools:" + tools.Path + ":ro",
		"-e", "DISABLE_AUTOUPDATER=1",
	}
}

func TestLoginArgvClaude(t *testing.T) {
	got, err := LoginArgv("claude", "WEB", "img:1", loginMount)
	if err != nil {
		t.Fatal(err)
	}
	want := append(loginPrefix("WEB", "claude"),
		"-e", "CLAUDE_CONFIG_DIR="+StatePath+"/claude",
		"img:1", tools.Path+"/bin/claude", "auth", "login")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}
}

func TestLoginArgvCodex(t *testing.T) {
	got, err := LoginArgv("codex", "WEB", "img:1", loginMount)
	if err != nil {
		t.Fatal(err)
	}
	want := append(loginPrefix("WEB", "codex"),
		"-e", "CODEX_HOME="+StatePath+"/codex",
		"img:1", "sh", "-c", codexLoginWant,
		tools.Path+"/bin/codex", "login", "--device-auth")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}
}

// codexLoginWant removes a link to the runner's sign-in before codex login,
// which would follow it out of the volume (decision
// 2026-11-30-runner-wide-credentials).
const codexLoginWant = `mkdir -p "$CODEX_HOME" && { [ ! -L "$CODEX_HOME/auth.json" ] || rm "$CODEX_HOME/auth.json"; } && export PATH="/opt/cinderline/rg:$PATH" && exec "$0" "$@"`

// Decision 2026-11-30-runner-wide-credentials: codex login without a project
// signs in on the runner's sign-in volume and mounts nothing else, so a
// project's own login (TestLoginArgvCodex) never reaches the runner's.
func TestLoginArgvCodexRunner(t *testing.T) {
	got, err := LoginArgv("codex", "", "img:1", loginMount)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"docker", "run", "--rm", "--interactive", "--tty",
		"--user", workspace.AgentUser,
		"-v", "cinderline-signin-codex:" + StatePath,
		"-v", "tools:" + tools.Path + ":ro",
		"-e", "DISABLE_AUTOUPDATER=1",
		"-e", "CODEX_HOME=" + StatePath + "/codex",
		"img:1", "sh", "-c", codexLoginWant,
		tools.Path + "/bin/codex", "login", "--device-auth",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}
}

// OpenCode's login only stores provider API keys; its runs use the project's
// OpenRouter key from the keychain, so login refuses with a clear message.
func TestLoginArgvOpenCodeHasNoLogin(t *testing.T) {
	got, err := LoginArgv("opencode", "WEB", "img:1", loginMount)
	if err == nil || got != nil {
		t.Fatalf("argv %q, err %v; want nil argv and an error", got, err)
	}
	if !strings.Contains(err.Error(), "OpenRouter") {
		t.Errorf("error %q does not point at the OpenRouter key", err)
	}
}

func TestLoginArgvUnknownClient(t *testing.T) {
	if got, err := LoginArgv("cursor", "WEB", "img:1", loginMount); err == nil || got != nil {
		t.Fatalf("argv %q, err %v; want nil argv and an error", got, err)
	}
}

// Decision A on CSR-58: without a keychain credential the run sets no key, so
// Claude Code uses the login on the state volume.
func TestClaudeEnvWithoutCredentialUsesLogin(t *testing.T) {
	got := claudeEnv("", Turn{})
	if want := []string{"CLAUDE_CONFIG_DIR=" + StatePath + "/claude"}; !reflect.DeepEqual(got[:1], want) {
		t.Fatalf("env %q", got)
	}
	for _, kv := range got {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") || strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Errorf("env has %q; want no key so the stored login is used", kv)
		}
	}
}

func TestCodexEnvWithoutKeyUsesLogin(t *testing.T) {
	if got, want := codexEnv("", Turn{Token: "tok"}), []string{"CODEX_HOME=/state/codex", "CINDERLINE_TOKEN=tok"}; !reflect.DeepEqual(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
}

// Decision 2026-12-08-no-gemini-sign-in (Willem on CLR-394): Google no
// longer serves Gemini CLI on a Google account's sign-in, so `login gemini`,
// for a project or the runner, is refused and points to its key.
func TestLoginArgvGeminiRefused(t *testing.T) {
	for _, project := range []string{"WEB", ""} {
		got, err := LoginArgv("gemini", project, "img:1", loginMount)
		if got != nil || err == nil || !strings.Contains(err.Error(), "key set gemini") {
			t.Errorf("project %q: %q, %v; want no argv and the key command", project, got, err)
		}
	}
}

// Decision 2026-11-30-runner-wide-credentials: without a project, the
// sign-in runs, and is checked, on the runner's sign-in volume of the client,
// which carries no project label.
func TestLoginRunnerVolume(t *testing.T) {
	got, err := LoginArgv("claude", "", "img:1", loginMount)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"docker", "run", "--rm", "--interactive", "--tty",
		"--user", workspace.AgentUser,
		"-v", "cinderline-signin-claude:" + StatePath,
		"-v", "tools:" + tools.Path + ":ro",
		"-e", "DISABLE_AUTOUPDATER=1",
		"-e", "CLAUDE_CONFIG_DIR=" + StatePath + "/claude",
		"img:1", tools.Path + "/bin/claude", "auth", "login",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}

	var argv []string
	x := func(_ context.Context, _ []string, a ...string) (string, error) { argv = a; return "", nil }
	if ok, err := LoginExists(context.Background(), x, "", "claude"); !ok || err != nil {
		t.Errorf("exists: %v, %v", ok, err)
	}
	if want := []string{"docker", "run", "--rm", "--network", "none", "-v", "cinderline-signin-claude:/state", "--entrypoint", "test", workspace.GitImage, "-s", "/state/claude/.credentials.json"}; !reflect.DeepEqual(argv, want) {
		t.Errorf("check argv\n got %q\nwant %q", argv, want)
	}

	var calls [][]string
	x = func(_ context.Context, _ []string, a ...string) (string, error) {
		calls = append(calls, a)
		return "", nil
	}
	if err := PrepareState(context.Background(), x, "", "claude"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"docker", "volume", "create", "cinderline-signin-claude"}; len(calls) != 2 || !reflect.DeepEqual(calls[0], want) {
		t.Errorf("volume made with %q, want %q and no label", calls, want)
	}
	if !slices.Contains(calls[1], "cinderline-signin-claude:/s") || !slices.Contains(calls[1], "chown 1000:1000 /s && cd /s && mkdir -p claude && chown 1000:1000 claude") {
		t.Errorf("volume prepared with %q", calls[1])
	}
}

// TestLoginExists checks each client's sign-in file on its state volume of
// the project, and runs nothing for a client without a sign-in.
func TestLoginExists(t *testing.T) {
	for client, file := range map[string]string{
		"claude": "/state/claude/.credentials.json",
		"codex":  "/state/codex/auth.json",
	} {
		for _, tc := range []struct {
			err  error
			want bool
		}{{nil, true}, {exitCode(1), false}} {
			var argv []string
			x := func(_ context.Context, _ []string, a ...string) (string, error) { argv = a; return "", tc.err }
			got, err := LoginExists(context.Background(), x, "acme-WEB", client)
			if err != nil || got != tc.want {
				t.Errorf("%s, exec err %v: %v, %v; want %v, nil", client, tc.err, got, err, tc.want)
			}
			want := []string{"docker", "run", "--rm", "--network", "none", "-v", "cinderline-acme-WEB-state-" + client + ":/state", "--entrypoint", "test", workspace.GitImage, "-s", file}
			if !reflect.DeepEqual(argv, want) {
				t.Errorf("%s argv\n got %q\nwant %q", client, argv, want)
			}
		}
	}
	// docker itself failing is an error, not a missing login.
	x := func(context.Context, []string, ...string) (string, error) { return "", errors.New("no docker") }
	if got, err := LoginExists(context.Background(), x, "WEB", "codex"); got || err == nil {
		t.Errorf("docker failure: %v, %v; want false and an error", got, err)
	}
	// A Gemini CLI oauth_creds.json left by an earlier sign-in is none either.
	for _, c := range []string{"opencode", "gemini"} {
		x = func(context.Context, []string, ...string) (string, error) {
			t.Errorf("%s ran docker", c)
			return "", nil
		}
		if got, err := LoginExists(context.Background(), x, "WEB", c); got || err != nil {
			t.Errorf("%s: %v, %v; want false, nil", c, got, err)
		}
	}
}

type exitCode int

func (e exitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitCode) ExitCode() int { return int(e) }
