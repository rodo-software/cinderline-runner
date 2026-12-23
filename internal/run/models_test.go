package run

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// modelServer answers GET /v1/models with body and status, and keeps the
// Authorization header it saw last.
func modelServer(t *testing.T, status int, body string) (*httptest.Server, func() string) {
	t.Helper()
	var mu sync.Mutex
	var auth string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		auth = r.Header.Get("Authorization")
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, func() string {
		mu.Lock()
		defer mu.Unlock()
		return auth
	}
}

const openAIList = `{"object":"list","data":[{"id":"llama3.1:8b","object":"model"},{"id":"qwen/qwen3-coder"}]}`

// Decision 2026-11-17-provider-models: the runner's providers are asked for
// their models, with the provider's key when it has one, and reported in
// the config's order.
func TestWatchReportsEachProvidersModels(t *testing.T) {
	keyed, keyedAuth := modelServer(t, 200, openAIList)
	open, openAuth := modelServer(t, 200, `{"data":[{"id":"gemma"}]}`)
	f := newFixture(t)
	if _, err := f.p.Secrets.Set(secrets.Runner, secrets.ProviderKey("studio"), "sk-studio"); err != nil {
		t.Fatal(err)
	}
	providers := []config.Provider{{Name: "studio", BaseURL: keyed.URL + "/v1/"}, {Name: "lan", BaseURL: open.URL + "/v1"}}
	m := &Models{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Watch(ctx, providers, false, f.p.Secrets, discard()); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.Get(false)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	want := []cinderline.ProviderModels{{Provider: "studio", Models: []string{"llama3.1:8b", "qwen/qwen3-coder"}, ModelsAge: age(0)}, {Provider: "lan", Models: []string{"gemma"}, ModelsAge: age(0)}}
	if got := m.Get(false); !slices.EqualFunc(got, want, equalModels) {
		t.Errorf("models = %+v, want %+v", got, want)
	}
	if keyedAuth() != "Bearer sk-studio" || openAuth() != "" {
		t.Errorf("authorization %q and %q, want the key only for studio", keyedAuth(), openAuth())
	}
	f.p.Models = m
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	if got := l.report().ProviderModels; !slices.EqualFunc(got, want, equalModels) {
		t.Errorf("report provider_models = %+v", got)
	}
}

// equalModels compares provider, models and whether there is an age.
func equalModels(a, b cinderline.ProviderModels) bool {
	return a.Provider == b.Provider && slices.Equal(a.Models, b.Models) && (a.ModelsAge == nil) == (b.ModelsAge == nil)
}

func age(n int) *int { return &n }

// sources are the model sources of the providers, as Watch makes them.
func sources(providers ...config.Provider) []modelSource {
	var s []modelSource
	for _, p := range providers {
		s = append(s, modelSource{provider: p.Name, url: ProviderURL(p.BaseURL, "models")})
	}
	return s
}

// A provider that answers with anything but a model list, or not in time,
// and never answered well has an empty list and no age; that is not an
// error of the runner's report.
func TestAProviderWithoutAModelListHasNoModels(t *testing.T) {
	defer func(d time.Duration) { modelsTimeout = d }(modelsTimeout)
	modelsTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)
	html, _ := modelServer(t, 200, "<html>not here</html>")
	array, _ := modelServer(t, 200, `[{"id":"x"}]`)
	refused, _ := modelServer(t, 401, openAIList)
	other, _ := modelServer(t, 200, `{"models":["x"]}`)
	for name, url := range map[string]string{"timeout": slow.URL, "html": html.URL, "array": array.URL, "401": refused.URL, "other": other.URL, "down": "http://127.0.0.1:1"} {
		m := &Models{}
		m.refresh(context.Background(), sources(config.Provider{Name: "p", BaseURL: url + "/v1"}), discard())
		if got := m.Get(false); len(got) != 1 || got[0].Provider != "p" || got[0].Models == nil || len(got[0].Models) != 0 || got[0].ModelsAge != nil {
			t.Errorf("%s: models = %+v, want p with an empty list and no age", name, got)
		}
	}
}

