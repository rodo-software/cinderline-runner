package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"strconv"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// maxBody is the largest JSON body a write route reads.
const maxBody = 64 << 10

// configRoutes adds the config's read route and its write routes to mux, of
// the page on port.
func configRoutes(mux *http.ServeMux, port int, h *Handlers) {
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		cfg, err := manage.Load(h.Paths)
		if err != nil {
			h.writeError(w, err)
			return
		}
		c, err := withTokens(cfg, h.Secrets)
		if err != nil {
			h.writeError(w, err)
			return
		}
		// claude_seen and codex_seen; null: no window seen yet.
		answer := map[string]any{
			"config":      c,
			"web_on":      cfg.WebOn(),
			"web_addr":    cfg.WebAddr(),
			"auto_update": cfg.AutoUpdateOn(),
			"defaults": map[string]any{ // what applies when the config sets none
				"memory":              config.DefaultMemory,
				"max_parallel_runs":   config.Project{}.Parallel(0),
				"transcript_days":     config.DefaultTranscriptDays,
				"transcript_max_size": config.DefaultTranscriptSize,
				"keep_sessions_for":   config.DefaultKeepSessionsFor,
				"min_free_disk":       config.DefaultMinFreeDisk,
			},
		}
		for _, client := range config.LimitClients {
			var seen []run.Seen
			if sub := h.Subscriptions[client]; sub != nil {
				_, _, seen = sub.Status()
			}
			answer[client+"_seen"] = seen
		}
		writeJSON(w, answer)
	})
	// Of the whole runner, or of a project or a provider (CLR-454).
	writeRoute(mux, "PUT /api/settings/host-policy", h, func(_ *http.Request, b struct {
		manage.Project
		Provider string `json:"provider"`
		Policy   string `json:"policy"`
	}) error {
		// "" clears a project's or a provider's own; the runner-wide one is
		// always one of the three.
		if b.Policy == "" && b.Key == "" && b.Provider == "" {
			return manage.Refused{Err: errNoPolicy}
		}
		return manage.SetHostPolicy(h.Paths, b.Project, b.Provider, b.Policy)
	})
	writeRoute(mux, "PUT /api/settings/auto-update", h, func(_ *http.Request, b struct {
		On *bool `json:"on"`
	}) error {
		if b.On == nil {
			return manage.Refused{Err: errors.New("on must be true or false")}
		}
		return manage.SetAutoUpdate(h.Paths, *b.On)
	})
	// "" takes it from Cinderline (decision 2026-12-10-page-language).
	writeRoute(mux, "PUT /api/settings/language", h, func(_ *http.Request, b struct {
		Value string `json:"value"`
	}) error {
		return manage.SetWebLanguage(h.Paths, b.Value)
	})
	writeRoute(mux, "PUT /api/settings/memory", h, func(_ *http.Request, b struct {
		manage.Project
		Value string `json:"value"`
	}) error {
		return manage.SetMemory(h.Paths, b.Project, b.Value)
	})
	// "" clears it: told from the repository's host (decision 2026-12-08-runner-owns-repository).
	writeRoute(mux, "PUT /api/settings/forge", h, func(_ *http.Request, b struct {
		manage.Project
		Value string `json:"value"`
	}) error {
		return manage.SetForge(h.Paths, b.Project, b.Value)
	})
	writeRoute(mux, "PUT /api/settings/parallel", h, func(_ *http.Request, b struct {
		manage.Project
		Value int `json:"value"`
	}) error {
		return manage.SetParallel(h.Paths, b.Project, b.Value)
	})
	// Each limit 1 to 100; null clears it (CLR-362).
	for _, client := range config.LimitClients {
		writeRoute(mux, "PUT /api/settings/"+client+"-limits", h, func(_ *http.Request, b struct {
			FiveHour *int `json:"five_hour"`
			Week     *int `json:"week"`
		}) error {
			return manage.SetLimits(h.Paths, client, b.FiveHour, b.Week)
		})
	}
	writeRoute(mux, "PUT /api/settings/transcript-days", h, func(_ *http.Request, b struct {
		manage.Project
		Value *int `json:"value"`
	}) error {
		return manage.SetTranscriptDays(h.Paths, b.Project, b.Value)
	})
	writeRoute(mux, "PUT /api/settings/transcript-max-size", h, func(_ *http.Request, b struct {
		Value string `json:"value"`
	}) error {
		return manage.SetTranscriptMaxSize(h.Paths, b.Value)
	})
	mux.HandleFunc("PUT /api/settings/web", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			On   *bool `json:"on"`
			Port *int  `json:"port"`
		}
		if err := readBody(w, r, &b); err != nil {
			h.writeError(w, err)
			return
		}
		manage.Writes.Lock()
		defer manage.Writes.Unlock()
		if h.refusedStopping(w) {
			return
		}
		// The answer says where the page moved before the daemon moves it, so
		// a port the page cannot have is refused here (CLR-606). SetWeb refuses
		// one out of range.
		if b.Port != nil {
			next := config.Config{WebPort: *b.Port}
			if next.Validate() == nil && cmp.Or(*b.Port, config.DefaultWebPort) != port {
				ln, err := net.Listen("tcp", next.WebAddr())
				if err != nil {
					h.writeError(w, portTaken(next.WebAddr()))
					return
				}
				ln.Close()
			}
		}
		if err := manage.SetWeb(h.Paths, b.On, b.Port); err != nil {
			h.writeError(w, err)
			return
		}
		cfg, err := manage.Load(h.Paths)
		if err != nil {
			h.writeError(w, err)
			return
		}
		// The reload closes this connection when the page moves or goes off,
		// so the whole answer goes out first, with its length, and the
		// connection is not kept for another request; a reload that fails
		// after it is the daemon's to log.
		body, _ := json.Marshal(map[string]any{"web_on": cfg.WebOn(), "web_addr": cfg.WebAddr()})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body)
		http.NewResponseController(w).Flush()
		h.Reload()
	})
	// Adds a project as `add` does; no answer holds its tokens.
	writeRoute(mux, "POST /api/projects", h, func(r *http.Request, b manage.NewProject) error {
		_, _, err := manage.AddProject(r.Context(), h.Paths, h.Secrets, h.Version, b)
		return err
	})
	// Removing and renaming take the project's key in {key}, not its ID, and
	// url and workspace for a key that several share, as the CLI's -url and
	// -workspace; neither can be undone, so the server, not only the page,
	// checks that the key was typed (decisions 2026-11-26-local-web-page and
	// 2026-11-28-web-remove-project).
	type confirmBody struct {
		Confirm   string `json:"confirm"`
		URL       string `json:"url"`
		Workspace string `json:"workspace"`
	}
	confirmed := func(r *http.Request, b confirmBody) (manage.Project, error) {
		if b.Confirm != r.PathValue("key") {
			return manage.Project{}, manage.Refused{Err: errors.New("type the project's key to confirm")}
		}
		return manage.Project{Key: r.PathValue("key"), URL: b.URL, Workspace: b.Workspace}, nil
	}
	writeRouteThen(mux, "DELETE /api/projects/{key}", h, func(r *http.Request, b confirmBody) (func(), error) {
		which, err := confirmed(r, b)
		if err != nil {
			return nil, err
		}
		p, err := manage.RemoveProject(h.Paths, which)
		if err != nil {
			return nil, err
		}
		return func() { h.dropWhenEnded(p) }, nil
	})
	writeRouteThen(mux, "POST /api/projects/{key}/rename", h, func(r *http.Request, b struct {
		confirmBody
		NewKey string `json:"new_key"`
	}) (func(), error) {
		which, err := confirmed(r, b.confirmBody)
		if err != nil {
			return nil, err
		}
		status := func() (localapi.Status, error) { return h.Status(), nil }
		old, p, err := manage.RenameProject(r.Context(), h.Paths, h.Secrets, h.Exec, h.Version, h.Instance, status, which, b.NewKey, h.warn(which.Key))
		if err != nil {
			return nil, err
		}
		if old.ID() == p.ID() {
			return nil, errUnchanged
		}
		return func() { h.dropWhenEnded(old) }, nil
	})
	// {key} is the project's ID, the config's id: unique where a key is not.
	writeRoute(mux, "POST /api/projects/{key}/repos", h, func(r *http.Request, b struct {
		URL   string `json:"url"`
		Ref   string `json:"ref"`
		Token string `json:"token"`
	}) error {
		_, err := manage.AddRepo(r.Context(), h.Log, h.Paths, h.Secrets, h.Exec, r.PathValue("key"), config.ExtraRepository{URL: b.URL, Ref: b.Ref}, b.Token)
		return err
	})
	writeRoute(mux, "DELETE /api/projects/{key}/repos", h, func(r *http.Request, b struct {
		Repo string `json:"repo"`
	}) error {
		_, err := manage.RemoveRepo(h.Paths, h.Secrets, r.PathValue("key"), b.Repo)
		return err
	})
	// project is the project's ID, or "" for runner-wide allow_hosts.
	type hostBody struct {
		Project string `json:"project"`
		Host    string `json:"host"`
	}
	writeRoute(mux, "POST /api/hosts", h, func(_ *http.Request, b hostBody) error {
		return manage.AddHost(h.Paths, b.Project, b.Host)
	})
	writeRoute(mux, "DELETE /api/hosts", h, func(_ *http.Request, b hostBody) error {
		return manage.RemoveHost(h.Paths, b.Project, b.Host)
	})
	// project is the project's ID, or "" for runner-wide allow_skills.
	type skillBody struct {
		Project string `json:"project"`
		Name    string `json:"name"`
	}
	writeRoute(mux, "POST /api/skills", h, func(_ *http.Request, b struct {
		skillBody
		URL string `json:"url"`
	}) error {
		return manage.AddSkill(h.Paths, b.Project, b.Name, b.URL)
	})
	writeRoute(mux, "DELETE /api/skills", h, func(_ *http.Request, b skillBody) error {
		return manage.RemoveSkill(h.Paths, b.Project, b.Name)
	})
	writeRoute(mux, "POST /api/providers", h, func(_ *http.Request, b struct {
		config.Provider
		Key string `json:"key"`
	}) error {
		_, err := manage.AddProvider(h.Paths, h.Secrets, b.Provider, b.Key)
		return err
	})
	writeRoute(mux, "PUT /api/providers/{name}", h, func(r *http.Request, b struct {
		Free      *bool `json:"free"`
		MaxAgents *int  `json:"max_agents"`
		Lookahead *int  `json:"lookahead"`
	}) error {
		changed, err := manage.SetProvider(h.Paths, r.PathValue("name"), b.Free, b.MaxAgents, b.Lookahead)
		if err == nil && !changed {
			return errUnchanged
		}
		return err
	})
	writeRoute(mux, "DELETE /api/providers/{name}", h, func(r *http.Request, _ struct{}) error {
		return manage.RemoveProvider(h.Paths, h.Secrets, r.PathValue("name"))
	})
	// A provider's servers (decision 2026-12-16-provider-card-servers, CLR-441):
	// a server is known by its base URL, as it has no name, and every change
	// goes through manage as the CLI's does; the page adds no rule of its own.
	writeRoute(mux, "POST /api/providers/{name}/servers", h, func(r *http.Request, b struct {
		config.Server
		Key string `json:"key"`
	}) error {
		_, err := manage.AddServer(h.Paths, h.Secrets, r.PathValue("name"), b.Server, b.Key)
		return err
	})
	writeRoute(mux, "PUT /api/providers/{name}/servers", h, func(r *http.Request, b struct {
		URL       string `json:"url"`
		MaxAgents *int   `json:"max_agents"`
		Lookahead *int   `json:"lookahead"`
	}) error {
		changed, err := manage.SetServer(h.Paths, r.PathValue("name"), b.URL, b.MaxAgents, b.Lookahead)
		if err == nil && !changed {
			return errUnchanged
		}
		return err
	})
	writeRoute(mux, "DELETE /api/providers/{name}/servers", h, func(r *http.Request, b struct {
		URL string `json:"url"`
	}) error {
		return manage.RemoveServer(h.Paths, h.Secrets, r.PathValue("name"), b.URL)
	})

	// Secrets are write-only: no route answers a value, nor puts one in an
	// error (decision 2026-11-26-local-web-page, Config management).
	mux.HandleFunc("GET /api/projects/{key}/keys", func(w http.ResponseWriter, r *http.Request) {
		p, err := manage.FindProject(h.Paths, r.PathValue("key"))
		var ks []manage.KeyInfo
		if err == nil {
			ks, err = manage.ListKeys(h.Secrets, p)
		}
		if err != nil {
			h.writeError(w, err)
			return
		}
		writeJSON(w, ks)
	})
	type keyBody struct {
		Value string `json:"value"`
	}
	writeRoute(mux, "PUT /api/projects/{key}/keys/{kind}", h, func(r *http.Request, b keyBody) error {
		p, err := manage.FindProject(h.Paths, r.PathValue("key"))
		if err != nil {
			return err
		}
		_, err = manage.SetKey(r.Context(), h.Paths, h.Secrets, h.Version, p, r.PathValue("kind"), b.Value)
		return err
	})
	writeRoute(mux, "DELETE /api/projects/{key}/keys/{kind}", h, func(r *http.Request, _ struct{}) error {
		p, err := manage.FindProject(h.Paths, r.PathValue("key"))
		if err != nil {
			return err
		}
		return manage.DeleteKey(h.Paths, h.Secrets, p, r.PathValue("kind"))
	})
	// A provider's key belongs to no project: the zero one.
	writeRoute(mux, "PUT /api/providers/{name}/key", h, func(r *http.Request, b keyBody) error {
		_, err := manage.SetKey(r.Context(), h.Paths, h.Secrets, h.Version, config.Project{}, "provider:"+r.PathValue("name"), b.Value)
		return err
	})
	writeRoute(mux, "DELETE /api/providers/{name}/key", h, func(r *http.Request, _ struct{}) error {
		return manage.DeleteKey(h.Paths, h.Secrets, config.Project{}, "provider:"+r.PathValue("name"))
	})
	// A server's key, by its URL, as `key set provider:NAME@URL` sets it: the
	// provider's key for its first server (decision 2026-12-16-provider-servers).
	writeRoute(mux, "PUT /api/providers/{name}/servers/key", h, func(r *http.Request, b struct {
		keyBody
		URL string `json:"url"`
	}) error {
		_, err := manage.SetKey(r.Context(), h.Paths, h.Secrets, h.Version, config.Project{}, "provider:"+r.PathValue("name")+"@"+b.URL, b.Value)
		return err
	})
	writeRoute(mux, "DELETE /api/providers/{name}/servers/key", h, func(r *http.Request, b struct {
		URL string `json:"url"`
	}) error {
		return manage.DeleteKey(h.Paths, h.Secrets, config.Project{}, "provider:"+r.PathValue("name")+"@"+b.URL)
	})
	// The runner's model keys, a client's each, for every project without
	// its own (decision 2026-11-30-runner-wide-credentials): the zero project.
	mux.HandleFunc("GET /api/keys", func(w http.ResponseWriter, r *http.Request) {
		ks, err := manage.ListKeys(h.Secrets, config.Project{})
		if err != nil {
			h.writeError(w, err)
			return
		}
		writeJSON(w, ks)
	})
	writeRoute(mux, "PUT /api/keys/{client}", h, func(r *http.Request, b keyBody) error {
		c, err := runnerClient(r)
		if err != nil {
			return err
		}
		_, err = manage.SetKey(r.Context(), h.Paths, h.Secrets, h.Version, config.Project{}, c, b.Value)
		return err
	})
	writeRoute(mux, "DELETE /api/keys/{client}", h, func(r *http.Request, _ struct{}) error {
		c, err := runnerClient(r)
		if err != nil {
			return err
		}
		return manage.DeleteKey(h.Paths, h.Secrets, config.Project{}, c)
	})
	// Whether the runner is signed in, per client that can be (decision
	// 2026-11-30-runner-wide-credentials): that its sign-in file exists, never
	// what it holds. The sign-in itself is `login` in a terminal. signed_in is
	// null when Docker did not answer.
	mux.HandleFunc("GET /api/signins", func(w http.ResponseWriter, r *http.Request) {
		type signIn struct {
			Client   string `json:"client"`
			SignedIn *bool  `json:"signed_in"`
		}
		all := []signIn{}
		for _, c := range client.RunnerLogins {
			ok, err := client.LoginExists(r.Context(), h.Exec, "", c)
			s := signIn{Client: c, SignedIn: &ok}
			if err != nil {
				h.Log.Warn("runner's sign-in not checked", "client", c, "err", err)
				s.SignedIn = nil
			}
			all = append(all, s)
		}
		writeJSON(w, all)
	})
}

