package run

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// scriptedExec returns scripted outputs per argv and records every call.
type scriptedReply struct {
	out string
	err error
}

type scriptedExec struct {
	mu      sync.Mutex
	replies map[string]scriptedReply
	calls   []string
}

func newScriptedExec() *scriptedExec {
	return &scriptedExec{replies: map[string]scriptedReply{}}
}

func (s *scriptedExec) add(argv []string, out string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies[strings.Join(argv, " ")] = scriptedReply{out, err}
}

func (s *scriptedExec) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	a := strings.Join(argv, " ")
	s.mu.Lock()
	s.calls = append(s.calls, a)
	s.mu.Unlock()
	// Exact match first
	s.mu.Lock()
	if r, ok := s.replies[a]; ok {
		s.mu.Unlock()
		return r.out, r.err
	}
	s.mu.Unlock()
	// Prefix match for calls with unknown hashes
	s.mu.Lock()
	for prefix, r := range s.replies {
		if strings.HasPrefix(a, prefix) {
			s.mu.Unlock()
			return r.out, r.err
		}
	}
	s.mu.Unlock()
	return "", errNotScripted
}

// exitCodeError implements the ExitCode() int interface used by code under test.
type exitCodeError int

func (e exitCodeError) Error() string { return "exit status " + itoa(int(e)) }
func (e exitCodeError) ExitCode() int { return int(e) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

var errNotScripted = errors.New("not scripted")

var testMount = tools.Mount{
	Args: []string{"-v", "cinderline-tools-test:/opt/cinderline:ro"},
	Env:  []string{"DISABLE_AUTOUPDATER=1"},
}

var testCfg = config.Project{URL: "https://test.example.com", Key: "TEST", Workspace: config.DefaultWorkspace, Repository: "https://git.example.com/o/r"}

func testDetect(ctx context.Context, exec workspace.Exec, sec *secrets.Secrets, cfg config.Project) []cinderline.ReportClient {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, _ := detectClients(ctx, exec, cfg, false, sec, "test-image", testMount, log)
	return got
}

// Test that all tests pass.
func TestDetectBinaryMissing(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"agy", "claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "", errors.New("not found"))
	}
	// Gemini needs different argv
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "", errors.New("not found"))
	// Vibe is in the volume only on glibc, with its Python.
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/vibe/python/bin/vibe", "--version"}, "", errors.New("not found"))

	got := testDetect(ctx, s.exec, sec, testCfg)
	if len(got) != 6 {
		t.Fatalf("got %d clients, want 6", len(got))
	}
	for _, rc := range got {
		if rc.State != "missing_binary" {
			t.Errorf("%s state = %q, want missing_binary", rc.Name, rc.State)
		}
	}
}

func TestDetectNoKeyAndNoLogin(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "2.1.316\n", nil)
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "0.67.0\n", nil)
	// Login file checks all return "not found" (test -s exits 1), the runner's too
	for name, file := range map[string]string{"claude": "/state/claude/.credentials.json", "codex": "/state/codex/auth.json"} {
		s.add([]string{"docker", "run", "--rm", "--network", "none", "-v", client.StateVolume("TEST", name) + ":/state", "--entrypoint", "test", workspace.GitImage, "-s", file}, "", exitCodeError(1))
		s.add([]string{"docker", "run", "--rm", "--network", "none", "-v", client.LoginVolume("", name) + ":/state", "--entrypoint", "test", workspace.GitImage, "-s", file}, "", exitCodeError(1))
	}

	got := testDetect(ctx, s.exec, sec, testCfg)

	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	for _, name := range []string{"claude", "codex", "gemini"} {
		if rc, ok := m[name]; ok {
			if rc.State != "missing_credential" {
				t.Errorf("%s = %s, want missing_credential", name, rc.State)
			}
		} else {
			t.Errorf("%s not found", name)
		}
	}
	// OpenCode has no login; without a key it is missing_credential too
	if rc, ok := m["opencode"]; ok {
		if rc.State != "missing_credential" {
			t.Errorf("opencode = %s, want missing_credential", rc.State)
		}
	} else {
		t.Error("opencode not found")
	}
}