// A provider on the runner's own machine may be configured as
// host.docker.internal, which the host itself need not resolve.
func TestModelsURLReachesTheHostGatewayOnLoopback(t *testing.T) {
	for in, want := range map[string]string{
		"http://host.docker.internal:11434/v1":  "http://127.0.0.1:11434/v1/models",
		"http://host.docker.internal/v1/":       "http://127.0.0.1/v1/models",
		"https://provider.example:8080/api/v1/": "https://provider.example:8080/api/v1/models",
		"http://localhost:8080":                 "http://localhost:8080/models",
	} {
		if got := ProviderURL(in, "models"); got != want {
			t.Errorf("ProviderURL(%q) = %q, want %q", in, got, want)
		}
	}
	s, _ := modelServer(t, 200, openAIList)
	gateway := strings.Replace(s.URL, "127.0.0.1", "host.docker.internal", 1) + "/v1"
	m := &Models{}
	m.refresh(context.Background(), sources(config.Provider{Name: "local", BaseURL: gateway}), discard())
	if got := m.Get(false); len(got) != 1 || len(got[0].Models) != 2 {
		t.Errorf("models = %+v", got)
	}
}

// A slow provider never delays a poll: the report takes the last list
// while a fetch is still waiting.
func TestASlowProviderDoesNotDelayTheReport(t *testing.T) {
	asked, release := make(chan struct{}, 1), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-release
		_, _ = w.Write([]byte(openAIList))
	}))
	defer slow.Close()
	f := newFixture(t)
	last := []cinderline.ProviderModels{{Provider: "slow", Models: []string{"old"}, ModelsAge: age(0)}}
	f.p.Models = &Models{list: []modelList{{"slow", "", []string{"old"}, time.Now()}}}
	refreshed := make(chan struct{})
	go func() {
		f.p.Models.refresh(context.Background(), sources(config.Provider{Name: "slow", BaseURL: slow.URL}), discard())
		close(refreshed)
	}()
	<-asked
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	reported := make(chan []cinderline.ProviderModels)
	go func() { reported <- l.report().ProviderModels }()
	select {
	case got := <-reported:
		if !slices.EqualFunc(got, last, equalModels) {
			t.Errorf("report = %+v, want the last list", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("the report waited for the provider")
	}
	close(release)
	<-refreshed
	if got := l.report().ProviderModels; len(got) != 1 || len(got[0].Models) != 2 {
		t.Errorf("after the fetch: %+v", got)
	}
}

// Without providers the report has an empty list, never null.
func TestNoProvidersReportNoModels(t *testing.T) {
	var m *Models
	if got := m.Get(true); got == nil || len(got) != 0 {
		t.Errorf("models = %#v", got)
	}
}

// Decision 2026-11-24-model-lists: a provider that fails keeps its last good
// list, and its age grows from that fetch; a later good fetch replaces it.
func TestAFailedFetchKeepsTheLastGoodListAndItsAge(t *testing.T) {
	var mu sync.Mutex
	status := 200
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(openAIList))
	}))
	defer s.Close()
	src := sources(config.Provider{Name: "studio", BaseURL: s.URL})
	m := &Models{}
	m.refresh(context.Background(), src, discard())
	m.list[0].at = time.Now().Add(-25 * time.Minute) // fetched 25 minutes ago
	mu.Lock()
	status = 503
	mu.Unlock()
	m.refresh(context.Background(), src, discard())
	got := m.Get(false)
	if len(got) != 1 || len(got[0].Models) != 2 || got[0].ModelsAge == nil || *got[0].ModelsAge < 25*60 || *got[0].ModelsAge > 25*60+5 {
		t.Fatalf("after a failed fetch: %+v, want the last list about 1500 s old", got)
	}
	mu.Lock()
	status = 200
	mu.Unlock()
	m.refresh(context.Background(), src, discard())
	if got := m.Get(false); *got[0].ModelsAge > 5 {
		t.Errorf("after a good fetch the age is %d", *got[0].ModelsAge)
	}
}