// runnerClient is the client r's path names; the zero project would also
// take provider:NAME, which has its own route.
func runnerClient(r *http.Request) (string, error) {
	c := r.PathValue("client")
	if _, ok := secrets.ClientKeys[c]; !ok {
		return "", manage.Refused{Err: fmt.Errorf("unknown client %q; use claude, opencode, codex, gemini or vibe", c)}
	}
	return c, nil
}

var errNoPolicy = errors.New("policy must be log, consent or strict")

// errUnchanged is a write that changed nothing: answered 204 without a
// reload, which would build every project again for nothing.
var errUnchanged = errors.New("unchanged")

// configJSON is the config as the page gets it: each extra repository and
// provider says whether its token or key is stored, never the value.
type configJSON struct {
	*config.Config
	Projects  []projectJSON  `json:"projects"`
	Providers []providerJSON `json:"providers"`
}

type providerJSON struct {
	config.Provider
	HasKey bool `json:"has_key"`
	// Servers are the provider's, in config order, each with whether its key
	// is stored, never the key (decision 2026-12-16-provider-card-servers, CLR-441).
	Servers []serverJSON `json:"servers"`
}

type serverJSON struct {
	config.Server
	HasKey bool `json:"has_key"`
}

// ID shadows the config's id: it is the project's ID even where the
// config sets none, what the routes' {key} takes; Label is how status
// names it (config.Project.ID and Label).
type projectJSON struct {
	config.Project
	ID                string     `json:"id"`
	Label             string     `json:"label"`
	ExtraRepositories []repoJSON `json:"extra_repositories,omitempty"`
	// HostForge is the forge told from the repository's host, which
	// applies while Forge is empty.
	HostForge string `json:"host_forge"`
}

