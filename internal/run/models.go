package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// The fetch of the providers' models (decisions 2026-11-17-provider-models
// and 2026-11-24-model-lists).
const maxModelsBody = 4 << 20 // a longer answer is not read as a model list

// ModelsEvery is how often, also each client's list (Project.ListModels); a variable so tests are quick.
var ModelsEvery = 10 * time.Minute

// modelsTimeout is how long one provider may take to answer; a variable so tests need not wait.
var modelsTimeout = 5 * time.Second

// OpenRouterModels is OpenRouter's public list of the models that take
// tools; a variable so tests can serve it.
var OpenRouterModels = "https://openrouter.ai/api/v1/models?supported_parameters=tools"

// Models are the model ids of the runner's providers, openrouter's too, as
// last fetched well, shared by every project's report. A nil *Models has none.
type Models struct {
	mu      sync.Mutex
	list    []modelList       // one entry per fetched server, openrouter first, then the config's order
	partial map[string]string // provider to the models some of its servers lack, as last logged
	// Out says which servers are left out, shared with the turns in flight
	// (ProviderTurns); nil leaves every server in.
	Out *ServerOut
}

// modelList is the last good fetch of one server's, provider's or client's
// models; ids nil and at zero: none yet.
type modelList struct {
	name   string   // the provider or client
	server string   // the fetch's server base URL, "" for OpenRouter and clients
	ids    []string // never changed once stored
	at     time.Time
}