// CLR-509: the Models of a newer config takes the last good lists of the
// servers that config still has, and a failed fetch then keeps each at its
// own server, also when the servers' order changed.
func TestKeepTakesTheListsOfTheServersStillInTheConfig(t *testing.T) {
	at := time.Now().Add(-25 * time.Minute)
	const down = "http://127.0.0.1:1/"
	old := &Models{list: []modelList{
		{"openrouter", "", []string{"or"}, at},
		{"gone", down + "gone", []string{"g"}, at},
		{"moved", down + "old", []string{"m"}, at},
		{"lan", down + "a", []string{"x", "y"}, at},
		{"lan", down + "b", []string{"y", "x"}, at},
		{"grown", down + "c", []string{"z"}, at},
	}}
	providers := []config.Provider{
		{Name: "lan", BaseURL: down + "b", More: []config.Server{{BaseURL: down + "a"}}},
		{Name: "grown", BaseURL: down + "c", More: []config.Server{{BaseURL: down + "new"}}},
		{Name: "moved", BaseURL: down + "new"},
	}
	m := &Models{}
	m.Keep(old, providers, false)
	want := []cinderline.ProviderModels{
		{Provider: "lan", Models: []string{"y", "x"}, ModelsAge: age(0)},
		{Provider: "grown", Models: []string{}}, // its new server has not answered yet
		{Provider: "moved", Models: []string{}},
	}
	check := func(when string) {
		t.Helper()
		got := m.Get(true)
		if !slices.EqualFunc(got, want, equalModels) {
			t.Fatalf("%s: models = %+v, want %+v", when, got, want)
		}
		if a := *got[0].ModelsAge; a < 25*60 || a > 25*60+5 {
			t.Errorf("%s: age %d, want about 1500", when, a)
		}
	}
	check("after the reload")
	var src []modelSource
	for _, p := range providers {
		for _, s := range p.Servers() {
			src = append(src, modelSource{provider: p.Name, server: s.BaseURL, url: ProviderURL(s.BaseURL, "models")})
		}
	}
	m.refresh(context.Background(), src, discard())
	check("after a failed fetch")

	m = &Models{}
	m.Keep(old, nil, true)
	if got := m.Get(true); len(got) != 1 || got[0].Provider != "openrouter" || !slices.Equal(got[0].Models, []string{"or"}) {
		t.Errorf("with an OpenRouter key: %+v, want its last list", got)
	}
}

// Decision 2026-11-24-model-lists: OpenRouter's models that take tools come
// first, asked without a key, and only a project with a usable OpenRouter
// key reports them.
func TestOpenRouterModelsGoToProjectsWithItsKey(t *testing.T) {
	var mu sync.Mutex
	var query, auth string
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		query, auth = r.URL.RawQuery, r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":[{"id":"z-ai/glm-5.2"},{"id":"deepseek/deepseek-v4-flash:free"}]}`))
	}))
	defer or.Close()
	studio, _ := modelServer(t, 200, openAIList)
	defer func(u string) { OpenRouterModels = u }(OpenRouterModels)
	OpenRouterModels = or.URL + "/api/v1/models?supported_parameters=tools"
	f := newFixture(t)
	m := &Models{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.Watch(ctx, []config.Provider{{Name: "studio", BaseURL: studio.URL + "/v1"}}, true, f.p.Secrets, discard())
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.Get(true)) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	want := []cinderline.ProviderModels{
		{Provider: "openrouter", Models: []string{"z-ai/glm-5.2", "deepseek/deepseek-v4-flash:free"}, ModelsAge: age(0)},
		{Provider: "studio", Models: []string{"llama3.1:8b", "qwen/qwen3-coder"}, ModelsAge: age(0)},
	}
	if got := m.Get(true); !slices.EqualFunc(got, want, equalModels) {
		t.Errorf("with the key: %+v", got)
	}
	if got := m.Get(false); !slices.EqualFunc(got, want[1:], equalModels) {
		t.Errorf("without the key: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if query != "supported_parameters=tools" || auth != "" {
		t.Errorf("asked with query %q and authorization %q", query, auth)
	}
	f.p.Models = m
	f.p.openRouter = true
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	if got := l.report().ProviderModels; len(got) != 2 || got[0].Provider != "openrouter" {
		t.Errorf("report provider_models = %+v", got)
	}
}

// serverSources are the model sources of one provider's servers, as Watch
// makes them (decision 2026-12-16-provider-servers).
func serverSources(name string, servers ...*httptest.Server) []modelSource {
	var s []modelSource
	for _, sv := range servers {
		s = append(s, modelSource{provider: name, server: sv.URL + "/v1", url: ProviderURL(sv.URL+"/v1", "models")})
	}
	return s
}

