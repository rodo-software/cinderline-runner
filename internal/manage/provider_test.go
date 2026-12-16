package manage

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

const providerKey = "sk-provider-secret"

var lan = config.Provider{Name: "lan", BaseURL: "http://provider.example:8080/v1"}

// providerSetup is a config.json with web and the given providers, and its secrets.
func providerSetup(t *testing.T, ps ...config.Provider) (config.Paths, *secrets.Secrets) {
	t.Helper()
	keyring.MockInit()
	p := paths(t)
	p.State = p.Dir
	if err := (&config.Config{Projects: []config.Project{web}, Providers: ps}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	return p, secrets.New(p.State)
}

func providersOf(t *testing.T, p config.Paths) []config.Provider {
	t.Helper()
	cfg, err := config.Load(p.File)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Providers
}

func keyOf(t *testing.T, sec *secrets.Secrets, name string) string {
	t.Helper()
	v, _, err := sec.Get(secrets.Runner, secrets.ProviderKey(name))
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal(err)
	}
	return v
}

// CLR-299: AddProvider stores the provider and its key, runner-wide;
// RemoveProvider removes both.
func TestAddAndRemoveProvider(t *testing.T) {
	p, sec := providerSetup(t)
	store, err := AddProvider(p, sec, lan, providerKey)
	if err != nil || store == "" {
		t.Fatalf("AddProvider = %q, %v", store, err)
	}
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{lan}) {
		t.Fatalf("providers %v", got)
	}
	if v := keyOf(t, sec, "lan"); v != providerKey {
		t.Fatalf("key %q", v)
	}
	if err := RemoveProvider(p, sec, "lan"); err != nil {
		t.Fatal(err)
	}
	if got := providersOf(t, p); len(got) != 0 || keyOf(t, sec, "lan") != "" {
		t.Errorf("after remove: providers %v, key %q", got, keyOf(t, sec, "lan"))
	}
}

// An empty key stores none and deletes one left under the name, so it
// never goes to the new URL.
func TestAddProviderWithoutKeyDeletesAnOldOne(t *testing.T) {
	p, sec := providerSetup(t)
	if _, err := sec.Set(secrets.Runner, secrets.ProviderKey("lan"), "old-key"); err != nil {
		t.Fatal(err)
	}
	if store, err := AddProvider(p, sec, lan, ""); err != nil || store != "" {
		t.Fatalf("AddProvider = %q, %v", store, err)
	}
	if v := keyOf(t, sec, "lan"); v != "" {
		t.Errorf("old key %q left", v)
	}
}

// Each refusal is Refused, writes nothing and holds no key.
func TestAddProviderRefuses(t *testing.T) {
	for what, c := range map[string]struct {
		p    config.Provider
		want string
	}{
		"bad name":            {config.Provider{Name: "Lan", BaseURL: lan.BaseURL}, "provider name"},
		"openrouter":          {config.Provider{Name: "openrouter", BaseURL: lan.BaseURL}, "not openrouter"},
		"user info":           {config.Provider{Name: "x", BaseURL: "http://u:p@h:1/v1"}, "base URL"},
		"max_agents":          {config.Provider{Name: "x", BaseURL: lan.BaseURL, MaxAgents: 101}, "max_agents"},
		"lookahead alone":     {config.Provider{Name: "x", BaseURL: lan.BaseURL, Lookahead: 1}, "needs max_agents"},
		"duplicate":           {config.Provider{Name: "lan", BaseURL: "http://other:1/v1"}, "already has a provider lan"},
		"the web page's port": {config.Provider{Name: "x", BaseURL: "http://localhost:7420/v1"}, "web page's port"},
	} {
		p, sec := providerSetup(t, lan)
		_, err := AddProvider(p, sec, c.p, providerKey)
		if !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want Refused containing %q", what, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), providerKey) {
			t.Errorf("%s: the error holds the key: %v", what, err)
		}
		if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{lan}) || keyOf(t, sec, c.p.Name) != "" {
			t.Errorf("%s: providers %v, key %q; want nothing written", what, got, keyOf(t, sec, c.p.Name))
		}
	}
}