func TestDetectKeyAnd200(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.OpenRouterKey, "sk-or-v1-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "1.0.0\n", nil)
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "0.1.0\n", nil)

	// OpenCode HTTP check returning 200 (exit 0)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", nil)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	// OpenCode has key + 200 -> ready
	if rc, ok := m["opencode"]; ok {
		if rc.State != "ready" {
			t.Errorf("opencode = %s, want ready", rc.State)
		}
		if rc.Version == nil || *rc.Version != "1.0.0" {
			t.Errorf("opencode version = %v, want 1.0.0", rc.Version)
		}
	} else {
		t.Error("opencode not found")
	}
}

func TestDetectKeyAnd401(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-api03-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "1.0.0\n", nil)
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "0.1.0\n", nil)

	// claude key check returning 401 (node exits 3 now)
	exit3 := exitCodeError(3)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", exit3)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["claude"]; ok {
		if rc.State != "invalid_credential" {
			t.Errorf("claude = %s, want invalid_credential", rc.State)
		}
	} else {
		t.Error("claude not found")
	}
}

func TestDetectKeyAndNetworkError(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-api03-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "1.0.0\n", nil)
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "0.1.0\n", nil)

	// claude key check: network error → ready (docker fails with non-3 exit)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", errors.New("docker: connection refused"))

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["claude"]; ok {
		if rc.State != "ready" {
			t.Errorf("claude = %s, want ready on network error", rc.State)
		}
	} else {
		t.Error("claude not found")
	}
}

// TestDetectLoginFileNoKey finds a login on the volume the project's ID
// names, as `login` and every run name it, even when its workspace or
// LocalID makes the ID differ from its key (CLR-199, CLR-206).
func TestDetectLoginFileNoKey(t *testing.T) {
	acme := testCfg
	acme.Workspace = "acme"
	renamed := testCfg
	renamed.LocalID = "OLD"
	for _, tc := range []struct {
		name string
		cfg  config.Project
	}{
		{"default workspace", testCfg},
		{"other workspace", acme},
		{"local ID differs from key", renamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			sec := secrets.New(t.TempDir())
			s := newScriptedExec()
			ctx := context.Background()
			for _, name := range []string{"claude", "codex", "opencode"} {
				s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "1.0.0\n", nil)
			}
			s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "0.1.0\n", nil)

			// Login files exist (test -s exits 0)
			for name, file := range map[string]string{"claude": "/state/claude/.credentials.json", "codex": "/state/codex/auth.json", "gemini": "/state/gemini/.gemini/oauth_creds.json"} {
				s.add([]string{"docker", "run", "--rm", "--network", "none", "-v", client.StateVolume(tc.cfg.ID(), name) + ":/state", "--entrypoint", "test", workspace.GitImage, "-s", file}, "", nil)
			}

			got := testDetect(ctx, s.exec, sec, tc.cfg)
			m := map[string]cinderline.ReportClient{}
			for _, rc := range got {
				m[rc.Name] = rc
			}
			// Gemini CLI's file from an earlier sign-in is none (decision
			// 2026-12-08-no-gemini-sign-in): not even checked.
			if rc := m["gemini"]; rc.State != "missing_credential" || slices.ContainsFunc(s.calls, func(call string) bool { return strings.Contains(call, "oauth_creds.json") }) {
				t.Errorf("gemini = %s, calls %v; want missing_credential, unchecked", rc.State, s.calls)
			}
			for _, name := range []string{"claude", "codex"} {
				mount := " -v " + client.StateVolume(tc.cfg.ID(), name) + ":/state "
				if !slices.ContainsFunc(s.calls, func(call string) bool { return strings.Contains(call, mount) }) {
					t.Errorf("%s login check did not mount %s; calls: %v", name, mount, s.calls)
				}
				if rc, ok := m[name]; ok {
					if rc.State != "ready" {
						t.Errorf("%s = %s, want ready", name, rc.State)
					}
				} else {
					t.Errorf("%s not found", name)
				}
			}
		})
	}
}