// Decision 2026-12-16-provider-servers (CLR-440): a provider offers the
// models that every one of its servers lists under the same id, in the first
// server's order.
func TestAProviderOffersTheModelsAllItsServersList(t *testing.T) {
	first, _ := modelServer(t, 200, `{"data":[{"id":"b"},{"id":"a"},{"id":"c"}]}`)
	second, _ := modelServer(t, 200, `{"data":[{"id":"a"},{"id":"b"},{"id":"d"}]}`)
	m := &Models{}
	m.refresh(context.Background(), serverSources("p", first, second), discard())
	got := m.Get(false)
	if len(got) != 1 || got[0].Provider != "p" || !slices.Equal(got[0].Models, []string{"b", "a"}) || got[0].ModelsAge == nil {
		t.Errorf("models = %+v, want p with b and a, in the first server's order", got)
	}
}

// Two servers with the same list report it once, with the older fetch's age,
// so the app's 40-minute rule holds for each server.
func TestTwoServersWithTheSameListReportItOnceWithTheOlderFetchsAge(t *testing.T) {
	s1, _ := modelServer(t, 200, openAIList)
	s2, _ := modelServer(t, 200, openAIList)
	m := &Models{}
	m.refresh(context.Background(), serverSources("p", s1, s2), discard())
	m.mu.Lock()
	m.list[1].at = time.Now().Add(-25 * time.Minute) // that server fetched 25 minutes ago
	m.mu.Unlock()
	got := m.Get(false)
	if len(got) != 1 || !slices.Equal(got[0].Models, []string{"llama3.1:8b", "qwen/qwen3-coder"}) || got[0].ModelsAge == nil || *got[0].ModelsAge < 25*60 || *got[0].ModelsAge > 25*60+5 {
		t.Errorf("models = %+v, want the list once with the older fetch's age about 1500 s", got)
	}
}

// A server that fails keeps its last good list, whose age grows, as a
// provider of one server does today; the provider's list is still the
// intersection, and its age the oldest of the servers'.
func TestAFailedServerKeepsItsLastGoodList(t *testing.T) {
	var mu sync.Mutex
	status := 200
	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(openAIList))
	}))
	defer s2.Close()
	s1, _ := modelServer(t, 200, openAIList)
	src := serverSources("p", s1, s2)
	m := &Models{}
	m.refresh(context.Background(), src, discard())
	m.mu.Lock()
	m.list[1].at = time.Now().Add(-10 * time.Minute)
	m.mu.Unlock()
	mu.Lock()
	status = 503
	mu.Unlock()
	m.refresh(context.Background(), src, discard())
	got := m.Get(false)
	if len(got) != 1 || !slices.Equal(got[0].Models, []string{"llama3.1:8b", "qwen/qwen3-coder"}) || got[0].ModelsAge == nil || *got[0].ModelsAge < 10*60 {
		t.Fatalf("after a failed server: %+v, want the last lists' intersection about 600 s old", got)
	}
}

// A model that only some servers list is logged once, not at every fetch,
// naming the provider, the model and the servers that lack it.
func TestAModelSomeServersLackIsLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	s1, _ := modelServer(t, 200, `{"data":[{"id":"x"},{"id":"y"}]}`)
	s2, _ := modelServer(t, 200, `{"data":[{"id":"y"}]}`)
	m := &Models{}
	src := serverSources("studio", s1, s2)
	m.refresh(context.Background(), src, log)
	m.refresh(context.Background(), src, log)
	logMu.Lock()
	defer logMu.Unlock()
	got := logs.String()
	if n := strings.Count(got, "model=x"); n != 1 {
		t.Errorf("model x logged %d times, want once:\n%s", n, got)
	}
	if !strings.Contains(got, "provider=studio") || !strings.Contains(got, "lacking="+s2.URL+"/v1\n") {
		t.Errorf("the log line lacks the provider or the server that lacks x:\n%s", got)
	}
}