// SetProvider changes only what it is given, keeps the key, and says
// whether anything changed.
func TestSetProvider(t *testing.T) {
	p, sec := providerSetup(t, lan)
	if _, err := sec.Set(secrets.Runner, secrets.ProviderKey("lan"), providerKey); err != nil {
		t.Fatal(err)
	}
	yes, two, one := true, 2, 1
	if changed, err := SetProvider(p, "lan", &yes, &two, nil); err != nil || !changed {
		t.Fatalf("SetProvider = %v, %v", changed, err)
	}
	want := config.Provider{Name: "lan", BaseURL: lan.BaseURL, Free: true, MaxAgents: 2}
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{want}) {
		t.Fatalf("providers %v, want %v", got, want)
	}
	if changed, err := SetProvider(p, "lan", nil, nil, &one); err != nil || !changed {
		t.Fatalf("SetProvider lookahead = %v, %v", changed, err)
	}
	want.Lookahead = 1
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{want}) {
		t.Fatalf("providers %v, want %v", got, want)
	}
	if changed, err := SetProvider(p, "lan", &yes, nil, nil); err != nil || changed {
		t.Errorf("SetProvider to the same = %v, %v; want unchanged", changed, err)
	}
	if v := keyOf(t, sec, "lan"); v != providerKey {
		t.Errorf("key %q, want it kept", v)
	}
}

func TestSetProviderRefuses(t *testing.T) {
	zero, big := 0, 101
	for what, c := range map[string]struct {
		name                 string
		maxAgents, lookahead *int
		want                 string
	}{
		"nothing to set":    {"lan", nil, nil, "nothing to set"},
		"no such provider":  {"nope", &zero, nil, "no provider nope"},
		"max_agents":        {"lan", &big, nil, "max_agents"},
		"lookahead too big": {"lan", nil, &big, "lookahead"},
		"lookahead alone":   {"lan", &zero, nil, "needs max_agents"}, // lan has a lookahead
	} {
		withLookahead := lan
		withLookahead.MaxAgents, withLookahead.Lookahead = 1, 1
		p, _ := providerSetup(t, withLookahead)
		changed, err := SetProvider(p, c.name, nil, c.maxAgents, c.lookahead)
		if changed || !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, %v; want Refused containing %q", what, changed, err, c.want)
		}
		if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{withLookahead}) {
			t.Errorf("%s: providers %v; want them unchanged", what, got)
		}
	}
}

func TestRemoveProviderRefusesAnUnknownOne(t *testing.T) {
	p, sec := providerSetup(t, lan)
	if err := RemoveProvider(p, sec, "nope"); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "no provider nope") {
		t.Errorf("RemoveProvider = %v, want Refused", err)
	}
	if got := providersOf(t, p); len(got) != 1 {
		t.Errorf("providers %v", got)
	}
}

// serverKeyOf is the key of lan's server at url, "" for none.
func serverKeyOf(t *testing.T, sec *secrets.Secrets, pr config.Provider, url string) string {
	t.Helper()
	v, _, err := sec.Get(secrets.Runner, secrets.ServerKey(pr, url))
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal(err)
	}
	return v
}

