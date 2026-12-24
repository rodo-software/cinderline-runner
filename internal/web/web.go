// Package web is the daemon's local web page (decision
// 2026-11-26-local-web-page): the embedded files of static/, index.html at /,
// and its API under /api/.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Handlers are what the daemon gives the page.
type Handlers struct {
	Status func() localapi.Status
	Follow func(n int) (tail []byte, lines <-chan []byte, cancel func(), err error) // as localapi.Handlers.Follow
	Tick   time.Duration                                                            // how often a stream checks for a change; 0: every second

	Transcripts transcript.Store
	Config      func() *config.Config // the config now, safe from any goroutine
	// Subscriptions are, by client, what the runner last saw of each
	// sign-in's subscription windows, shown next to their limits (CLR-362;
	// decision 2026-12-08-codex-usage-limits); none: nothing seen.
	Subscriptions map[string]*run.Subscription

	// Paths are where the config API reads and writes config.json, and
	// Reload makes the daemon take a write (localapi.Handlers.Reload).
	Paths  config.Paths
	Reload func() error
	// Secrets, Exec and Log are what the config API stores tokens in, runs
	// git's checks with and logs their retries to, as the CLI's.
	Secrets *secrets.Secrets
	Exec    workspace.Exec
	Log     *slog.Logger
	Version string // the build's, sent when a runner token is checked
	// Instance is the daemon's runner instance id, which a rename asks the
	// app with: any other gets 423 while the daemon polls (CLR-520).
	Instance string
	// ServiceInstalled is manage.ServiceInstalled; nil: no service.
	ServiceInstalled func() (bool, error)

	// SetupChanged makes the daemon read the setup code at once, after the
	// page made or closed one; nil: at its next interval.
	SetupChanged func()

	// Stop and Drain are the local API's (localapi.Handlers.Stop, Drain).
	Stop  func()
	Drain func()
	// Stopping says the daemon stops, or drains to stop or to update, and so
	// takes no reload any more: every change is refused; nil: never.
	Stopping func() bool
	// WhenEnded runs do in the background once the loop of the project with
	// id, just taken out of the config, has ended, also when the daemon stops
	// meanwhile. Call it with manage.Writes held.
	WhenEnded func(id string, do func())
	// Update starts the daemon's update, which installs the latest release
	// and restarts the daemon with it (decision 2026-11-28-update-restart);
	// false: an update runs already, the button's or the daemon's own.
	Update func() bool

	// Stats measures the containers of the project's run of issue once
	// (environment.Docker.Stats), every StatsEvery while a page watches;
	// StatsEvery 0: every 3 seconds.
	Stats      func(ctx context.Context, project, issue string) ([]environment.ContainerStats, error)
	StatsEvery time.Duration
}

// maxTail is the most lines GET /api/log sends before following: what the
// page keeps.
const maxTail = 5000

// pingTicks is how many ticks pass between two pings of a stream: 20 s at
// one a second, so a dead connection is noticed.
const pingTicks = 20

// Handler serves the page's files and API on 127.0.0.1:port, to the browser
// that holds the token of stateDir.
func Handler(stateDir string, port int, h Handlers) http.Handler {
	if h.Tick == 0 {
		h.Tick = time.Second
	}
	if h.StatsEvery == 0 {
		h.StatsEvery = 3 * time.Second
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(static))
	mux.HandleFunc("GET /i18n.js", h.i18n)
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.status())
	})
	// The command's name, for the commands the page shows to type, and the
	// command that starts the installed service, "" when there is none:
	// asked now, as nothing can be asked once the runner has stopped.
	mux.HandleFunc("GET /api/name", func(w http.ResponseWriter, r *http.Request) {
		start := ""
		if h.ServiceInstalled != nil {
			if installed, _ := h.ServiceInstalled(); installed { // a failed service is installed too
				start = manage.ServiceStart(runtime.GOOS)
			}
		}
		writeJSON(w, map[string]string{"name": name.Name, "service": start})
	})
	mux.HandleFunc("GET /api/status/stream", func(w http.ResponseWriter, r *http.Request) {
		s := newSSE(w)
		last, _ := json.Marshal(h.status())
		if s.send(last) != nil {
			return
		}
		t := time.NewTicker(h.Tick)
		defer t.Stop()
		for n := 1; ; n++ {
			select {
			case <-r.Context().Done():
				return
			case <-t.C:
			}
			var err error
			if b, _ := json.Marshal(h.status()); !bytes.Equal(b, last) {
				last = b
				err = s.send(b)
			} else if n%pingTicks == 0 {
				err = s.ping()
			}
			if err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		n := 200
		if v := r.URL.Query().Get("tail"); v != "" {
			var err error
			if n, err = strconv.Atoi(v); err != nil || n < 0 || n > maxTail {
				http.Error(w, "tail must be a number of lines from 0 to "+strconv.Itoa(maxTail), http.StatusBadRequest)
				return
			}
		}
		tail, lines, cancel, err := h.Follow(n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer cancel()
		s := newSSE(w)
		for line := range bytes.Lines(tail) {
			if s.send(bytes.TrimSuffix(line, []byte("\n"))) != nil {
				return
			}
		}
		if s.ping() != nil { // sends the headers when the tail is empty
			return
		}
		t := time.NewTicker(h.Tick * pingTicks)
		defer t.Stop()
		for {
			var err error
			select {
			case <-r.Context().Done():
				return
			case line, ok := <-lines:
				if !ok {
					return
				}
				err = s.send(bytes.TrimSuffix(line, []byte("\n")))
			case <-t.C:
				err = s.ping()
			}
			if err != nil {
				return
			}
		}
	})
	runRoutes(mux, &h)
	configRoutes(mux, port, &h)
	daemonRoutes(mux, &h)
	setupRoutes(mux, &h)
	// The debug MCP server has its own token and no cookie (decision
	// 2026-12-04-debug-mcp); everything else is the page's.
	root := http.NewServeMux()
	root.Handle("/mcp", debugGuard(stateDir, port, mcpHandler(&h)))
	root.Handle("/", guard(stateDir, port, mux))
	return root
}
