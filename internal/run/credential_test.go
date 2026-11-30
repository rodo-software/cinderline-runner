package run

// Decision 2026-11-30-runner-wide-credentials: a turn's credential is the
// first that exists of the project's key, the project's sign-in and the
// runner's key, in detection, the clients NewProject builds, their turns
// and redaction.

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// credCase is which of the places hold a credential for every client.
type credCase struct {
	name                          string
	projectKey, signIn, runnerKey bool
	want                          string // "project", "runner" or "": the sign-in or none; OpenCode has no sign-in
}

var credCases = []credCase{
	{"none", false, false, false, ""},
	{"project key", true, false, false, "project"},
	{"project sign-in", false, true, false, ""},
	{"runner key", false, false, true, "runner"},
	{"project key over runner key", true, false, true, "project"},
	{"project sign-in over runner key", false, true, true, "runner for opencode"},
	{"project key over all", true, true, true, "project"},
}

// wantCred is the value c gives client name, as credSetup stored it.
func (c credCase) wantCred(name string) string {
	switch {
	case c.want == "project":
		return "project-" + name + "-credential"
	case c.want == "runner" || c.want == "runner for opencode" && name == "opencode":
		return "runner-" + name + "-credential"
	}
	return ""
}

// credExec answers each sign-in check (test -f) as signedIn, every other
// command with success and a version, and records each call with its env.
type credExec struct {
	signedIn bool
	mu       sync.Mutex
	calls    [][]string // argv, then "|", then env
}

func (x *credExec) exec(_ context.Context, env []string, argv ...string) (string, error) {
	x.mu.Lock()
	x.calls = append(x.calls, slices.Concat(argv, []string{"|"}, env))
	x.mu.Unlock()
	if slices.Contains(argv, "test") && slices.Contains(argv, "-f") && !x.signedIn {
		return "", exitCodeError(1)
	}
	return "1.0.0\n", nil
}

// loginChecks counts the sign-in checks made.
func (x *credExec) loginChecks() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	n := 0
	for _, c := range x.calls {
		if slices.Contains(c, "test") && slices.Contains(c, "-f") {
			n++
		}
	}
	return n
}