// Decision 2026-12-16-provider-servers: a server is added with its own key,
// set by its URL, and removed with its key; the first one's removal makes
// the next the first, with its key; the last one goes only with the provider.
func TestProviderServers(t *testing.T) {
	p, sec := providerSetup(t, lan)
	if _, err := sec.Set(secrets.Runner, secrets.ProviderKey("lan"), providerKey); err != nil {
		t.Fatal(err)
	}
	const b, c = "http://b.example:8080/v1", "http://c.example:8080/v1"
	if store, err := AddServer(p, sec, "lan", config.Server{BaseURL: b, MaxAgents: 1}, "sk-b"); err != nil || store == "" {
		t.Fatalf("AddServer = %q, %v", store, err)
	}
	two := lan
	two.More = []config.Server{{BaseURL: b, MaxAgents: 1}}
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{two}) {
		t.Fatalf("providers %+v", got)
	}
	if serverKeyOf(t, sec, two, b) != "sk-b" || keyOf(t, sec, "lan") != providerKey {
		t.Fatal("keys not one per server")
	}
	for what, err := range map[string]error{
		"same URL":    func() error { _, err := AddServer(p, sec, "lan", config.Server{BaseURL: b}, ""); return err }(),
		"no provider": func() error { _, err := AddServer(p, sec, "nope", config.Server{BaseURL: c}, ""); return err }(),
		"lookahead alone": func() error {
			_, err := AddServer(p, sec, "lan", config.Server{BaseURL: c, Lookahead: 1}, "")
			return err
		}(),
		"set no server":    func() error { _, err := SetServer(p, "lan", c, nil, nil); return err }(),
		"set nothing":      func() error { _, err := SetServer(p, "lan", b, nil, nil); return err }(),
		"remove no server": RemoveServer(p, sec, "lan", c),
	} {
		if !errors.As(err, new(Refused)) {
			t.Errorf("%s: %v, want Refused", what, err)
		}
	}
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{two}) {
		t.Fatalf("a refusal wrote %+v", got)
	}

	n2, n1 := 2, 1
	if changed, err := SetServer(p, "lan", b, &n2, &n1); err != nil || !changed {
		t.Fatalf("SetServer = %v, %v", changed, err)
	}
	if changed, err := SetServer(p, "lan", b, &n2, nil); err != nil || changed {
		t.Errorf("SetServer to the same = %v, %v; want unchanged", changed, err)
	}
	if changed, err := SetServer(p, "lan", lan.BaseURL, &n1, nil); err != nil || !changed || providersOf(t, p)[0].MaxAgents != 1 {
		t.Errorf("SetServer on the first = %v, %v", changed, err)
	}

	if err := RemoveServer(p, sec, "lan", lan.BaseURL); err != nil {
		t.Fatal(err)
	}
	one := config.Provider{Name: "lan", BaseURL: b, MaxAgents: 2, Lookahead: 1}
	if got := providersOf(t, p); !reflect.DeepEqual(got, []config.Provider{one}) {
		t.Fatalf("after removing the first: %+v, want %+v", got, one)
	}
	if keyOf(t, sec, "lan") != "sk-b" || serverKeyOf(t, sec, two, b) != "" {
		t.Errorf("the second server's key did not become the provider's: %q", keyOf(t, sec, "lan"))
	}
	if err := RemoveServer(p, sec, "lan", b); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "remove-provider") {
		t.Errorf("removing the last server: %v, want refused", err)
	}

	if _, err := AddServer(p, sec, "lan", config.Server{BaseURL: c}, "sk-c"); err != nil {
		t.Fatal(err)
	}
	three := config.Provider{Name: "lan", BaseURL: b, More: []config.Server{{BaseURL: c}}}
	if err := RemoveServer(p, sec, "lan", c); err != nil || serverKeyOf(t, sec, three, c) != "" {
		t.Fatalf("RemoveServer = %v, key %q left", err, serverKeyOf(t, sec, three, c))
	}
	if _, err := AddServer(p, sec, "lan", config.Server{BaseURL: c}, "sk-c"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveProvider(p, sec, "lan"); err != nil {
		t.Fatal(err)
	}
	if keyOf(t, sec, "lan") != "" || serverKeyOf(t, sec, three, c) != "" {
		t.Error("RemoveProvider left a server's key")
	}
}

// key set provider:NAME@URL sets the key of that server of the provider;
// provider:NAME stays the first one's.
func TestServerKeyBySetKey(t *testing.T) {
	const b = "http://b.example:8080/v1"
	two := lan
	two.More = []config.Server{{BaseURL: b}}
	p, sec := providerSetup(t, two)
	if _, err := SetKey(context.Background(), p, sec, "test", config.Project{}, "provider:lan@"+b, "sk-b"); err != nil {
		t.Fatal(err)
	}
	if serverKeyOf(t, sec, two, b) != "sk-b" || keyOf(t, sec, "lan") != "" {
		t.Errorf("keys: server %q, first %q", serverKeyOf(t, sec, two, b), keyOf(t, sec, "lan"))
	}
	if err := DeleteKey(p, sec, config.Project{}, "provider:lan@"+b); err != nil || serverKeyOf(t, sec, two, b) != "" {
		t.Errorf("DeleteKey = %v", err)
	}
	if _, err := SetKey(context.Background(), p, sec, "test", config.Project{}, "provider:lan@http://nope/v1", "sk"); !errors.As(err, new(Refused)) {
		t.Errorf("an unknown server: %v, want Refused", err)
	}
}
