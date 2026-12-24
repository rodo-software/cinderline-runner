package run

// Decision 2026-11-30-runner-wide-credentials: a turn's credential is the
// first that exists of the project's key, the project's sign-in, the
// runner's key and the runner's sign-in, in detection, the clients NewProject builds, their turns
// and redaction.

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// credCase is which of the four places hold a credential for every client,
// and where claude's turns get theirs: "project key", "project sign-in",
// "runner key", "runner sign-in" or "" for none.
type credCase struct {
	name                                        string
	projectKey, signIn, runnerKey, runnerSignIn bool
	want                                        string
}

var credCases = []credCase{
	{"none", false, false, false, false, ""},
	{"project key", true, false, false, false, "project key"},
	{"project sign-in", false, true, false, false, "project sign-in"},
	{"runner key", false, false, true, false, "runner key"},
	{"runner sign-in", false, false, false, true, "runner sign-in"},
	{"project key over runner key", true, false, true, false, "project key"},
	{"project sign-in over runner key", false, true, true, false, "project sign-in"},
	{"project key over runner sign-in", true, false, false, true, "project key"},
	{"project sign-in over runner sign-in", false, true, false, true, "project sign-in"},
	{"runner key over runner sign-in", false, false, true, true, "runner key"},
	{"project sign-in over the runner's", false, true, true, true, "project sign-in"},
	{"project key over all", true, true, true, true, "project key"},
}

// keyOnly says client name has no sign-in, only keys: OpenCode, Mistral Vibe
// and Gemini CLI (decision 2026-12-08-no-gemini-sign-in).
func keyOnly(name string) bool { return name == "opencode" || name == "vibe" || name == "gemini" }

// signInOnly says client name has no key, only sign-ins: Antigravity CLI
// (Willem on CLR-396, answer A).
func signInOnly(name string) bool { return name == "agy" }

// wantFor is where client name's credential comes from: claude's place,
// except that the keyOnly clients have no sign-in, the signInOnly ones no
// key, and only client.RunnerLogins have the runner's.
func (c credCase) wantFor(name string) string {
	w := c.want
	switch {
	case signInOnly(name) && c.signIn:
		return "project sign-in"
	case signInOnly(name) && c.runnerSignIn:
		return "runner sign-in"
	case signInOnly(name):
		return ""
	case keyOnly(name) && w == "project sign-in" && c.runnerKey:
		return "runner key"
	case keyOnly(name) && strings.HasSuffix(w, "sign-in"),
		w == "runner sign-in" && !slices.Contains(client.RunnerLogins, name):
		return ""
	}
	return w
}

// wantPlace is where wantFor says client name's credential comes from, as
// the runner API names the places for the signed_out outcome (CLR-424);
// "" for none.
func (c credCase) wantPlace(name string) string {
	return strings.NewReplacer(" ", "_", "-", "").Replace(c.wantFor(name))
}

// wantCred is the key c gives client name, as credSetup stored it; "" for a sign-in or none.
func (c credCase) wantCred(name string) string {
	switch c.wantFor(name) {
	case "project key":
		return "project-" + name + "-credential"
	case "runner key":
		return "runner-" + name + "-credential"
	}
	return ""
}

// wantKeyAccess is the key of client name's key access, as credSetup
// stored it: the project's, else the runner's; "" for a client without both
// kinds, or none.
func (c credCase) wantKeyAccess(name string) string {
	switch {
	case !bothKinds(name):
		return ""
	case c.projectKey:
		return "project-" + name + "-credential"
	case c.runnerKey:
		return "runner-" + name + "-credential"
	}
	return ""
}

// credExec answers each sign-in check (test -s) on the project's volumes as
// signedIn and on the runner's as runnerSignedIn, every other command with
// success and a version, and records each call with its env.
type credExec struct {
	signedIn, runnerSignedIn bool
	mu                       sync.Mutex
	calls                    [][]string // argv, then "|", then env
}

func (x *credExec) exec(_ context.Context, env []string, argv ...string) (string, error) {
	x.mu.Lock()
	x.calls = append(x.calls, slices.Concat(argv, []string{"|"}, env))
	x.mu.Unlock()
	if isLoginCheck(argv) {
		if runnerVolume(argv) && !x.runnerSignedIn || !runnerVolume(argv) && !x.signedIn {
			return "", exitCodeError(1)
		}
	}
	return "1.0.0\n", nil
}

func isLoginCheck(argv []string) bool {
	return slices.Contains(argv, "test") && slices.Contains(argv, "-s")
}

// runnerVolume says whether argv mounts one of the runner's sign-in volumes.
func runnerVolume(argv []string) bool {
	return strings.Contains(strings.Join(argv, " "), client.LoginVolume("", ""))
}

