package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// setupEvery is how often the daemon asks the app while it holds a setup
// code, and looks for a new one: the poll's interval while the app sends no
// poll_after (decision 2026-12-21-setup-window); a variable so tests are quick.
var setupEvery = 30 * time.Second

// setupAsker is the daemon's half of the setup window: once per interval it
// reads the runner's setup code and, while one has not ended, sends the app
// the setup request with it, also when the runner has no project (decision
// 2026-12-21-setup-window). It reads the code each time, so a new or closed
// one needs no restart.
type setupAsker struct {
	paths   config.Paths
	sec     *secrets.Secrets
	version string
	log     *slog.Logger
	now     func() time.Time // the runner's clock, which alone ends a code
	reload  func() error     // makes the daemon serve a project an item added
	// wake makes run ask at once, after the page made or closed a code, so
	// its status shows the change without waiting for the interval (CLR-487).
	wake chan struct{}

	mu     sync.Mutex
	window *localapi.SetupWindow // for the status; nil: no code

	// Only run's goroutine uses these.
	code    string // the code window and c are for
	c       *cinderline.Client
	unknown bool   // the 404 is logged, once per code
	failed  string // why the code could not be read, as last logged; "": it could
	closed  string // the code the app answered closed, never asked with again
	// handled is every item of this code's window handled, by id, so one is
	// done once however often it arrives, as a connection's hand-over is. Not
	// across windows: the contract does not say ids are unique there (CLR-513).
	handled map[string]cinderline.SetupResult
	results []cinderline.SetupResult // for the next request, until one carrying them succeeded
}

// run asks at once and then once per interval until ctx is done.
func (s *setupAsker) run(ctx context.Context) {
	for {
		s.ask(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(setupEvery):
		case <-s.wake:
		}
	}
}

// poke makes run ask at once, or as soon as its ask under way ends.
func (s *setupAsker) poke() {
	select {
	case s.wake <- struct{}{}:
	default: // one is pending already
	}
}

// status is the setup window for the status, a copy; nil: none.
func (s *setupAsker) status() *localapi.SetupWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.window == nil {
		return nil
	}
	w := *s.window
	w.Handled = slices.Clone(w.Handled)
	return &w
}

// ask sends one setup request when the runner holds a code that has not
// ended, and keeps what the app answered. A failure is retried at the next
// interval. No log line holds the code: the client logs only the path.
func (s *setupAsker) ask(ctx context.Context) {
	sc, ok, err := manage.StoredSetupCode(s.sec, s.now())
	if err != nil {
		if err.Error() != s.failed { // once per reason, not at every ask while a keychain is locked
			s.failed = err.Error()
			s.log.Warn("setup code could not be read, or an ended one not deleted", "err", err)
		}
		if w := s.status(); w != nil && !s.now().Before(w.Until) {
			s.set(nil) // the end holds, also while the code cannot be deleted
		}
		return
	}
	s.failed = ""
	if !ok || sc.Code == s.closed {
		if w := s.status(); w != nil {
			s.log.Info("setup window ended", "url", w.URL)
		}
		s.set(nil)
		s.code, s.c = "", nil
		return
	}
	w := s.status()
	if sc.Code != s.code {
		s.c = cinderline.New(sc.URL, sc.Code, s.version)
		s.c.Log = s.log
		s.code, s.unknown, s.handled, s.results = sc.Code, false, nil, nil
		s.set(&localapi.SetupWindow{URL: sc.URL, Until: sc.ExpiresAt, State: cinderline.SetupWaiting})
		w = s.status() // a copy: the status may be read while w changes
		s.log.Info("setup window waiting for its code to be entered", "url", sc.URL, "until", sc.ExpiresAt)
	}
	// Never past the end, counted on the runner's clock, which alone ends
	// the code; nor past the interval, so a long Retry-After cannot hold a
	// request with a code that was closed meanwhile.
	askCtx, cancel := context.WithTimeout(ctx, min(sc.ExpiresAt.Sub(s.now()), setupEvery))
	defer cancel()
	// Waited out before Setup would, to read the code again right before it
	// is sent; a wait cut off fails in Setup below.
	if s.c.Pause(askCtx) == nil {
		if err := manage.CheckSetupCode(s.sec, sc.Code, s.now()); err != nil {
			s.log.Info("setup request not sent", "url", sc.URL, "reason", err)
			return
		}
	}
	sent := s.results[:min(len(s.results), cinderline.MaxSetupResults)]
	ans, err := s.c.Setup(askCtx, cinderline.SetupRequest{ExpiresAt: sc.ExpiresAt, Results: sent})
	if err == nil {
		s.results = s.results[len(sent):] // the app has them, also with closed
	}
	var api *cinderline.APIError
	switch {
	case ctx.Err() != nil:
		return // stopping
	case errors.As(err, &api) && api.StatusCode == http.StatusNotFound:
		if !s.unknown {
			s.log.Warn("this Cinderline does not know setup codes; the runner keeps asking until the setup code ends, as an update may bring them", "url", sc.URL)
			s.unknown = true
		}
		w.Unknown = true
	case err != nil:
		s.log.Warn("setup request failed", "url", sc.URL, "err", err, "retry_in", setupEvery)
		return
	case ans.Status == cinderline.SetupClosed:
		s.log.Info("setup window closed by Cinderline", "url", sc.URL)
		s.closed, s.code, s.c, w = sc.Code, "", nil, nil
		if err := manage.ForgetSetupCode(s.sec, sc.Code); err != nil {
			s.log.Error("closed setup code could not be forgotten", "err", err)
		}
	case ans.Status == cinderline.SetupOpen && ans.Workspace != nil:
		if w.State != cinderline.SetupOpen || w.Workspace != ans.Workspace.Name {
			s.log.Info("setup window open", "url", sc.URL, "workspace", ans.Workspace.Name, "until", sc.ExpiresAt)
		}
		w.State, w.Workspace, w.Unknown = cinderline.SetupOpen, ans.Workspace.Name, false
		s.take(ctx, sc, w, ans.Items)
	case ans.Status == cinderline.SetupWaiting:
		w.State, w.Workspace, w.Unknown = cinderline.SetupWaiting, "", false
	default:
		s.log.Warn("setup request answered with an unknown status", "url", sc.URL, "status", ans.Status)
		return
	}
	s.set(w)
}