func TestDetectOpenCodeWithoutKey(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	s := newScriptedExec()
	ctx := context.Background()
	// OpenCode's binary is found
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/opencode", "--version"}, "1.0.0\n", nil)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["opencode"]; ok {
		if rc.State != "missing_credential" {
			t.Errorf("opencode = %s, want missing_credential", rc.State)
		}
	} else {
		t.Error("opencode not found")
	}
}

func TestDetectSkAntOatToken(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-oat-test123"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	// Only need claude binary version
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/claude", "--version"}, "2.1.316\n", nil)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["claude"]; ok {
		if rc.State != "ready" {
			t.Errorf("claude with sk-ant-oat = %s, want ready", rc.State)
		}
	} else {
		t.Error("claude not found")
	}
}

func TestDetectNoKeyInArgv(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.OpenRouterKey, "sk-or-v1-secret-value"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/opencode", "--version"}, "1.0.0\n", nil)

	got := testDetect(ctx, s.exec, sec, testCfg)
	// Check that no argv contains the key value
	s.mu.Lock()
	for _, call := range s.calls {
		if strings.Contains(call, "sk-or-v1-secret-value") {
			t.Errorf("key found in argv: %s", call)
		}
	}
	s.mu.Unlock()
	if len(got) != 6 {
		t.Fatalf("got %d clients", len(got))
	}
}

func TestDetectMountFailureAllMissingBinary(t *testing.T) {
	// When detectClients cannot get the tools mount, every client is
	// missing_binary. This is handled by the caller (NewProject's
	// closure or the daemon), not by detectClients itself, so this test
	// verifies the mount failure path.
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	s := newScriptedExec()
	ctx := context.Background()
	for _, name := range []string{"claude", "codex", "opencode"} {
		s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/" + name, "--version"}, "", errors.New("not found"))
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "--version"}, "", errors.New("not found"))

	got := testDetect(ctx, s.exec, sec, testCfg)
	for _, rc := range got {
		if rc.State != "missing_binary" {
			t.Errorf("%s = %s, want missing_binary", rc.Name, rc.State)
		}
	}
}

func TestDetectNodeExitCode1IsReady(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-api03-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/claude", "--version"}, "1.0.0\n", nil)

	// node exits with code 1 (uncaught error) → ready, not invalid_credential
	exit1 := exitCodeError(1)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", exit1)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["claude"]; ok {
		if rc.State != "ready" {
			t.Errorf("claude exit code 1 = %s, want ready", rc.State)
		}
	} else {
		t.Error("claude not found")
	}
}

func TestDetectNodeExitCode3IsInvalidCredential(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-api03-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/claude", "--version"}, "1.0.0\n", nil)

	exit3 := exitCodeError(3)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", exit3)

	got := testDetect(ctx, s.exec, sec, testCfg)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["claude"]; ok {
		if rc.State != "invalid_credential" {
			t.Errorf("claude exit code 3 = %s, want invalid_credential", rc.State)
		}
	} else {
		t.Error("claude not found")
	}
}

func TestDetectVersionInReport(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.OpenRouterKey, "sk-or-v1-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/opencode", "--version"}, "3.5.0\n", nil)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", nil)

	got := testDetect(ctx, s.exec, sec, testCfg)
	for _, rc := range got {
		if rc.Name == "opencode" {
			if rc.Version == nil || *rc.Version != "3.5.0" {
				t.Errorf("opencode version = %v, want 3.5.0", rc.Version)
			}
		}
	}
}