// Get is the last good lists with their age, openrouter's only for a
// project whose OpenRouter key is usable; never nil. A provider's list is
// the models every one of its servers not left out lists (decision
// 2026-12-16-provider-servers); its age the oldest of those lists'. With
// every server left out, the provider reports as one dead provider does
// today: its last good lists, whose age grows.
func (m *Models) Get(openRouter bool) []cinderline.ProviderModels {
	out := []cinderline.ProviderModels{}
	if m == nil {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var order []string
	groups := map[string][]modelList{}
	for _, l := range m.list {
		if l.name == "openrouter" && !openRouter {
			continue
		}
		if _, ok := groups[l.name]; !ok {
			order = append(order, l.name)
		}
		groups[l.name] = append(groups[l.name], l)
	}
	for _, name := range order {
		ls := groups[name]
		if kept := m.keptLists(name, ls); len(kept) > 0 {
			ls = kept
		}
		pm := cinderline.ProviderModels{Provider: name, Models: []string{}}
		if ids, ok := sharedModels(ls); ok {
			pm.Models = ids
			oldest := ls[0].at
			for _, l := range ls[1:] {
				if l.at.Before(oldest) {
					oldest = l.at
				}
			}
			pm.ModelsAge = ageOf(oldest)
		}
		out = append(out, pm)
	}
	return out
}

// keptLists are the lists of provider's servers not left out; nil when
// every one is, or the lists name no server, and the provider then reports
// its last good lists, as one dead provider does today.
func (m *Models) keptLists(provider string, ls []modelList) []modelList {
	var kept []modelList
	for _, l := range ls {
		if l.server == "" || !m.Out.isOut(provider, l.server) {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(ls) {
		return nil
	}
	return kept
}

// sharedModels are the ids every list in ls has, in the first list's order;
// ok is false when one of the lists is not there yet (a server that has
// never answered well), for a provider then offers nothing.
func sharedModels(ls []modelList) ([]string, bool) {
	for _, l := range ls {
		if l.ids == nil {
			return nil, false
		}
	}
	ids := make([]string, 0, len(ls[0].ids))
	for _, id := range ls[0].ids {
		if slices.ContainsFunc(ls[1:], func(l modelList) bool { return !slices.Contains(l.ids, id) }) {
			continue
		}
		ids = append(ids, id)
	}
	return ids, true
}

// ageOf is the whole seconds since at.
func ageOf(at time.Time) *int {
	age := int(max(0, time.Since(at)/time.Second))
	return &age
}

// last is the last good list of provider's server, without ids when there is
// none yet. The caller holds m.mu.
func (m *Models) last(provider, server string) modelList {
	for _, l := range m.list {
		if l.name == provider && l.server == server {
			return l
		}
	}
	return modelList{name: provider, server: server}
}

// Keep takes over old's last good lists, with their age, of the servers that
// providers still have, and OpenRouter's when openRouter, so a reload loses
// none while a server does not answer (CLR-509). A server old has no list of
// gets an empty entry: its provider offers nothing until it is asked, as in
// sharedModels. Called before Watch; a nil old has none.
func (m *Models) Keep(old *Models, providers []config.Provider, openRouter bool) {
	if old == nil {
		return
	}
	old.mu.Lock()
	defer old.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if openRouter {
		m.list = append(m.list, old.last("openrouter", ""))
	}
	for _, p := range providers {
		for _, s := range p.Servers() {
			m.list = append(m.list, old.last(p.Name, s.BaseURL))
		}
	}
}

// modelSource is where one server's models are asked for, with the key of
// that server; server is its base URL as configured, for the log. err is why
// the key could not be read: the server is not asked, which is a failed fetch.
type modelSource struct {
	provider, server, url, key string
	err                        error
}

// Watch fetches the providers' models at once and then every ten minutes,
// until ctx is done, with OpenRouter's when a project has its key. Each
// server of a provider is asked with its own key (decision
// 2026-12-16-provider-servers), read again each time, as the keychain may
// fail for a moment (CLR-564). A poll never waits for it: the report takes
// the last lists.
func (m *Models) Watch(ctx context.Context, providers []config.Provider, openRouter bool, sec *secrets.Secrets, log *slog.Logger) {
	t := time.NewTicker(ModelsEvery)
	defer t.Stop()
	for {
		var sources []modelSource
		if openRouter {
			sources = append(sources, modelSource{provider: "openrouter", url: OpenRouterModels})
		}
		for _, p := range providers {
			for _, s := range p.Servers() {
				key, err := serverKey(sec, p, s.BaseURL)
				sources = append(sources, modelSource{p.Name, s.BaseURL, ProviderURL(s.BaseURL, "models"), key, err})
			}
		}
		m.refresh(ctx, sources, log)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// serverKey is the key of one of p's servers; a server without one has "".
func serverKey(sec *secrets.Secrets, p config.Provider, baseURL string) (string, error) {
	key, _, err := sec.Get(secrets.Runner, secrets.ServerKey(p, baseURL))
	if errors.Is(err, secrets.ErrNotFound) {
		return "", nil
	}
	return key, err
}

// refresh asks every server at once. A server that answers gets its new
// list; one that fails keeps its last good list, whose age grows, and is
// left out until a fetch answers again (decision 2026-12-16-provider-
// servers); a failure is a log line, never an error of the runner.
func (m *Models) refresh(ctx context.Context, sources []modelSource, log *slog.Logger) {
	got := make([]modelList, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Go(func() {
			ids, err := []string(nil), s.err
			if err == nil {
				ids, err = FetchModels(ctx, s.url, s.key)
			}
			if err != nil {
				if ctx.Err() == nil {
					log.Info("models of a provider not fetched", "provider", s.provider, "server", s.server, "err", err)
					// OpenRouter is not a server of a provider and is never
					// left out: as one dead provider it keeps its last list.
					if s.server != "" && m.Out.drop(s.provider, s.server) {
						log.Info("a server is left out", "provider", s.provider, "server", s.server, "err", err)
					}
				}
				return
			}
			if s.server != "" && m.Out.back(s.provider, s.server) {
				log.Info("a server is back", "provider", s.provider, "server", s.server)
			}
			got[i] = modelList{s.provider, s.server, ids, time.Now()}
		})
	}
	wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range sources {
		if got[i].ids == nil {
			got[i] = m.last(s.provider, s.server)
		}
	}
	m.list = got
	m.logPartial(sources, log)
}

// logPartial lists, once per change, each model that some of a provider's
// servers lack while others list it, naming the servers that lack it, so a
// naming difference is found without guessing (decision
// 2026-12-16-provider-servers). A provider of one server, or one whose
// servers have no list at all, says nothing.
func (m *Models) logPartial(sources []modelSource, log *slog.Logger) {
	var names []string
	byName := map[string][]int{}
	for i, s := range sources {
		if _, ok := byName[s.provider]; !ok {
			names = append(names, s.provider)
		}
		byName[s.provider] = append(byName[s.provider], i)
	}
	if m.partial == nil {
		m.partial = map[string]string{}
	}
	for _, name := range names {
		is := byName[name]
		if len(is) < 2 {
			continue
		}
		ls := make([]modelList, len(is))
		ss := make([]modelSource, len(is))
		for k, i := range is {
			ls[k], ss[k] = m.list[i], sources[i]
		}
		shared, ok := sharedModels(ls)
		if !ok {
			continue // a server has no list yet; it would lack every model
		}
		lacking := map[string][]string{} // model to the servers that lack it
		seen := map[string]bool{}
		for _, l := range ls {
			for _, id := range l.ids {
				if seen[id] {
					continue
				}
				seen[id] = true
				if slices.Contains(shared, id) {
					continue
				}
				for k, s := range ss {
					if !slices.Contains(ls[k].ids, id) {
						lacking[id] = append(lacking[id], s.server)
					}
				}
			}
		}
		if len(lacking) == 0 {
			delete(m.partial, name)
			continue
		}
		ids := slices.Sorted(maps.Keys(lacking))
		var key strings.Builder
		for _, id := range ids {
			fmt.Fprintf(&key, "%s=%s;", id, strings.Join(lacking[id], ","))
		}
		if key.String() == m.partial[name] {
			continue
		}
		m.partial[name] = key.String()
		for _, id := range ids {
			log.Info("a model is on only some of a provider's servers", "provider", name, "model", id, "lacking", strings.Join(lacking[id], ", "))
		}
	}
}

// FetchModels is the ids of an OpenAI-style model list at url, asked with
// the provider's key when it has one; never nil without an error.
func FetchModels(ctx context.Context, url, key string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, modelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("answered %s", resp.Status)
	}
	var list struct {
		Data *[]struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxModelsBody)).Decode(&list); err != nil {
		return nil, fmt.Errorf("not a model list: %w", err)
	}
	if list.Data == nil {
		return nil, errors.New("not a model list: no data")
	}
	ids := make([]string, 0, len(*list.Data))
	for _, d := range *list.Data {
		ids = append(ids, d.ID) // the report leaves out ids the app refuses
	}
	return ids, nil
}

// ProviderURL is the provider's endpoint path, such as "models", as the
// runner reaches it: from its own machine, where host.docker.internal need
// not resolve.
func ProviderURL(base, path string) string {
	raw := strings.TrimRight(base, "/") + "/" + path
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != environment.HostGateway {
		return raw
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}