func (s *setupAsker) set(w *localapi.SetupWindow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.window = w
}

// take handles items, the open answer's, while sc is still the runner's
// code and has not ended by its clock: an answer that arrives after the end,
// the close or a new code changes nothing. An item handled before in this
// window is not handled again; its result is sent again. Each one handled is
// a log line and an entry of w for the page, and a project added is served
// at once, as after any add.
func (s *setupAsker) take(ctx context.Context, sc manage.SetupCode, w *localapi.SetupWindow, items []cinderline.SetupItem) {
	for _, it := range items {
		redact.Add("runner token", it.RunnerToken) // as they arrive, also when dropped
		redact.Add("git token", it.GitToken)
	}
	if s.handled == nil {
		s.handled = map[string]cinderline.SetupResult{}
	}
	added := false
	for _, it := range items {
		// Read again for each: a person may close the window during the token check before it.
		if err := manage.CheckSetupCode(s.sec, sc.Code, s.now()); err != nil {
			s.log.Info("setup window items dropped", "url", sc.URL, "reason", err)
			break
		}
		if it.ID == "" || len(it.ID) > cinderline.MaxSetupItemID {
			s.log.Warn("setup window item ignored: its id is not one the app gives", "url", sc.URL, "kind", it.Kind)
			continue // a result naming it would make the app refuse every request after it
		}
		r, ok := s.handled[it.ID]
		if !ok {
			// Its own end too: the token check and other writes are waited for before anything is stored.
			addCtx, cancel := context.WithDeadline(ctx, sc.ExpiresAt)
			var err error
			r, err = manage.AddSetupItem(addCtx, s.paths, s.sec, s.version, sc, it)
			cancel()
			s.handled[it.ID] = r
			w.Handled = append(w.Handled, localapi.SetupHandled{Kind: it.Kind, ProjectKey: it.ProjectKey, Outcome: r.Outcome, Code: r.Code, At: s.now()})
			if err != nil {
				s.log.Warn("setup window item refused", "url", sc.URL, "kind", it.Kind, "project", it.ProjectKey, "outcome", r.Outcome, "code", r.Code, "err", err)
			} else {
				s.log.Info("setup window item handled: project added", "url", sc.URL, "kind", it.Kind, "project", it.ProjectKey, "outcome", r.Outcome)
				added = true
			}
		}
		if !slices.ContainsFunc(s.results, func(q cinderline.SetupResult) bool { return q.ID == r.ID }) {
			s.results = append(s.results, r)
		}
	}
	if added && s.reload != nil {
		if err := s.reload(); err != nil {
			s.log.Warn("the project a setup window added is served from the next start", "err", err)
		}
	}
}