func TestDetectScriptNoKeyOrBaseURLValueInArgv(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	cfg := config.Project{URL: "https://test.example.com", Key: "TEST", OpenAIBaseURL: "https://custom.openai.com/v1", Repository: "https://git.example.com/o/r"}
	if _, err := sec.Set(cfg, secrets.OpenAIKey, "sk-custom-key"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/codex", "--version"}, "1.0.0\n", nil)
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", nil)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, _ := detectClients(ctx, s.exec, cfg, false, sec, "test-image", testMount, log)

	s.mu.Lock()
	for _, call := range s.calls {
		if strings.Contains(call, "https://custom.openai.com") {
			t.Errorf("base URL value found in argv: %s", call)
		}
	}
	s.mu.Unlock()
	if len(got) != 6 {
		t.Fatalf("got %d clients", len(got))
	}
}

func TestDetectMountOpenCodeEnvInKeyCheck(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	if _, err := sec.Set(testCfg, secrets.OpenRouterKey, "sk-or-v1-test"); err != nil {
		t.Fatal(err)
	}
	s := newScriptedExec()
	ctx := context.Background()
	openCodeMount := tools.Mount{
		Args:        []string{"-v", "cinderline-tools-test:/opt/cinderline:ro"},
		Env:         []string{"DISABLE_AUTOUPDATER=1"},
		OpenCodeEnv: []string{"LD_LIBRARY_PATH=/opt/cinderline/lib"},
	}
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/opencode", "--version"}, "1.0.0\n", nil)
	// The key check argv must carry -e LD_LIBRARY_PATH=/opt/cinderline/lib
	s.add([]string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "-e", "LD_LIBRARY_PATH=/opt/cinderline/lib", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}, "", nil)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, _ := detectClients(ctx, s.exec, testCfg, false, sec, "test-image", openCodeMount, log)
	m := map[string]cinderline.ReportClient{}
	for _, rc := range got {
		m[rc.Name] = rc
	}
	if rc, ok := m["opencode"]; ok {
		if rc.State != "ready" {
			t.Errorf("opencode = %s, want ready", rc.State)
		}
	} else {
		t.Error("opencode not found")
	}
}

// Detect reruns detection on every call (the hourly refresh) and keeps the
// result for the report.
func TestDetectRefreshes(t *testing.T) {
	p := &Project{shared: &shared{}}
	n := 0
	p.detect = func(context.Context) ([]cinderline.ReportClient, bool, error) {
		n++
		return []cinderline.ReportClient{{Name: "claude", State: "ready"}}, true, nil
	}
	p.Detect(context.Background())
	p.Detect(context.Background())
	if n != 2 || len(p.clients) != 1 || !p.openRouter {
		t.Errorf("detection ran %d times, kept %v; want 2 and the result", n, p.clients)
	}
}

// A detection that could not look, as its image or tools mount failed, keeps
// the last result, or without one reports every client missing; RetryDetect
// looks again until a detection could, and only then (CLR-609).
func TestADetectionThatCouldNotLook(t *testing.T) {
	good := []cinderline.ReportClient{{Name: "claude", State: "ready"}}
	var err error
	n := 0
	newProject := func() *Project {
		p := &Project{shared: &shared{}, Log: slog.New(slog.DiscardHandler)}
		p.detect = func(context.Context) ([]cinderline.ReportClient, bool, error) {
			n++
			if err != nil {
				return nil, false, err
			}
			return good, true, nil
		}
		return p
	}

	p := newProject()
	p.Detect(t.Context())
	p.RetryDetect(t.Context())
	if n != 1 {
		t.Errorf("%d detections after a good one and its retry round, want 1", n)
	}
	err = errors.New("no tools mount")
	p.Detect(t.Context())
	if !reflect.DeepEqual(p.clients, good) || !p.openRouter {
		t.Errorf("after a failed detection: %v, openrouter %v; want the last good result", p.clients, p.openRouter)
	}

	p = newProject()
	p.Detect(t.Context())
	if !reflect.DeepEqual(p.clients, allMissingBinary()) {
		t.Errorf("a first detection that failed: %v; want every client missing", p.clients)
	}
	n = 0
	p.RetryDetect(t.Context())
	err = nil
	p.RetryDetect(t.Context())
	p.RetryDetect(t.Context())
	if n != 2 || !reflect.DeepEqual(p.clients, good) || !p.openRouter {
		t.Errorf("%d retries, kept %v, openrouter %v; want 2 and the good result", n, p.clients, p.openRouter)
	}
}

