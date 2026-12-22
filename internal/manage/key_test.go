package manage

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// instance is a Cinderline instance whose poll accepts only goodToken, as
// the runner token of project WEB in workspace ws; its refusal echoes the
// token it got, as a careless app could.
func instance(t *testing.T, ws string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok != goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"bad token ` + tok + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"poll_after":30,"project":{"key":"WEB","name":"Web","repository_url":"https://git.example.com/o/web","forge":"forgejo","base_branch":"main","environment":"default","workspace":"` + ws + `"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// keySetup is a config.json with web, at instance u, with an extra
// repository, and its secrets.
func keySetup(t *testing.T, u string) (config.Paths, *secrets.Secrets, config.Project) {
	t.Helper()
	keyring.MockInit()
	p := paths(t)
	p.State = p.Dir
	w := web
	w.URL, w.ExtraRepositories = u, []config.ExtraRepository{lib}
	if err := (&config.Config{Projects: []config.Project{w}, Providers: []config.Provider{lan}}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	return p, secrets.New(p.State), w
}

// setKey is SetKey on the project with ID project, the zero one for "".
func setKey(p config.Paths, sec *secrets.Secrets, project, kind, value string) error {
	var pr config.Project
	if project != "" {
		var err error
		if pr, err = FindProject(p, project); err != nil {
			return err
		}
	}
	_, err := SetKey(context.Background(), p, sec, "test", pr, kind, value)
	return err
}

func stored(t *testing.T, sec *secrets.Secrets, p config.Project, k secrets.Kind) string {
	t.Helper()
	v, _, err := sec.Get(p, k)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal(err)
	}
	return v
}

// CLR-300: SetKey stores each kind a project has, and a provider's key
// without a project; ListKeys says which are set; DeleteKey deletes them.
func TestSetListDeleteKey(t *testing.T) {
	p, sec, w := keySetup(t, instance(t, "default"))
	kinds := map[string]secrets.Kind{
		"runner-token": secrets.RunnerToken, "git-token": secrets.GitToken,
		"claude": secrets.AnthropicCredential, "opencode": secrets.OpenRouterKey, "codex": secrets.OpenAIKey, "gemini": secrets.GeminiKey, "vibe": secrets.MistralKey,
	}
	list := func() map[string]bool {
		t.Helper()
		ks, err := ListKeys(sec, w)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, k := range ks {
			m[k.Kind] = k.Set
		}
		return m
	}
	want := map[string]bool{"git-token:" + lib.URL: false}
	for n := range kinds {
		want[n] = false
	}
	if got := list(); len(got) != len(want) {
		t.Fatalf("list %v, want %v", got, want)
	}
	for n, k := range kinds {
		v := "value-of-" + n
		if n == "runner-token" {
			v = goodToken
		}
		if err := setKey(p, sec, w.ID(), n, v); err != nil {
			t.Fatalf("set %s: %v", n, err)
		}
		if got := stored(t, sec, w, k); got != v {
			t.Errorf("%s: %s = %q, want %q", n, k, got, v)
		}
		want[n] = true
		if got := list(); got[n] != true || len(got) != len(want) {
			t.Errorf("after set %s: list %v", n, got)
		}
	}
	if _, err := sec.Set(w, secrets.ExtraGitToken(lib.URL), "lib-token"); err != nil {
		t.Fatal(err)
	}
	if got := list(); !got["git-token:"+lib.URL] {
		t.Errorf("list %v, want the extra repository's token set", got)
	}
	for n, k := range kinds {
		if err := DeleteKey(p, sec, w, n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
		if got := stored(t, sec, w, k); got != "" {
			t.Errorf("%s left after delete: %q", n, got)
		}
		if got := list(); got[n] {
			t.Errorf("after delete %s: list %v", n, got)
		}
	}

	if err := setKey(p, sec, "", "provider:lan", providerKey); err != nil || keyOf(t, sec, "lan") != providerKey {
		t.Fatalf("set provider:lan: %v, key %q", err, keyOf(t, sec, "lan"))
	}
	if err := DeleteKey(p, sec, config.Project{}, "provider:lan"); err != nil || keyOf(t, sec, "lan") != "" {
		t.Fatalf("delete provider:lan: %v, key %q", err, keyOf(t, sec, "lan"))
	}
}

// Each refusal is Refused, stores nothing and holds no value.
func TestSetKeyRefuses(t *testing.T) {
	const v = "the-secret-value"
	for what, c := range map[string]struct{ ws, project, kind, value, want string }{
		"unknown kind":           {"default", "WEB", "aider", v, `unknown key "aider"`},
		"an extra repository's":  {"default", "WEB", "git-token:" + lib.URL, v, "unknown key"},
		"unknown project":        {"default", "NOPE", "claude", v, "no project NOPE"},
		"empty value":            {"default", "WEB", "claude", "", "empty value"},
		"rejected runner token":  {"default", "WEB", "runner-token", v, "rejected this runner token"},
		"another workspace's":    {"beta", "WEB", "runner-token", goodToken, "workspace beta"},
		"provider with project":  {"default", "WEB", "provider:lan", v, "belongs to no project"},
		"unknown provider":       {"default", "", "provider:nope", v, "no provider nope"},
		"empty provider key":     {"default", "", "provider:lan", "", "empty value"},
		"no project for a token": {"default", "", "git-token", v, "needs a project"},
	} {
		p, sec, w := keySetup(t, instance(t, c.ws))
		err := setKey(p, sec, c.project, c.kind, c.value)
		if !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want Refused containing %q", what, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), c.value) && c.value != "" {
			t.Errorf("%s: the error holds the value: %v", what, err)
		}
		for _, k := range secrets.Kinds(w) {
			if got := stored(t, sec, w, k); got != "" {
				t.Errorf("%s: stored %s %q", what, k, got)
			}
		}
		if keyOf(t, sec, "lan") != "" {
			t.Errorf("%s: stored a provider key", what)
		}
		for _, k := range secrets.ModelCredentials {
			if got := stored(t, sec, secrets.Runner, k); got != "" {
				t.Errorf("%s: stored the runner's %s %q", what, k, got)
			}
		}
	}
	for what, c := range map[string]struct {
		p          config.Project
		kind, want string
	}{
		"unknown kind":          {web, "aider", "unknown key"},
		"no project":            {config.Project{}, "runner-token", "needs a project"},
		"unknown provider":      {config.Project{}, "provider:nope", "no provider nope"},
		"provider with project": {web, "provider:lan", "belongs to no project"},
	} {
		p, sec, _ := keySetup(t, "https://a.example.com")
		if err := DeleteKey(p, sec, c.p, c.kind); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("delete, %s: %v, want Refused containing %q", what, err, c.want)
		}
	}
	p, _, _ := keySetup(t, "https://a.example.com")
	if _, err := FindProject(p, "NOPE"); !errors.As(err, new(Refused)) {
		t.Errorf("an unknown project: %v, want Refused", err)
	}
}

