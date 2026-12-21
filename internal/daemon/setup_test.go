package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// setupApp answers each setup request with status, or with code when it is
// not 200, and records each request as the code and its body.
type setupApp struct {
	mu     sync.Mutex
	status string
	code   int
	asked  []setupAsked
	url    string
}

type setupAsked struct {
	Code string
	Body cinderline.SetupRequest
}

func newSetupApp(t *testing.T, status string) *setupApp {
	a := &setupApp{status: status, code: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "POST /api/runner/v2/setup" {
			http.NotFound(w, r)
			return
		}
		var body cinderline.SetupRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked = append(a.asked, setupAsked{strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), body})
		if a.code != http.StatusOK {
			w.WriteHeader(a.code)
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		ws := ""
		if a.status == cinderline.SetupOpen {
			ws = `,"workspace":{"name":"Acme"},"items":[]`
		}
		io.WriteString(w, `{"status":"`+a.status+`"`+ws+`}`)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

func (a *setupApp) requests() []setupAsked {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]setupAsked(nil), a.asked...)
}

func (a *setupApp) answer(status string, code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status, a.code = status, code
}

// clock is a time the test moves.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newAsker(t *testing.T) (*setupAsker, *clock, *bytes.Buffer) {
	t.Helper()
	keyring.MockInit()
	clk := &clock{time.Now().Truncate(time.Second)}
	var log bytes.Buffer
	return &setupAsker{sec: secrets.New(t.TempDir()), version: "1.2.3", log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})), now: clk.now}, clk, &log
}

// Decision 2026-12-21-setup-window: without a code nothing is sent; with
// one, each interval sends one request with the code and its end, until the
// end passes by the runner's clock.
func TestSetupAsksUntilItsEnd(t *testing.T) {
	s, clk, log := newAsker(t)
	a := newSetupApp(t, cinderline.SetupWaiting)
	ctx := context.Background()
	s.ask(ctx)
	if n := len(a.requests()); n != 0 || s.status() != nil {
		t.Fatalf("%d requests without a code, status %+v", n, s.status())
	}
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		s.ask(ctx)
		clk.t = clk.t.Add(setupEvery)
		got := a.requests()
		if len(got) != i+1 || got[i].Code != sc.Code || !got[i].Body.ExpiresAt.Equal(sc.ExpiresAt) || got[i].Body.Closing {
			t.Fatalf("ask %d: requests %+v, want the code and its end %v", i, got, sc.ExpiresAt)
		}
	}
	if w := s.status(); w == nil || w.URL != a.url || !w.Until.Equal(sc.ExpiresAt) || w.State != cinderline.SetupWaiting {
		t.Errorf("status %+v, want waiting at %s until %v", w, a.url, sc.ExpiresAt)
	}
	a.answer(cinderline.SetupOpen, http.StatusOK)
	s.ask(ctx)
	if w := s.status(); w == nil || w.State != cinderline.SetupOpen || w.Workspace != "Acme" {
		t.Errorf("status %+v, want open for Acme", w)
	}
	// No answer extends it: at the end, nothing more is sent and the code is forgotten.
	clk.t = sc.ExpiresAt
	n := len(a.requests())
	s.ask(ctx)
	s.ask(ctx)
	if got := len(a.requests()); got != n {
		t.Errorf("%d requests after the end", got-n)
	}
	if s.status() != nil {
		t.Errorf("status %+v after the end", s.status())
	}
	if _, _, err := s.sec.Get(secrets.Runner, secrets.SetupCode); err == nil {
		t.Error("the ended code is still stored")
	}
	if strings.Contains(log.String(), sc.Code) {
		t.Errorf("the code is in the log:\n%s", log)
	}
}

// A closed answer ends the window: no request after it.
func TestSetupStopsWhenTheAppClosesIt(t *testing.T) {
	s, clk, _ := newAsker(t)
	a := newSetupApp(t, cinderline.SetupClosed)
	ctx := context.Background()
	if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 24, clk.t); err != nil {
		t.Fatal(err)
	}
	s.ask(ctx)
	a.answer(cinderline.SetupOpen, http.StatusOK) // were it asked again
	for range 3 {
		clk.t = clk.t.Add(setupEvery)
		s.ask(ctx)
	}
	if n := len(a.requests()); n != 1 || s.status() != nil {
		t.Errorf("%d requests, status %+v; want one, and none after closed", n, s.status())
	}
	if _, ok, _ := manage.StoredSetupCode(s.sec, clk.t); ok {
		t.Error("the closed code is still stored")
	}
}