type repoJSON struct {
	config.ExtraRepository
	HasToken bool `json:"has_token"`
}

// withTokens is cfg as configJSON, with what sec holds.
func withTokens(cfg *config.Config, sec *secrets.Secrets) (configJSON, error) {
	out := configJSON{Config: cfg, Projects: make([]projectJSON, len(cfg.Projects)), Providers: make([]providerJSON, len(cfg.Providers))}
	for i, p := range cfg.Providers {
		_, _, err := sec.Get(secrets.Runner, secrets.ProviderKey(p.Name))
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return configJSON{}, err
		}
		servers := make([]serverJSON, 0, len(p.Servers()))
		for _, s := range p.Servers() {
			_, _, err := sec.Get(secrets.Runner, secrets.ServerKey(p, s.BaseURL))
			if err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return configJSON{}, err
			}
			servers = append(servers, serverJSON{s, err == nil})
		}
		out.Providers[i] = providerJSON{Provider: p, HasKey: err == nil, Servers: servers}
	}
	for i, p := range cfg.Projects {
		out.Projects[i].Project, out.Projects[i].ID, out.Projects[i].Label = p, p.ID(), p.Label()
		out.Projects[i].HostForge, _ = forge.Kind("", p.Repository) // config.Load checked the repository
		for _, r := range p.ExtraRepositories {
			_, _, err := sec.Get(p, secrets.ExtraGitToken(r.URL))
			if err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return configJSON{}, err
			}
			out.Projects[i].ExtraRepositories = append(out.Projects[i].ExtraRepositories, repoJSON{r, err == nil})
		}
	}
	return out, nil
}