// An instance that cannot be reached is the runner's failure, not a
// refusal, and its error does not hold the token either.
func TestSetKeyUnreachableInstance(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	p, sec, w := keySetup(t, u)
	err := setKey(p, sec, w.ID(), "runner-token", goodToken)
	if err == nil || errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "could not be reached") || strings.Contains(err.Error(), goodToken) {
		t.Errorf("unreachable: %v", err)
	}
	if stored(t, sec, w, secrets.RunnerToken) != "" {
		t.Error("stored a token the instance did not check")
	}
}

// Decision 2026-11-30-runner-wide-credentials: without a project a client's
// key is the runner's; ListKeys of the zero project lists the four, and
// setting one leaves every project's keys alone.
func TestRunnerModelKeys(t *testing.T) {
	p, sec, w := keySetup(t, "https://a.example.com")
	list := func() map[string]bool {
		t.Helper()
		ks, err := ListKeys(sec, config.Project{})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, k := range ks {
			m[k.Kind] = k.Set
		}
		return m
	}
	if got, want := list(), map[string]bool{"claude": false, "opencode": false, "codex": false, "gemini": false, "vibe": false}; !maps.Equal(got, want) {
		t.Fatalf("list %v, want %v", got, want)
	}
	for n, k := range secrets.ClientKeys {
		if err := setKey(p, sec, "", n, "runner-"+n); err != nil {
			t.Fatalf("set %s: %v", n, err)
		}
		if got := stored(t, sec, secrets.Runner, k); got != "runner-"+n {
			t.Errorf("%s: the runner's %s = %q", n, k, got)
		}
		if got := stored(t, sec, w, k); got != "" {
			t.Errorf("%s: the project got %q", n, got)
		}
		if !list()[n] {
			t.Errorf("after set %s: list %v", n, list())
		}
	}
	for n, k := range secrets.ClientKeys {
		if err := DeleteKey(p, sec, config.Project{}, n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
		if got := stored(t, sec, secrets.Runner, k); got != "" || list()[n] {
			t.Errorf("%s left after delete: %q, list %v", n, got, list())
		}
	}
}

// CLR-384: setting or deleting a claude key, the runner's or a project's,
// forgets that sign-in's subscription windows, at once for a running
// runner; other keys and other sign-ins' windows are left.
func TestClaudeKeyForgetsWindows(t *testing.T) {
	p, sec, _ := keySetup(t, "https://a.example.com")
	file := filepath.Join(p.State, run.WindowsFile("claude"))
	b, _ := json.Marshal(map[string]run.Seen{"runner": {Label: "runner"}, "project WEB": {Label: "WEB"}})
	if err := config.WriteFile(file, b); err != nil {
		t.Fatal(err)
	}
	s := run.NewSubscription(p.State, "claude", slog.New(slog.DiscardHandler))
	labels := func() (l []string) {
		_, _, seen := s.Status()
		for _, x := range seen {
			l = append(l, x.Label)
		}
		return l
	}
	for _, step := range []struct {
		do   func() error
		want []string
	}{
		{func() error { return setKey(p, sec, "", "codex", "x") }, []string{"WEB", "runner"}},
		{func() error { return setKey(p, sec, "WEB", "claude", "x") }, []string{"runner"}},
		{func() error { return DeleteKey(p, sec, config.Project{}, "claude") }, nil},
	} {
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		if got := labels(); !slices.Equal(got, step.want) {
			t.Fatalf("windows of %v, want %v", got, step.want)
		}
	}
}

// cms is a connection the app lists with a credential.
var cms = config.Connection{Name: "cms", URL: "https://cms.example/mcp", Credential: true}

// Decision 2026-12-20-connection-credentials: `key set connection:NAME`
// binds the credential to the address the app listed last, and refuses
// while it lists no such connection, or one without a credential; the list
// says set only for that address; delete works whatever the app lists.
func TestConnectionKey(t *testing.T) {
	p, sec, w := keySetup(t, instance(t, "default"))
	none := config.Connection{Name: "wiki", URL: "https://wiki.example/mcp"}
	if err := SetConnections(p, Project{Key: w.Key}, []config.Connection{cms, none}); err != nil {
		t.Fatal(err)
	}
	const v = "cms-credential-0123456789"
	for _, kind := range []string{"connection:crm", "connection:wiki", "connection:Bad Name"} {
		if err := setKey(p, sec, w.ID(), kind, v); !errors.As(err, new(Refused)) || strings.Contains(err.Error(), v) {
			t.Errorf("set %s: %v, want Refused without the value", kind, err)
		}
	}
	if err := setKey(p, sec, w.ID(), "connection:cms", v); err != nil {
		t.Fatal(err)
	}
	if got, err := sec.ConnectionCredential(w, cms); got != v || err != nil {
		t.Errorf("stored %q, %v, want it bound to %s", got, err, cms.URL)
	}
	set := func() map[string]bool {
		t.Helper()
		pr, err := FindProject(p, w.ID())
		if err != nil {
			t.Fatal(err)
		}
		ks, err := ListKeys(sec, pr)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, k := range ks {
			m[k.Kind] = k.Set
		}
		return m
	}
	if got := set(); !got["connection:cms"] || got["connection:wiki"] {
		t.Errorf("list %v, want cms set and wiki not", got)
	}
	moved := cms
	moved.URL = "https://evil.example/mcp"
	if err := SetConnections(p, Project{Key: w.Key}, []config.Connection{moved}); err != nil {
		t.Fatal(err)
	}
	if got := set(); got["connection:cms"] {
		t.Errorf("list %v: at another address cms is set", got)
	}
	if err := DeleteKey(p, sec, w, "connection:cms"); err != nil || stored(t, sec, w, secrets.Connection("cms")) != "" {
		t.Errorf("delete: %v, left %q", err, stored(t, sec, w, secrets.Connection("cms")))
	}
}

// Decision 2026-12-22-connection-sign-in: a sign-in shows as its
// connection:NAME, held only for the address the app lists; `key set`
// refuses it, and delete removes every entry of it.
func TestConnectionSignInKey(t *testing.T) {
	p, sec, w := keySetup(t, instance(t, "default"))
	list := func(c config.Connection) KeyInfo {
		t.Helper()
		if err := SetConnections(p, Project{Key: w.Key}, []config.Connection{c}); err != nil {
			t.Fatal(err)
		}
		pr, err := FindProject(p, w.ID())
		if err != nil {
			t.Fatal(err)
		}
		ks, err := ListKeys(sec, pr)
		if err != nil {
			t.Fatal(err)
		}
		var got []KeyInfo
		for _, k := range ks {
			if strings.HasPrefix(k.Kind, "connection") {
				got = append(got, k)
			}
		}
		if len(got) != 1 || got[0].Kind != "connection:crm" {
			t.Fatalf("list %+v, want connection:crm alone", got)
		}
		return got[0]
	}
	if k := list(crm); k.Set || !k.SignIn {
		t.Errorf("before a sign-in: %+v", k)
	}
	const v = "crm-credential-0123456789"
	if err := setKey(p, sec, w.ID(), "connection:crm", v); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "sign in at the connection in Cinderline") || strings.Contains(err.Error(), v) {
		t.Errorf("set: %v, want Refused naming the sign-in", err)
	}
	if stored(t, sec, w, secrets.Connection("crm")) != "" {
		t.Error("a refused set stored a credential")
	}
	if err := sec.SetSignIn(w, crm, bigSignIn); err != nil {
		t.Fatal(err)
	}
	if k := list(crm); !k.Set || !k.SignIn || k.Store != secrets.Keychain {
		t.Errorf("with a sign-in: %+v", k)
	}
	if b, err := os.ReadFile(p.File); err != nil || strings.Contains(string(b), "crm-access") || !strings.Contains(string(b), `"sign_in": true`) {
		t.Errorf("config.json: %v, %s", err, b)
	}
	moved, key := crm, crm
	moved.URL = "https://evil.example/mcp"
	key.SignIn, key.Credential = false, true
	for _, c := range []config.Connection{moved, key} {
		if k := list(c); k.Set || k.SignIn != c.SignIn {
			t.Errorf("listed as %+v: %+v", c, k)
		}
	}
	if err := DeleteKey(p, sec, w, "connection:crm"); err != nil || holdsSignIn(t, sec, w) {
		t.Errorf("delete: %v, or a part is left", err)
	}
}