// credSetup stores c's keys for every client, the git token, and returns
// the secrets and an exec that finds c's sign-in.
func credSetup(t *testing.T, c credCase) (*secrets.Secrets, *credExec, string) {
	t.Helper()
	keyring.MockInit()
	state := t.TempDir()
	sec := secrets.New(state)
	if _, err := sec.Set(testCfg, secrets.GitToken, "git-token-value"); err != nil {
		t.Fatal(err)
	}
	for name, k := range secrets.ClientKeys {
		if c.projectKey {
			if _, err := sec.Set(testCfg, k, "project-"+name+"-credential"); err != nil {
				t.Fatal(err)
			}
		}
		if c.runnerKey {
			if _, err := sec.Set(secrets.Runner, k, "runner-"+name+"-credential"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return sec, &credExec{signedIn: c.signIn}, state
}

func TestModelCredentialOrder(t *testing.T) {
	for _, c := range credCases {
		for name := range secrets.ClientKeys {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				sec, x, _ := credSetup(t, c)
				got, err := modelCredential(context.Background(), x.exec, sec, testCfg, name)
				if err != nil {
					t.Fatal(err)
				}
				if want := c.wantCred(name); got != want {
					t.Errorf("credential %q, want %q", got, want)
				}
				// The sign-in is checked only when it decides: no project key, a runner's key.
				if n, want := x.loginChecks(), c.runnerKey && !c.projectKey && name != "opencode"; (n > 0) != want {
					t.Errorf("%d sign-in checks, want any: %v", n, want)
				}
			})
		}
	}
}

// A sign-in check that fails is an error, never the runner's key: it
// must not bill the runner's account for a project that may be signed in.
func TestModelCredentialSignInCheckFails(t *testing.T) {
	sec, _, _ := credSetup(t, credCase{runnerKey: true})
	fail := func(context.Context, []string, ...string) (string, error) { return "", errNotScripted }
	if got, err := modelCredential(context.Background(), fail, sec, testCfg, "claude"); err == nil || got != "" {
		t.Errorf("credential %q, err %v; want none and an error", got, err)
	}
}

// Detection checks each client with the credential its turns get, reports
// it ready, and OpenRouter usable when OpenCode has a key by the order.
func TestDetectCredentialOrder(t *testing.T) {
	for _, c := range credCases {
		t.Run(c.name, func(t *testing.T) {
			sec, x, _ := credSetup(t, c)
			got, openRouter := detectClients(context.Background(), x.exec, testCfg, false, sec, "test-image", testMount, discard())
			for _, rc := range got {
				want := "ready"
				if c.wantCred(rc.Name) == "" && (!c.signIn || rc.Name == "opencode") {
					want = "missing_credential"
				}
				if rc.State != want {
					t.Errorf("%s = %s, want %s", rc.Name, rc.State, want)
				}
			}
			if want := c.wantCred("opencode") != ""; openRouter != want {
				t.Errorf("openRouter %v, want %v", openRouter, want)
			}
			// Each key check got the client's credential by the order, and no other.
			var checked []string
			for _, call := range x.calls {
				if slices.Contains(call, keyScript) {
					for _, e := range call {
						if v, ok := strings.CutPrefix(e, "KEY="); ok {
							checked = append(checked, v)
						}
					}
				}
			}
			var want []string
			for _, name := range clientNames {
				if v := c.wantCred(name); v != "" {
					want = append(want, v)
				}
			}
			slices.Sort(checked)
			slices.Sort(want)
			if !slices.Equal(checked, want) {
				t.Errorf("keys checked %q, want %q", checked, want)
			}
		})
	}
}

// NewProject gives each client the credential by the order, which its
// model list and its turns use: a turn's container gets that one and no
// other, and a turn on the sign-in its sign-in hosts.
func TestNewProjectCredentialOrder(t *testing.T) {
	for _, c := range credCases {
		t.Run(c.name, func(t *testing.T) {
			sec, x, state := credSetup(t, c)
			p, err := NewProject(testCfg, nil, sec, state, &environment.Docker{Project: testCfg.ID(), Exec: x.exec, Log: discard()}, discard())
			if err != nil {
				t.Fatal(err)
			}
			for name := range secrets.ClientKeys {
				want := c.wantCred(name)
				cl, ok := p.Clients[name].(*client.CLI)
				if name == "opencode" && want == "" {
					if ok {
						t.Errorf("opencode built without a key or a provider")
					}
					continue
				}
				if !ok {
					t.Fatalf("%s not built", name)
				}
				if cl.Credential != want {
					t.Errorf("%s credential %q, want %q", name, cl.Credential, want)
				}
				env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
				cl.Env = env // before any turn: the CLI is not shared yet
				_, _ = cl.Run(context.Background(), client.Turn{Dir: "/runs/TEST-1", MaxTurns: 1})
				calls := env.Calls()
				if len(calls) != 1 {
					t.Fatalf("%s: %d turns", name, len(calls))
				}
				s := calls[0].Args[0].(environment.Spec)
				all := strings.Join(s.Env, "\n")
				for other := range secrets.ClientKeys {
					for _, v := range []string{"project-" + other + "-credential", "runner-" + other + "-credential"} {
						if strings.Contains(all, v) != (v == want) {
							t.Errorf("%s turn env holds %s: %v, want %v", name, v, strings.Contains(all, v), v == want)
						}
					}
				}
				if name == "claude" && slices.Contains(s.Allow, "console.anthropic.com:443") != (want == "") {
					t.Errorf("claude turn hosts %q with credential %q", s.Allow, want)
				}
			}
		})
	}
}

// The runner's key a turn uses is redacted wherever the runner writes.
func TestRunnerKeyRedacted(t *testing.T) {
	sec, x, _ := credSetup(t, credCase{runnerKey: true})
	if _, err := modelCredential(context.Background(), x.exec, sec, testCfg, "codex"); err != nil {
		t.Fatal(err)
	}
	if got := redact.String("key runner-codex-credential leaked"); strings.Contains(got, "runner-codex-credential") {
		t.Errorf("redacted %q", got)
	}
}

// The runner fetches OpenRouter's models once a project has its key, its
// own or the runner's, and not for a runner's key without a project.
func TestOpenRouterKeyed(t *testing.T) {
	other := testCfg
	other.Key = "OTHER"
	for _, c := range []struct {
		name            string
		projects        []config.Project
		project, runner bool
		want            bool
	}{
		{"no key", []config.Project{testCfg, other}, false, false, false},
		{"a project's", []config.Project{other, testCfg}, true, false, true},
		{"the runner's", []config.Project{testCfg}, false, true, true},
		{"the runner's, no project", nil, false, true, false},
	} {
		keyring.MockInit()
		sec := secrets.New(t.TempDir())
		if c.project {
			if _, err := sec.Set(testCfg, secrets.OpenRouterKey, "sk-or-project"); err != nil {
				t.Fatal(err)
			}
		}
		if c.runner {
			if _, err := sec.Set(secrets.Runner, secrets.OpenRouterKey, "sk-or-runner"); err != nil {
				t.Fatal(err)
			}
		}
		if got := OpenRouterKeyed(sec, c.projects); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
