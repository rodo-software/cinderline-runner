// Package localapi is the daemon's HTTP API on a local Unix socket, and its
// client for the CLI. The socket sits in a folder only the user can open; there
// is no further auth (plan M2).
package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

var (
	// ErrHeld means a running daemon holds the socket.
	ErrHeld = errors.New("another " + name.Name + " is running and holds the socket")
	// ErrNotRunning means no daemon answers on the socket.
	ErrNotRunning = errors.New(name.Name + " is not running")
	// ErrStopping answers a reload that arrives while the daemon stops.
	ErrStopping = errors.New("stopping")
)

// Listen takes the socket at path. A socket file that answers a dial is held
// and gives ErrHeld; any other file there is stale and is removed.
func Listen(path string) (net.Listener, error) {
	if _, err := os.Lstat(path); err == nil {
		if err := Held(path); err != nil {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return net.Listen("unix", path)
}

// Held gives ErrHeld when a daemon answers a dial on the socket at path.
func Held(path string) error {
	c, err := net.Dial("unix", path)
	if err != nil {
		return nil
	}
	c.Close()
	return fmt.Errorf("%s: %w", path, ErrHeld)
}

// ProjectStatus is what the daemon tells of one project.
type ProjectStatus struct {
	Project   string    `json:"project"`            // the label: the key, with the workspace before it outside the default one
	ID        string    `json:"id"`                 // what transcripts, so /api/runs, name the project by
	Connected bool      `json:"connected"`          // the last poll succeeded
	LastPoll  time.Time `json:"last_poll,omitzero"` // the last successful poll
	// Issues are the team runs in flight, one per busy slot (decision
	// 2026-11-30-one-queue in the app repository).
	Issues []string `json:"issues,omitempty"`
	// Manager is the run in flight in the Project Manager slot, next to the
	// team's run; "": none (decision 2026-11-17-project-manager).
	Manager     string    `json:"manager,omitempty"`
	LastError   string    `json:"last_error,omitempty"` // the last failure; cleared by the next successful poll
	LastErrorAt time.Time `json:"last_error_at,omitzero"`
	// Draining: the loop needs a fresh one for the new config and takes no
	// new work; it starts again with the new config, or ends when the config
	// no longer has it, once nothing is in flight (decision
	// 2026-12-09-reload-in-place).
	Draining bool `json:"draining,omitempty"`
	// RunMemory is what one of the project's runs takes of the runner's
	// memory budget, in bytes, as the loop last counted it; WaitsForMemory:
	// a slot of the project is not offered to the app because its run does
	// not fit in what is left (decision 2026-11-24-agent-memory-limit).
	RunMemory      int64 `json:"run_memory,omitempty"`
	WaitsForMemory bool  `json:"waits_for_memory,omitempty"`
	// StandingBy says why the last poll was refused with a 423: another
	// instance of the runner is active on the project's runner token. The
	// loop starts nothing until a poll is answered (decision
	// 2026-12-05-one-active-runner); "": it is not standing by.
	StandingBy string `json:"standing_by,omitempty"`
	// Locale is the app language the last answered poll named, for the
	// page's language (decision 2026-12-10-page-language); "": none yet.
	Locale string `json:"locale,omitempty"`
	// Accesses are the sign-in and the key of each client that can have
	// both, as the last report had them (decision
	// 2026-12-14-key-and-sign-in-at-once).
	Accesses []ClientAccesses `json:"accesses,omitempty"`
	// NoRepository says the project was added without a repository
	// (decision 2026-12-20-no-repository).
	NoRepository bool `json:"no_repository,omitempty"`
	// Moved is the last move of the project's workspace to another server,
	// which the runner followed; nil: none (decision
	// 2026-12-27-follow-moved-workspace).
	Moved *config.Move `json:"moved,omitempty"`
}

// ClientAccesses are a client's sign-in and key states, as the runner API
// names them (ready, invalid_credential, usage_held); "": the runner does
// not have it.
type ClientAccesses struct {
	Client string `json:"client"`
	Signin string `json:"signin,omitempty"`
	Key    string `json:"key,omitempty"`
}

// Memory is the runner's memory budget, which the runs of every project
// share, and what they reserve of it now, in bytes; Budget is 0 while
// Docker's memory is not known (decision 2026-11-24-agent-memory-limit).
type Memory struct {
	Budget   int64 `json:"budget"`
	Reserved int64 `json:"reserved"`
}

// Docker is Docker's state as the daemon last found it (environment.CheckDocker's
// states, or "checking" before the first answer) and, unless it is fine, one
// plain sentence that says what to do. No project takes work until it is
// fine (decision 2026-12-04-docker-watched).
type Docker struct {
	State    string `json:"state"`
	Sentence string `json:"sentence,omitempty"`
}

// Release is the runner's latest release as the daemon last found it on
// GitHub, and whether the running version is lower (decision
// 2026-12-05-auto-update).
type Release struct {
	Latest    string    `json:"latest"`
	Published time.Time `json:"published"`
	Behind    bool      `json:"behind"`
}

// Status is the answer of GET /status.
type Status struct {
	Version  string          `json:"version"`
	PID      int             `json:"pid"` // the daemon's process id; stop --drain and update wait for it to exit
	Projects []ProjectStatus `json:"projects"`
	Memory   *Memory         `json:"memory,omitempty"`
	Docker   *Docker         `json:"docker,omitempty"`
	Release  *Release        `json:"release,omitempty"` // nil before the first successful check
	// AutoUpdate is the config's auto_update as the daemon runs it (decision
	// 2026-12-05-auto-update).
	AutoUpdate bool `json:"auto_update"`
	// Update is the runner's update, from the page's button or its own
	// (decision 2026-12-05-auto-update): "running", "failed: <reason>" until
	// the next one succeeds, or "".
	Update string `json:"update,omitempty"`
	// UpdateSentence is the one sentence for the person at the machine when
	// the runner is behind with auto-update off, or an update failed with it
	// on; "" otherwise. The page and status show it as it is (CLR-373).
	UpdateSentence string `json:"update_sentence,omitempty"`
	// Setup is the runner's setup window while it holds a setup code that
	// has not ended; nil: none (decision 2026-12-21-setup-window).
	Setup *SetupWindow `json:"setup,omitempty"`
	// WebAddr is where the daemon serves the web page now, "" while it does
	// not: the page is off or its port is taken. Nil: the daemon starts and
	// has not tried yet, or it is older than this field (CLR-605).
	WebAddr *string `json:"web_addr,omitempty"`
}

// SetupWindow is the runner's setup window as the daemon last asked the app
// about it. It never holds the code.
type SetupWindow struct {
	URL   string    `json:"url"`
	Until time.Time `json:"until"`
	// State is the app's last answer, waiting (also before the first) or
	// open; Workspace is the workspace's name with open.
	State     string `json:"state"`
	Workspace string `json:"workspace,omitempty"`
	// Unknown: the app answered 404, it does not know setup codes; the
	// runner keeps asking, as an update may bring them.
	Unknown bool `json:"unknown,omitempty"`
	// Handled are the items the runner handled while this window was open,
	// for the page (CLR-486). None holds a token.
	Handled []SetupHandled `json:"handled,omitempty"`
}

// SetupHandled is one item a setup window brought and what came of it.
type SetupHandled struct {
	Kind       string    `json:"kind"`
	ProjectKey string    `json:"project_key,omitempty"`
	Outcome    string    `json:"outcome"`        // added or refused
	Code       string    `json:"code,omitempty"` // why it was refused
	At         time.Time `json:"at"`
}

// updateSentence is Status.UpdateSentence of rel, the setting and the
// update's state. Nothing before the first release check or on a dev build
// (rel nil), at the latest release, while an update runs, or while
// auto-update is on and only waits for the runs to finish (decision
// 2026-12-05-auto-update).
func updateSentence(rel *Release, autoUpdate bool, update string) string {
	if rel == nil || !rel.Behind || update == "running" {
		return ""
	}
	if !autoUpdate {
		return "A newer release of the runner, " + rel.Latest + ", is out and auto-update is off: click Update in Settings, or switch auto-update on."
	}
	if reason, ok := strings.CutPrefix(update, "failed: "); ok {
		// The automatic update tries a failed one again at the next hourly release check.
		return "The update to " + rel.Latest + " failed: " + reason + ". The runner tries again within the hour."
	}
	return ""
}

// Handlers are what the daemon does for each endpoint.
type Handlers struct {
	Version    string
	Status     func() []ProjectStatus
	Memory     func() Memory       // nil: no budget
	Docker     func() Docker       // nil: not reported
	Release    func() *Release     // nil, or nil returned: no release known
	AutoUpdate func() bool         // nil: on
	Update     func() string       // nil: no update known
	Setup      func() *SetupWindow // nil, or nil returned: no setup window
	WebAddr    func() *string      // as Status.WebAddr; nil: not known
	Reload     func() error
	Stop       func()
	// Drain makes the daemon finish its runs in flight, take no new work, and exit.
	Drain func()
	// DrainForUpdate is Drain for `update`, which then starts the new
	// release, so the daemon reports restarting meanwhile (CLR-438). Nil: Drain.
	DrainForUpdate func()
	// Follow returns the last n lines of the log file and a channel of every
	// line logged after them, closed when the subscriber is dropped; cancel ends it.
	Follow func(n int) (tail []byte, lines <-chan []byte, cancel func(), err error)
}

// Snapshot is the daemon's status now, the answer of GET /status.
func (h Handlers) Snapshot() Status {
	st := Status{Version: h.Version, PID: os.Getpid(), Projects: h.Status()}
	if h.Memory != nil {
		m := h.Memory()
		st.Memory = &m
	}
	if h.Docker != nil {
		dk := h.Docker()
		st.Docker = &dk
	}
	if h.Release != nil {
		st.Release = h.Release()
	}
	st.AutoUpdate = h.AutoUpdate == nil || h.AutoUpdate()
	if h.Update != nil {
		st.Update = h.Update()
	}
	st.UpdateSentence = updateSentence(st.Release, st.AutoUpdate, st.Update)
	if h.Setup != nil {
		st.Setup = h.Setup()
	}
	if h.WebAddr != nil {
		st.WebAddr = h.WebAddr()
	}
	return st
}

// Handler serves the endpoints from h.
func Handler(h Handlers) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.Snapshot())
	})
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		n := 100
		if s := r.URL.Query().Get("tail"); s != "" {
			var err error
			if n, err = strconv.Atoi(s); err != nil || n < 0 {
				http.Error(w, "tail must be a number of lines", http.StatusBadRequest)
				return
			}
		}
		tail, lines, cancel, err := h.Follow(n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer cancel()
		w.Header().Set("Content-Type", "application/x-ndjson")
		rc := http.NewResponseController(w)
		w.Write(tail)
		rc.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case line, ok := <-lines:
				if !ok {
					return
				}
				if _, err := w.Write(line); err != nil {
					return
				}
				rc.Flush()
			}
		}
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		http.NewResponseController(w).Flush() // answer before the server closes
		h.Stop()
	})
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		http.NewResponseController(w).Flush()
		if r.URL.Query().Has("update") && h.DrainForUpdate != nil {
			h.DrainForUpdate()
		} else {
			h.Drain()
		}
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, r *http.Request) {
		if err := h.Reload(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// Client talks to the daemon on Socket, or on OldSocket when none answers
// there (config.Paths.OldSocket).
type Client struct {
	Socket    string
	OldSocket string
}

// Status returns the daemon's status.
func (c Client) Status(ctx context.Context) (Status, error) {
	var s Status
	resp, err := c.do(ctx, "GET", "/status")
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

// Logs copies the last tail lines of the log and then every new line to w,
// until ctx is done or the daemon closes the stream.
func (c Client) Logs(ctx context.Context, tail int, w io.Writer) error {
	resp, err := c.do(ctx, "GET", "/logs?tail="+strconv.Itoa(tail))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, resp.Body); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// Stop stops the daemon at once.
func (c Client) Stop(ctx context.Context) error { return c.post(ctx, "/stop") }

// Drain makes the daemon finish its runs in flight, take no new work, and exit.
func (c Client) Drain(ctx context.Context) error { return c.post(ctx, "/drain") }

// DrainForUpdate is Drain for `update`, which starts the new release then.
func (c Client) DrainForUpdate(ctx context.Context) error { return c.post(ctx, "/drain?update") }

// Reload makes the daemon re-read its config and restart its slots.
func (c Client) Reload(ctx context.Context) error { return c.post(ctx, "/reload") }

func (c Client) post(ctx context.Context, path string) error {
	resp, err := c.do(ctx, "POST", path)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// do sends a request and turns a failed dial into ErrNotRunning and a non-2xx
// answer into an error with its body.
func (c Client) do(ctx context.Context, method, path string) (*http.Response, error) {
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
			if err != nil {
				if old, oldErr := (&net.Dialer{}).DialContext(ctx, "unix", c.OldSocket); oldErr == nil {
					return old, nil
				}
			}
			if err != nil && ctx.Err() == nil {
				return nil, fmt.Errorf("%w (%w)", ErrNotRunning, err)
			}
			return conn, err
		},
	}}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+name.Name+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(body)))
	}
	return resp, nil
}