// Watch asks each server of a provider with its own key.
func TestWatchAsksEachServerWithItsOwnKey(t *testing.T) {
	first, firstAuth := modelServer(t, 200, `{"data":[{"id":"qwen4"}]}`)
	second, secondAuth := modelServer(t, 200, `{"data":[{"id":"qwen4"}]}`)
	f := newFixture(t)
	pr := config.Provider{Name: "studio", BaseURL: first.URL + "/v1", More: []config.Server{{BaseURL: second.URL + "/v1"}}}
	for name, key := range map[secrets.Kind]string{secrets.ProviderKey("studio"): "sk-first", secrets.ServerKey(pr, second.URL+"/v1"): "sk-second"} {
		if _, err := f.p.Secrets.Set(secrets.Runner, name, key); err != nil {
			t.Fatal(err)
		}
	}
	m := &Models{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Watch(ctx, []config.Provider{pr}, false, f.p.Secrets, discard()); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.Get(false)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if got := m.Get(false); len(got) != 1 || !slices.Equal(got[0].Models, []string{"qwen4"}) {
		t.Errorf("models = %+v, want qwen4 once", got)
	}
	if firstAuth() != "Bearer sk-first" || secondAuth() != "Bearer sk-second" {
		t.Errorf("authorization %q and %q, want each server's own key", firstAuth(), secondAuth())
	}
}

// CLR-564: a server whose key cannot be read is not asked, never without its
// key, while the others are; a later round reads the key again.
func TestWatchReadsTheKeysAtEachRound(t *testing.T) {
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	defer func(d time.Duration) { ModelsEvery = d }(ModelsEvery)
	ModelsEvery = 20 * time.Millisecond
	var mu sync.Mutex
	var auths []string // of the requests to the server whose key fails
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		auths = append(auths, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(openAIList))
	}))
	defer locked.Close()
	open, _ := modelServer(t, 200, `{"data":[{"id":"gemma"}]}`)
	providers := []config.Provider{{Name: "studio", BaseURL: locked.URL + "/v1"}, {Name: "lan", BaseURL: open.URL + "/v1"}}
	sec := secrets.New(t.TempDir()) // its file stands in for what the keychain holds
	if _, err := sec.Set(secrets.Runner, secrets.ProviderKey("lan"), "sk-lan"); err != nil {
		t.Fatal(err)
	}
	m := &Models{Out: &ServerOut{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Watch(ctx, providers, false, sec, discard()); close(done) }()
	defer func() { cancel(); <-done }()
	wait := func(what string, studio int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := m.Get(false)
			if len(got) == 2 && len(got[0].Models) == studio && len(got[1].Models) == 1 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: models = %+v", what, got)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait("while the key cannot be read", 0)
	if _, err := sec.Set(secrets.Runner, secrets.ProviderKey("studio"), "sk-studio"); err != nil {
		t.Fatal(err)
	}
	wait("once it can", 2)
	mu.Lock()
	defer mu.Unlock()
	if slices.ContainsFunc(auths, func(a string) bool { return a != "Bearer sk-studio" }) {
		t.Errorf("asked with %q, want only with the key", auths)
	}
}

// Decision 2026-11-24-model-lists: each ready client but OpenCode lists its
// models; the report sends each list with its age, and a client that fails
// keeps its last good list while its age grows.
func TestClientsReportTheirLastGoodModelList(t *testing.T) {
	f := newFixture(t)
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready"}, {Name: "codex", State: "ready"}, {Name: "gemini", State: "missing_credential"}, {Name: "opencode", State: "ready"}}
	var asked []string
	answer := map[string][]string{"claude": {"claude-opus-5-5", "claude-sonnet-5-5"}, "codex": {}}
	f.p.listModels = func(_ context.Context, names []string) map[string][]string {
		asked = names
		return answer
	}
	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	if got := l.report().Clients; got[0].Models != nil || got[0].ModelsAge != nil {
		t.Errorf("before a list: %+v", got[0])
	}
	f.p.ListModels(context.Background())
	if !slices.Equal(asked, []string{"claude", "codex"}) {
		t.Errorf("asked %q, want the ready clients but opencode", asked)
	}
	got := l.report().Clients
	if !slices.Equal(got[0].Models, answer["claude"]) || got[0].ModelsAge == nil || *got[0].ModelsAge != 0 {
		t.Errorf("claude: %+v", got[0])
	}
	if got[1].Models == nil || len(got[1].Models) != 0 || got[1].ModelsAge == nil {
		t.Errorf("codex found none: %+v, want an empty list with an age", got[1])
	}
	if got[2].Models != nil || got[3].Models != nil || got[3].ModelsAge != nil {
		t.Errorf("gemini or opencode got a list: %+v %+v", got[2], got[3])
	}

	f.p.mu.Lock()
	f.p.models["claude"] = modelList{"claude", "", answer["claude"], time.Now().Add(-15 * time.Minute)}
	f.p.mu.Unlock()
	answer = map[string][]string{} // every client fails
	f.p.ListModels(context.Background())
	if got := l.report().Clients[0]; !slices.Equal(got.Models, []string{"claude-opus-5-5", "claude-sonnet-5-5"}) || *got.ModelsAge < 15*60 {
		t.Errorf("after a failed list: %+v, want the last list 15 minutes old", got)
	}
}