// writeRoute adds a write route to mux: it reads a body of type B, calls
// change with the request and it under manage.Writes, then reloads the daemon, and
// answers 204, or the first error. While the daemon stops it refuses the
// request before change (decision 2026-12-24-page-refuses-while-stopping).
func writeRoute[B any](mux *http.ServeMux, pattern string, h *Handlers, change func(*http.Request, B) error) {
	writeRouteThen(mux, pattern, h, func(r *http.Request, b B) (func(), error) { return nil, change(r, b) })
}

// writeRouteThen is writeRoute for a change that also returns what to do
// once the daemon has reloaded, or nil.
func writeRouteThen[B any](mux *http.ServeMux, pattern string, h *Handlers, change func(*http.Request, B) (func(), error)) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		var b B
		if err := readBody(w, r, &b); err != nil {
			h.writeError(w, err)
			return
		}
		manage.Writes.Lock()
		defer manage.Writes.Unlock()
		if h.refusedStopping(w) {
			return
		}
		then, err := change(r, b)
		if errors.Is(err, errUnchanged) {
			err = nil
		} else if err == nil {
			err = h.Reload()
			if errors.Is(err, localapi.ErrStopping) {
				err = nil // a stop began after the check: the change is saved, and the next start takes it
			}
			if err == nil && then != nil {
				then()
			}
		}
		if err != nil {
			h.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// portTaken refuses to move the page to addr.
func portTaken(addr string) error {
	return manage.Refused{Err: fmt.Errorf("the web page cannot move to %s, another program may use that port: nothing was changed", addr)}
}

// errStopping refuses a change while the daemon stops.
var errStopping = errors.New("the runner is stopping: nothing was changed; try again once it runs again")

// refusedStopping answers a change with errStopping and says true while the
// daemon stops.
func (h *Handlers) refusedStopping(w http.ResponseWriter) bool {
	if h.Stopping == nil || !h.Stopping() {
		return false
	}
	h.writeError(w, errStopping)
	return true
}

// warn logs what fails once a change to project is saved.
func (h *Handlers) warn(project string) func(error) {
	return func(err error) { h.Log.Warn("not all removed", "project", project, "err", err) }
}

// dropWhenEnded removes p's secrets, Docker volumes, session notes and outbox
// (manage.DropLocal) once the daemon's loop of p has ended, as `remove`
// does after its wait, in the background: the request does not wait for
// runs that may take hours (decision 2026-11-28-web-remove-project). A stop
// waits for it a short time; when it is cut off they stay, and the log line
// says how to find them.
func (h *Handlers) dropWhenEnded(p config.Project) {
	h.Log.Info("removing the project's stored secrets, Docker volumes, session notes and outbox once its runs have ended; if this does not finish, list its volumes with docker volume ls --filter",
		"project", p.Key, "filter", "label="+workspace.ProjectLabel(p.ID()))
	h.WhenEnded(p.ID(), func() {
		manage.Writes.Lock() // so no write adds a project with p's ID meanwhile
		defer manage.Writes.Unlock()
		warn, removed := h.warn(p.Key), true
		manage.DropLocal(context.Background(), h.Paths, h.Secrets, h.Exec, p, func(err error) { removed = false; warn(err) })
		if !removed {
			return // the warnings say what stays
		}
		h.Log.Info("removed the project's stored secrets, Docker volumes, session notes and outbox", "project", p.Key)
	})
}

// readBody decodes the request's one JSON value, of at most maxBody bytes
// and with no field v lacks, into v; anything else is refused, at its field
// where that takes a whole number. An empty body leaves v zero, for a DELETE
// without one.
func readBody(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == io.EOF {
		return nil
	}
	if err == nil {
		if err = dec.Decode(new(json.RawMessage)); err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("the body holds more than one JSON value")
		}
	}
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		err = errors.New("the body is larger than 64 KiB")
	}
	if wrong := (*json.UnmarshalTypeError)(nil); errors.As(err, &wrong) && wrong.Type.Kind() == reflect.Int {
		return manage.Field{Name: wrong.Field, Err: manage.Refused{Err: fmt.Errorf("%s must be a whole number", wrong.Field)}}
	}
	if err != nil {
		return manage.Refused{Err: err}
	}
	return nil
}

// writeError answers err as {"error": "..."}, in the page's language where
// it has the sentence, with "field" for a manage.Field: 400 for a refused
// value, 404 for a project the config does not have, 503 while the daemon
// stops, 500 for anything else.
// A refusal wins: a route that names its project in the body answers 400.
func (h *Handlers) writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.As(err, new(manage.Refused)):
		code = http.StatusBadRequest
	case errors.As(err, new(manage.NotFound)):
		code = http.StatusNotFound
	case errors.Is(err, errStopping):
		code = http.StatusServiceUnavailable
	}
	body := map[string]string{"error": translate(h.language(nil), err.Error())}
	if f := new(manage.Field); errors.As(err, f) {
		body["field"] = f.Name // the page shows it at that field
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(body)
}