// loginChecks counts the sign-in checks made.
func (x *credExec) loginChecks() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	n := 0
	for _, c := range x.calls {
		if isLoginCheck(c) {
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
	return sec, &credExec{signedIn: c.signIn, runnerSignedIn: c.runnerSignIn}, state
}

func TestModelCredentialOrder(t *testing.T) {
	for _, c := range credCases {
		for _, name := range clientNames {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				sec, x, _ := credSetup(t, c)
				got, runnerLogin, place, err := modelCredential(context.Background(), x.exec, sec, testCfg, name)
				if err != nil {
					t.Fatal(err)
				}
				if want := c.wantCred(name); got != want {
					t.Errorf("credential %q, want %q", got, want)
				}
				if want := c.wantFor(name) == "runner sign-in"; runnerLogin != want {
					t.Errorf("runner's sign-in %v, want %v", runnerLogin, want)
				}
				// The place it names for the signed_out outcome (CLR-424).
				if want := c.wantPlace(name); place != want {
					t.Errorf("place %q, want %q", place, want)
				}
				// The sign-ins are checked only when they decide: no project key,
				// and a runner's key or a client that can have the runner's sign-in.
				canDecide := c.runnerKey && !keyOnly(name) || slices.Contains(client.RunnerLogins, name)
				if n, want := x.loginChecks(), (!c.projectKey || signInOnly(name)) && canDecide; (n > 0) != want {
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
	if got, _, _, err := modelCredential(context.Background(), fail, sec, testCfg, "claude"); err == nil || got != "" {
		t.Errorf("credential %q, err %v; want none and an error", got, err)
	}
	// Nor, without a runner's key, the runner's sign-in.
	sec, _, _ = credSetup(t, credCase{})
	if got, runnerLogin, _, err := modelCredential(context.Background(), fail, sec, testCfg, "claude"); err == nil || got != "" || runnerLogin {
		t.Errorf("credential %q, runner's sign-in %v, err %v; want none and an error", got, runnerLogin, err)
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
				if c.wantFor(rc.Name) == "" {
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
				// And Claude's and Codex's key access, the project's key else the
				// runner's, when it is not the one by the order (decision
				// 2026-12-14-key-and-sign-in-at-once).
				if v := c.wantKeyAccess(name); v != "" && v != c.wantCred(name) {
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
// other, a turn on a sign-in its sign-in hosts, and only a turn on the
// runner's sign-in that sign-in's mount.
func TestNewProjectCredentialOrder(t *testing.T) {
	for _, c := range credCases {
		t.Run(c.name, func(t *testing.T) {
			sec, x, state := credSetup(t, c)
			p, err := NewProject(t.Context(), testCfg, nil, sec, state, &environment.Docker{Project: testCfg.ID(), Exec: x.exec, Log: discard()}, discard())
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range clientNames {
				want := c.wantCred(name)
				cl, ok := p.Clients[name].(*client.CLI)
				if keyOnly(name) && want == "" {
					if ok {
						t.Errorf("%s built without a key or a provider", name)
					}
					continue
				}
				if !ok {
					t.Fatalf("%s not built", name)
				}
				if cl.Credential != want {
					t.Errorf("%s credential %q, want %q", name, cl.Credential, want)
				}
				// Decision 2026-12-08-codex-usage-limits: a Codex sign-in's windows are its slot's.
				if name == "codex" {
					wantAccount := ""
					switch {
					case want != "":
					case c.wantFor(name) == "runner sign-in":
						wantAccount = "runner"
					default:
						wantAccount = "project " + testCfg.ID()
					}
					if got := p.accounts[name]; got != wantAccount {
						t.Errorf("codex account %q, want %q", got, wantAccount)
					}
				}
				if runner := c.wantFor(name) == "runner sign-in"; cl.RunnerLogin != runner {
					t.Errorf("%s runner's sign-in %v, want %v", name, cl.RunnerLogin, runner)
				}
				// The place NewProject keeps for the signed_out outcome (CLR-424).
				if got, want := p.credKinds[name], c.wantPlace(name); got != want {
					t.Errorf("%s credential place %q, want %q", name, got, want)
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
				if got, want := runnerVolume(s.Mounts), c.wantFor(name) == "runner sign-in"; got != want {
					t.Errorf("%s turn mounts %q: the runner's sign-in %v, want %v", name, s.Mounts, got, want)
				}
				// Codex reaches the runner's sign-in by a link its turn makes;
				// Antigravity CLI links its MCP config and Gemini CLI its
				// settings file in every turn.
				if got, want := strings.Contains(strings.Join(s.Cmd, " "), "ln -sfn"), name == "codex" && c.wantFor(name) == "runner sign-in" || name == "agy" || name == "gemini"; got != want {
					t.Errorf("%s turn cmd %q: links the runner's sign-in %v, want %v", name, s.Cmd, got, want)
				}
			}
		})
	}
}

// The runner's key a turn uses is redacted wherever the runner writes.
func TestRunnerKeyRedacted(t *testing.T) {
	sec, x, _ := credSetup(t, credCase{runnerKey: true})
	if _, _, _, err := modelCredential(context.Background(), x.exec, sec, testCfg, "codex"); err != nil {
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
	// CLR-564: a key that could not be read may be there.
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	if !OpenRouterKeyed(secrets.New(t.TempDir()), []config.Project{testCfg}) {
		t.Error("a key that could not be read counts as none")
	}
}