// A person's close sends one request with closing, and the daemon none
// after it; a new code replaces the old one, which no later request holds.
func TestSetupCloseAndNewCode(t *testing.T) {
	s, clk, _ := newAsker(t)
	a := newSetupApp(t, cinderline.SetupWaiting)
	ctx := context.Background()
	old, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	s.ask(ctx)
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 24, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	replaced := len(a.requests())
	for range 2 {
		clk.t = clk.t.Add(setupEvery)
		s.ask(ctx)
	}
	for i, r := range a.requests()[replaced:] {
		if r.Code != sc.Code || !r.Body.ExpiresAt.Equal(sc.ExpiresAt) {
			t.Errorf("request %d after the new code: %+v", i, r)
		}
	}
	if w := s.status(); w == nil || !w.Until.Equal(sc.ExpiresAt) {
		t.Errorf("status %+v, want the new code's end", w)
	}
	closed, notTold, err := manage.CloseSetupCode(ctx, s.sec, "1.2.3", clk.t)
	if err != nil || notTold != nil || closed.Code != sc.Code {
		t.Fatalf("close: %+v %v %v", closed, notTold, err)
	}
	closing := len(a.requests())
	for range 3 {
		clk.t = clk.t.Add(setupEvery)
		s.ask(ctx)
	}
	got := a.requests()
	if len(got) != closing || !got[closing-1].Body.Closing || got[closing-1].Code != sc.Code {
		t.Errorf("requests %+v; want the last one closing, none after it", got)
	}
	for i, r := range got[1:] {
		if r.Code == old.Code && !r.Body.Closing {
			t.Errorf("request %d holds the replaced code", i+1)
		}
	}
	if s.status() != nil {
		t.Errorf("status %+v after close", s.status())
	}
}

// A 404 is said once, in the log and the status, and the window stays.
func TestSetupNotKnownByTheApp(t *testing.T) {
	s, clk, log := newAsker(t)
	a := newSetupApp(t, "")
	a.answer("", http.StatusNotFound)
	ctx := context.Background()
	if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		s.ask(ctx)
		clk.t = clk.t.Add(setupEvery)
	}
	if n := strings.Count(log.String(), "does not know setup codes"); n != 1 {
		t.Errorf("said %d times in the log:\n%s", n, log)
	}
	if w := s.status(); w == nil || !w.Unknown {
		t.Errorf("status %+v, want the window, unknown to the app", w)
	}
	if n := len(a.requests()); n != 3 {
		t.Errorf("%d requests, want one per interval", n)
	}
	a.answer(cinderline.SetupWaiting, http.StatusOK) // an app update brought them
	s.ask(ctx)
	if w := s.status(); w == nil || w.Unknown || w.State != cinderline.SetupWaiting {
		t.Errorf("status %+v after the update", w)
	}
}

// The daemon asks with zero projects, and the code is in no log line,
// transcript, config.json or status.
func TestSetupWithoutProjects(t *testing.T) {
	keyring.MockInit()
	every := setupEvery
	t.Cleanup(func() { setupEvery = every }) // after the daemon's, registered later
	setupEvery = 50 * time.Millisecond
	a := newSetupApp(t, cinderline.SetupOpen)
	p := paths(t)
	writeConfig(t, p)
	sc, err := manage.MakeSetupCode(context.Background(), secrets.New(p.State), "1.2.3", a.url, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	waitFor(t, "two setup requests", func() bool { return len(a.requests()) >= 2 })
	var st localapi.Status
	waitFor(t, "the open window in the status", func() bool {
		st, err = c.Status(ctxT(t))
		return err == nil && st.Setup != nil && st.Setup.State == cinderline.SetupOpen
	})
	if st.Setup.Workspace != "Acme" || st.Setup.URL != a.url || !st.Setup.Until.Equal(sc.ExpiresAt) {
		t.Errorf("status %+v", st.Setup)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), sc.Code) {
		t.Errorf("the code is in the status: %s", raw)
	}
	_ = filepath.WalkDir(p.Dir, func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && path != filepath.Join(p.State, "secrets.json") {
			if b, _ := os.ReadFile(path); strings.Contains(string(b), sc.Code) {
				t.Errorf("%s holds the code", path)
			}
		}
		return nil
	})
	if b, _ := os.ReadFile(p.Log); !strings.Contains(string(b), "setup window open") {
		t.Errorf("the log does not say the window is open:\n%s", b)
	}
}
