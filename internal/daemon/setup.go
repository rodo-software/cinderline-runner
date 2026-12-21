package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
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
	sec     *secrets.Secrets
	version string
	log     *slog.Logger
	now     func() time.Time // the runner's clock, which alone ends a code

	mu     sync.Mutex
	window *localapi.SetupWindow // for the status; nil: no code

	// Only run's goroutine uses these.
	code    string // the code window and c are for
	c       *cinderline.Client
	unknown bool   // the 404 is logged, once per code
	closed  string // the code the app answered closed, never asked with again
}

// run asks at once and then once per interval until ctx is done.
func (s *setupAsker) run(ctx context.Context) {
	for {
		s.ask(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(setupEvery):
		}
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
	return &w
}

// ask sends one setup request when the runner holds a code that has not
// ended, and keeps what the app answered. A failure is retried at the next
// interval. No log line holds the code: the client logs only the path.
func (s *setupAsker) ask(ctx context.Context) {
	sc, ok, err := manage.StoredSetupCode(s.sec, s.now())
	if err != nil {
		s.log.Warn("setup code could not be read", "err", err)
		return
	}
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
		s.code, s.unknown = sc.Code, false
		w = &localapi.SetupWindow{URL: sc.URL, Until: sc.ExpiresAt, State: cinderline.SetupWaiting}
		s.set(w)
		s.log.Info("setup window waiting for its code to be entered", "url", sc.URL, "until", sc.ExpiresAt)
	}
	// Never past the end, counted on the runner's clock, which alone ends
	// the code; nor past the interval, so a long Retry-After cannot hold a
	// request with a code that was closed meanwhile.
	askCtx, cancel := context.WithTimeout(ctx, min(sc.ExpiresAt.Sub(s.now()), setupEvery))
	defer cancel()
	ans, err := s.c.Setup(askCtx, cinderline.SetupRequest{ExpiresAt: sc.ExpiresAt})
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