// Decision 2026-11-17-local-model-providers: OpenCode is ready when its
// binary is there and at least one provider is usable, OpenRouter by a key
// not known to be invalid or one of the runner's providers; whether OpenRouter is
// usable is reported apart. Configured providers are not checked.
func TestDetectOpenCodeProviders(t *testing.T) {
	versionArgv := []string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "test-image", tools.Path + "/bin/opencode", "--version"}
	keyArgv := []string{"docker", "run", "--rm", "-v", "cinderline-tools-test:/opt/cinderline:ro", "-e", "DISABLE_AUTOUPDATER=1", "--user", workspace.AgentUser, "-e", "KEY", "-e", "URL", "-e", "HEADER", "-e", "PREFIX", "-e", "VERSION", "test-image", tools.Path + "/bin/node", "-e",
		keyScript}
	for _, tt := range []struct {
		name       string
		providers  bool
		key        string
		keyErr     error
		state      string
		openRouter bool
	}{
		{"key valid", false, "sk-or", nil, "ready", true},
		{"key invalid", false, "sk-or", exitCodeError(3), "invalid_credential", false},
		{"no key", false, "", nil, "missing_credential", false},
		{"providers only", true, "", nil, "ready", false},
		{"providers and an invalid key", true, "sk-or", exitCodeError(3), "ready", false},
		{"providers and a valid key", true, "sk-or", nil, "ready", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keyring.MockInit()
			sec := secrets.New(t.TempDir())
			if tt.key != "" {
				if _, err := sec.Set(testCfg, secrets.OpenRouterKey, tt.key); err != nil {
					t.Fatal(err)
				}
			}
			s := newScriptedExec()
			s.add(versionArgv, "1.19.5\n", nil)
			s.add(keyArgv, "", tt.keyErr)
			got, openRouter := detectClients(context.Background(), s.exec, testCfg, tt.providers, sec, "test-image", testMount, discard())
			i := slices.IndexFunc(got, func(c cinderline.ReportClient) bool { return c.Name == "opencode" })
			if i < 0 || got[i].State != tt.state || openRouter != tt.openRouter {
				t.Errorf("opencode = %+v, openrouter %v; want %s, %v", got, openRouter, tt.state, tt.openRouter)
			}
		})
	}
}

// Each client's key check runs the one keyScript; only the variables differ,
// and every one of them is set so docker never takes it from the runner.
func TestCheckKeyEnv(t *testing.T) {
	cfg := config.Project{OpenAIBaseURL: "https://custom.openai.com/v1/"}
	for _, tt := range []struct {
		name string
		want []string
	}{
		{"claude", []string{"KEY=k", "URL=https://api.anthropic.com/v1/models", "HEADER=x-api-key", "PREFIX=", "VERSION=2023-06-01"}},
		{"codex", []string{"KEY=k", "URL=https://custom.openai.com/v1/models", "HEADER=Authorization", "PREFIX=Bearer ", "VERSION="}},
		{"opencode", []string{"KEY=k", "URL=https://openrouter.ai/api/v1/key", "HEADER=Authorization", "PREFIX=Bearer ", "VERSION="}},
		{"gemini", []string{"KEY=k", "URL=https://generativelanguage.googleapis.com/v1beta/models", "HEADER=x-goog-api-key", "PREFIX=", "VERSION="}},
		{"vibe", []string{"KEY=k", "URL=https://api.mistral.ai/v1/models", "HEADER=Authorization", "PREFIX=Bearer ", "VERSION="}},
	} {
		var env, argv []string
		exec := func(_ context.Context, e []string, a ...string) (string, error) {
			env, argv = e, a
			return "", nil
		}
		if got := checkKey(context.Background(), exec, testMount, "test-image", tt.name, "k", cfg, discard()); got != "ready" {
			t.Errorf("%s: %s, want ready", tt.name, got)
		}
		if !slices.Equal(env, tt.want) {
			t.Errorf("%s env = %q, want %q", tt.name, env, tt.want)
		}
		if argv[len(argv)-1] != keyScript || slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "=k") }) {
			t.Errorf("%s argv = %q", tt.name, argv)
		}
	}
}
