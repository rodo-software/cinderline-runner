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

	"github.com/rodo-software/cinderline-runner/internal/environment"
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
// 2026-11-30-runner-wide-credentials), and keeps one to the project's own.
const codexLoginWant = `mkdir -p "$CODEX_HOME" && { [ -e "$CODEX_HOME/auth.json" ] || rm -f "$CODEX_HOME/auth.json"; } && export PATH="/opt/cinderline/rg:$PATH" && exec "$0" "$@"`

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

// noSignIn is an Exec whose docker commands succeed, in a project without a
// sign-in: LoginExists finds none.
func noSignIn(_ context.Context, _ []string, argv ...string) (string, error) {
	if slices.Contains(argv, "test") {
		return "", exitCode(1)
	}
	return "", nil
}

type exitCode int

func (e exitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitCode) ExitCode() int { return int(e) }

// Decision 2026-12-22-key-turn-hides-sign-in: in a project with a sign-in of
// its own, a turn and a model list on a key or a setup-token get an empty file
// over it. A turn on a sign-in does not, nor does a project without one, and a
// check that fails runs no turn.
func TestKeyTurnHidesTheSignIn(t *testing.T) {
	const empty = "type=volume,src=tools,volume-subpath=complete,readonly"
	mount := tools.Mount{Args: listMount.Args, Empty: empty}
	broke := errors.New("docker broke")
	for _, tt := range []struct {
		name, client, cred string
		runner             bool
		login              error // of the check for the project's sign-in; nil: it has one
		want               string
	}{
		{"claude key", "claude", "sk-ant-api03-k", false, nil, "/state/claude/.credentials.json"},
		{"claude setup-token", "claude", "sk-ant-oat01-t", false, nil, "/state/claude/.credentials.json"},
		{"codex key", "codex", "sk-oa", false, nil, "/state/codex/auth.json"},
		{"claude key, no sign-in", "claude", "sk-ant-api03-k", false, exitCode(1), ""},
		{"codex key, no sign-in", "codex", "sk-oa", false, exitCode(1), ""},
		{"claude sign-in", "claude", "", false, nil, ""},
		{"codex sign-in", "codex", "", false, nil, ""},
		{"claude runner's sign-in", "claude", "", true, nil, ""},
		{"gemini key", "gemini", "AIza-k", false, nil, ""},
		{"check fails", "claude", "sk-ant-api03-k", false, broke, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			vendor(t, 200, `{"data":[]}`, &anthropicModels)
			vendor(t, 200, `{"models":[]}`, &googleModels)
			env := &environment.Fake{Runs: make([]environment.RunReply, 2)}
			var list []string
			checks := 0
			x := func(_ context.Context, _ []string, argv ...string) (string, error) {
				switch {
				case slices.Contains(argv, "test"):
					checks++
					return "", tt.login
				case slices.Contains(argv, "--user"):
					list = argv
				}
				return "", nil
			}
			newCLI := func() *CLI {
				return &CLI{Name: tt.client, Project: "CSR", Env: env, Exec: x, Credential: tt.cred, RunnerLogin: tt.runner, Tools: mount}
			}
			c := newCLI()
			for range 2 {
				if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); !errors.Is(err, tt.login) && tt.login == broke || err != nil && tt.login != broke {
					t.Fatalf("Run: %v", err)
				}
			}
			_, _, _ = newCLI().Models(context.Background(), "img:1") // only its argv matters here
			if tt.login == broke {
				if len(env.Calls()) != 0 || list != nil {
					t.Errorf("ran without knowing what to hide: %d turns, list %q", len(env.Calls()), list)
				}
				return
			}
			if checks > 2 {
				t.Errorf("%d checks for 2 turns and a list, want one per CLI", checks)
			}
			for what, argv := range map[string][]string{"turn 1": turnSpec(env.Calls()[0]).Mounts, "turn 2": turnSpec(env.Calls()[1]).Mounts, "list": list} {
				if argv == nil {
					t.Fatalf("%s: no container", what)
				}
				i := slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, empty) })
				if tt.want == "" && i >= 0 || tt.want != "" && (i < 1 || argv[i-1] != "--mount" || argv[i] != empty+",dst="+tt.want) {
					t.Errorf("%s: argv %q, want %q covered", what, argv, tt.want)
				}
			}
		})
	}
}
