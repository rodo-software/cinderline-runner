package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// setupApp answers each setup request with status, or with code when it is
// not 200, and records each request as the code and its body. An open
// answer carries items. It is also the instance a runner token "tok-KEY-…"
// is of project KEY, "tok-LOCKED-…" in use; every body it got is in bodies.
type setupApp struct {
	mu     sync.Mutex
	status string
	code   int
	items  string // the items of an open answer, a JSON array
	asked  []setupAsked
	polls  []string // each poll's bearer token
	bodies []string
	onAsk  func() // called as a setup request arrives
	onPoll func() // called as a token check arrives, after it is in polls
	// retryAfter is the Retry-After of an answer that is not 200.
	retryAfter string
	url        string
}

type setupAsked struct {
	Code string
	Body cinderline.SetupRequest
}

func newSetupApp(t *testing.T, status string) *setupApp {
	a := &setupApp{status: status, code: http.StatusOK, items: "[]"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		a.mu.Lock()
		defer a.mu.Unlock()
		a.bodies = append(a.bodies, string(raw))
		if r.Method+" "+r.URL.Path == "POST /api/runner/v2/poll" {
			a.polls = append(a.polls, bearer)
			if a.onPoll != nil {
				a.onPoll()
			}
			key, _, _ := strings.Cut(strings.TrimPrefix(bearer, "tok-"), "-")
			switch {
			case !strings.HasPrefix(bearer, "tok-"):
				w.WriteHeader(http.StatusUnauthorized)
			case key == "LOCKED":
				w.WriteHeader(http.StatusLocked)
				io.WriteString(w, `{"message":"another runner"}`)
			default:
				io.WriteString(w, `{"poll_after":30,"review_after":300,"project":{"key":"`+key+`","environment":"default","linked_projects":[]},"job":null,"stop":[]}`)
			}
			return
		}
		if r.Method+" "+r.URL.Path != "POST /api/runner/v2/setup" {
			http.NotFound(w, r)
			return
		}
		var body cinderline.SetupRequest
		_ = json.Unmarshal(raw, &body)
		if a.onAsk != nil {
			a.onAsk()
		}
		a.asked = append(a.asked, setupAsked{bearer, body})
		if a.code != http.StatusOK {
			if a.retryAfter != "" {
				w.Header().Set("Retry-After", a.retryAfter)
			}
			w.WriteHeader(a.code)
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		ws := ""
		if a.status == cinderline.SetupOpen {
			ws = `,"workspace":{"name":"Acme"},"items":` + a.items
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

// setItems makes items, a JSON array, the open answers' items.
func (a *setupApp) setItems(items string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.items = items
}

func (a *setupApp) pollCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.polls)
}

// clock is a time the test moves; one that a request moves is set under mu.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func newAsker(t *testing.T) (*setupAsker, *clock, *bytes.Buffer) {
	t.Helper()
	keyring.MockInit()
	clk := &clock{t: time.Now().Truncate(time.Second)}
	var log bytes.Buffer
	dir := t.TempDir()
	return &setupAsker{paths: config.Paths{Dir: dir, File: filepath.Join(dir, "config.json")}, sec: secrets.New(dir), version: "1.2.3", log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})), now: clk.now}, clk, &log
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

// CLR-505: an ended code whose delete fails still ends the window.
func TestSetupEndsWhenItsCodeCannotBeDeleted(t *testing.T) {
	s, clk, log := newAsker(t)
	// Made without a keychain, so in the file; a locked one makes none, as it may hold an earlier code.
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	a := newSetupApp(t, cinderline.SetupWaiting)
	ctx := context.Background()
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	s.ask(ctx)
	clk.t = sc.ExpiresAt
	s.ask(ctx)
	if n := len(a.requests()); n != 1 || s.status() != nil {
		t.Errorf("%d requests, status %+v; want one, and no window after its end", n, s.status())
	}
	if !strings.Contains(log.String(), "IsLocked") {
		t.Errorf("the log does not say the delete failed:\n%s", log)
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

// CLR-488: a fresh runner, before any config.json, opens no setup window by
// itself: nothing is sent and no code is stored until a person made one,
// then it asks with that one.
func TestSetupFreshRunnerAsksOnlyAfterACode(t *testing.T) {
	// The fallback file: the mock keychain is not safe for the asker's reads
	// while the test makes the code.
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	every := setupEvery
	t.Cleanup(func() { setupEvery = every }) // after the daemon's, registered later
	setupEvery = 10 * time.Millisecond
	a := newSetupApp(t, cinderline.SetupWaiting)
	p := paths(t)
	if err := os.RemoveAll(p.Dir); err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	time.Sleep(20 * setupEvery)
	st, err := c.Status(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	sec := secrets.New(p.State)
	if _, ok, _ := manage.StoredSetupCode(sec, time.Now()); ok || st.Setup != nil || len(a.requests()) != 0 {
		t.Fatalf("before a code: stored %v, status %+v, %d requests", ok, st.Setup, len(a.requests()))
	}
	sc, err := manage.MakeSetupCode(context.Background(), sec, "1.2.3", a.url, 24, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a setup request with the code made", func() bool {
		got := a.requests()
		return len(got) > 0 && got[0].Code == sc.Code
	})
}

// Tokens long enough for the redactor, of projects WEB and LOCKED.
const (
	webToken    = "tok-WEB-runner-token-of-the-window"
	lockedToken = "tok-LOCKED-runner-token-of-the-window"
	webGitToken = "git-token-typed-in-the-app-0123456789"
)

// CLR-486: an add_project item adds its project at the window's address,
// whatever address or other field it names; an unknown kind and a refused
// token change nothing. Each is handled once and reported at every request
// it arrives before, and no token is in the log, config.json or a body.
func TestSetupAddsTheProjectAnItemSends(t *testing.T) {
	s, clk, log := newAsker(t)
	reloads := 0
	s.reload = func() error { reloads++; return nil }
	a := newSetupApp(t, cinderline.SetupOpen)
	a.setItems(`[
		{"id":"i1","kind":"add_project","project_key":"WEB","runner_token":"` + webToken + `","no_repository":false,
		 "repository":"https://git.example.com/o/web","forge":null,"git_token":"` + webGitToken + `",
		 "url":"https://elsewhere.example.com","instance_url":"https://elsewhere.example.com","allow_hosts":["evil.example.com:443"]},
		{"id":"i2","kind":"remove_project","project_key":"API","runner_token":"` + webToken + `"},
		{"id":"i3","kind":"add_project","project_key":"LOCKED","runner_token":"` + lockedToken + `","no_repository":true}]`)
	ctx := context.Background()
	if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t); err != nil {
		t.Fatal(err)
	}
	want := []cinderline.SetupResult{{ID: "i1", Outcome: "added"}, {ID: "i2", Outcome: "refused", Code: "unknown_kind"}, {ID: "i3", Outcome: "refused", Code: "runner_token_in_use"}}
	for i := range 3 {
		s.ask(ctx)
		clk.t = clk.t.Add(setupEvery)
		got := a.requests()
		if i > 0 && !reflect.DeepEqual(got[i].Body.Results, want) {
			t.Errorf("request %d results %+v, want %+v", i, got[i].Body.Results, want)
		}
	}
	if r := a.requests()[0].Body.Results; r != nil {
		t.Errorf("the first request has results %+v", r)
	}
	cfg, err := manage.Load(s.paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Projects) != 1 || cfg.Projects[0].URL != a.url || cfg.Projects[0].Key != "WEB" || cfg.Projects[0].Repository != "https://git.example.com/o/web" || cfg.Projects[0].Forge != "" || len(cfg.AllowHosts)+len(cfg.Projects[0].AllowHosts) != 0 {
		t.Errorf("config %+v, want only WEB at %s", cfg, a.url)
	}
	if v, _, _ := s.sec.Get(cfg.Projects[0], secrets.GitToken); v != webGitToken {
		t.Error("the git token is not stored")
	}
	if n := a.pollCount(); n != 2 || reloads != 1 {
		t.Errorf("%d token checks, %d reloads; want each add_project item checked once, one reload", n, reloads)
	}
	w := s.status()
	if w == nil || len(w.Handled) != 3 || w.Handled[0].ProjectKey != "WEB" || w.Handled[0].Outcome != "added" || w.Handled[1].Code != "unknown_kind" {
		t.Errorf("status %+v, want the three items handled", w)
	}
	raw, _ := json.Marshal(w)
	file, _ := os.ReadFile(s.paths.File)
	for _, tok := range []string{webToken, lockedToken, webGitToken} {
		for what, v := range map[string]string{"log": log.String(), "config.json": string(file), "status": string(raw), "a request body": strings.Join(a.bodies, "\n")} {
			if strings.Contains(v, tok) {
				t.Errorf("the %s holds a token:\n%s", what, v)
			}
		}
	}
	if !strings.Contains(log.String(), "project=WEB outcome=added") || !strings.Contains(log.String(), "project=LOCKED outcome=refused code=runner_token_in_use") {
		t.Errorf("the log does not name each item:\n%s", log)
	}
}

// CLR-486: a result is sent until a request carrying it succeeded.
func TestSetupResultsUntilSent(t *testing.T) {
	s, clk, _ := newAsker(t)
	a := newSetupApp(t, cinderline.SetupOpen)
	a.setItems(`[{"id":"i1","kind":"add_project","project_key":"WEB","runner_token":"` + webToken + `","no_repository":true}]`)
	ctx := context.Background()
	if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t); err != nil {
		t.Fatal(err)
	}
	s.ask(ctx)
	a.answer(cinderline.SetupOpen, http.StatusInternalServerError)
	s.ask(ctx)
	a.answer(cinderline.SetupClosed, http.StatusOK) // counts also when the window closed meanwhile
	s.ask(ctx)
	added := []cinderline.SetupResult{{ID: "i1", Outcome: "added"}}
	got := a.requests()
	if len(got) != 3 || got[0].Body.Results != nil || !reflect.DeepEqual(got[1].Body.Results, added) || !reflect.DeepEqual(got[2].Body.Results, added) {
		t.Errorf("requests %+v; want the result in the failed one and the one after", got)
	}
	if len(s.results) != 0 {
		t.Errorf("results %+v kept after they were sent", s.results)
	}
}

// CLR-513: an item id is remembered within its window only: an item of a
// later window with the same id is handled, and its own result is sent.
func TestSetupSameItemIDInALaterWindow(t *testing.T) {
	s, clk, _ := newAsker(t)
	a := newSetupApp(t, cinderline.SetupOpen)
	ctx := context.Background()
	window := func(item string) []cinderline.SetupResult {
		t.Helper()
		a.setItems("[" + item + "]")
		if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t); err != nil {
			t.Fatal(err)
		}
		s.ask(ctx)
		s.ask(ctx) // carries the result
		got := a.requests()
		return got[len(got)-1].Body.Results
	}
	if got, want := window(`{"id":"1","kind":"add_project","project_key":"WEB","runner_token":"`+webToken+`","no_repository":true}`), []cinderline.SetupResult{{ID: "1", Outcome: "added"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("first window's results %+v, want %+v", got, want)
	}
	if got, want := window(`{"id":"1","kind":"add_project","project_key":"LOCKED","runner_token":"`+lockedToken+`","no_repository":true}`), []cinderline.SetupResult{{ID: "1", Outcome: "refused", Code: "runner_token_in_use"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("second window's results %+v, want %+v", got, want)
	}
	if n := a.pollCount(); n != 2 {
		t.Errorf("%d token checks, want one per window", n)
	}
}

// CLR-486: an answer that arrives after the end, by the runner's clock,
// changes nothing.
func TestSetupItemsAfterTheEnd(t *testing.T) {
	s, clk, _ := newAsker(t)
	s.reload = func() error { t.Error("reloaded"); return nil }
	a := newSetupApp(t, cinderline.SetupOpen)
	a.setItems(`[{"id":"i1","kind":"add_project","project_key":"WEB","runner_token":"` + webToken + `","no_repository":true}]`)
	ctx := context.Background()
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	a.onAsk = func() { clk.mu.Lock(); clk.t = sc.ExpiresAt; clk.mu.Unlock() }
	s.ask(ctx)
	if _, err := os.Stat(s.paths.File); err == nil || a.pollCount() != 0 || len(s.results) != 0 {
		t.Errorf("config.json %v, %d token checks, results %+v; want nothing", err, a.pollCount(), s.results)
	}
	if w := s.status(); w != nil && len(w.Handled) != 0 {
		t.Errorf("handled %+v", w.Handled)
	}
}

// CLR-496: once a person closed the window or made a new code, nothing more
// comes through the old one: not the answer of the request under way, not
// the item whose token is being checked, not the items after it. What was
// added before stays, and is served.
func TestSetupItemsAfterTheClose(t *testing.T) {
	for _, tt := range []struct {
		name  string
		check int // the token check the close comes during; 0: the setup request
		added int
	}{
		{"during the request", 0, 0},
		{"during the first item's check", 1, 0},
		{"during the second item's check", 2, 1},
	} {
		for _, replaced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, replaced %v", tt.name, replaced), func(t *testing.T) {
				s, clk, _ := newAsker(t)
				reloads := 0
				s.reload = func() error { reloads++; return nil }
				a := newSetupApp(t, cinderline.SetupOpen)
				a.setItems(`[{"id":"i1","kind":"add_project","project_key":"WEB","runner_token":"` + webToken + `","no_repository":true},
					{"id":"i2","kind":"add_project","project_key":"API","runner_token":"tok-API-runner-token-of-the-window","no_repository":true},
					{"id":"i3","kind":"add_project","project_key":"DOCS","runner_token":"tok-DOCS-runner-token-of-the-window","no_repository":true}]`)
				ctx := context.Background()
				sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
				if err != nil {
					t.Fatal(err)
				}
				// Not CloseSetupCode: its closing request would wait for this one's answer.
				end := func() {
					if len(a.polls) != tt.check {
						return
					}
					if err := manage.ForgetSetupCode(s.sec, sc.Code); err != nil {
						t.Error(err)
					}
					if replaced {
						if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t); err != nil {
							t.Error(err)
						}
					}
				}
				a.onAsk, a.onPoll = end, end
				s.ask(ctx)
				cfg, err := manage.Load(s.paths)
				if err != nil {
					t.Fatal(err)
				}
				if len(cfg.Projects) != tt.added || a.pollCount() != tt.check || reloads != tt.added {
					t.Errorf("projects %+v, %d token checks, %d reloads; want %d, %d, %d", cfg.Projects, a.pollCount(), reloads, tt.added, tt.check, tt.added)
				}
				if _, ok, _ := manage.StoredSetupCode(s.sec, clk.t); ok != replaced {
					t.Errorf("a code is stored: %v, want %v", ok, replaced)
				}
			})
		}
	}
}

// CLR-496: a request a Retry-After holds back is not sent once its code was
// closed during the wait.
func TestSetupHeldRequestAfterTheClose(t *testing.T) {
	s, clk, _ := newAsker(t)
	// The fallback file: the mock keychain is not safe for the close beside the ask.
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	a := newSetupApp(t, cinderline.SetupWaiting)
	a.answer("", http.StatusTooManyRequests)
	a.retryAfter = "1"
	ctx := context.Background()
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	s.ask(ctx)
	a.answer(cinderline.SetupWaiting, http.StatusOK)
	var closing sync.WaitGroup
	closing.Go(func() {
		time.Sleep(200 * time.Millisecond) // the ask below is waiting
		if err := manage.ForgetSetupCode(s.sec, sc.Code); err != nil {
			t.Error(err)
		}
	})
	s.ask(ctx)
	closing.Wait()
	if n := len(a.requests()); n != 1 {
		t.Errorf("%d requests, want only the one before the close", n)
	}
}

// CLR-486: the daemon serves a project a setup window added without a
// restart, and no token is in a file of the runner's but the secrets.
func TestSetupAddedProjectIsServed(t *testing.T) {
	keyring.MockInit()
	every := setupEvery
	t.Cleanup(func() { setupEvery = every })
	setupEvery = 50 * time.Millisecond
	a := newSetupApp(t, cinderline.SetupOpen)
	a.setItems(`[{"id":"i1","kind":"add_project","project_key":"WEB","runner_token":"` + webToken + `","repository":"https://git.example.com/o/web","git_token":"` + webGitToken + `"}]`)
	p := paths(t)
	writeConfig(t, p)
	if _, err := manage.MakeSetupCode(context.Background(), secrets.New(p.State), "1.2.3", a.url, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	waitFor(t, "the project in the status", func() bool { _, ok := status(t, c)["WEB"]; return ok })
	waitFor(t, "the project's loop to poll", func() bool { return a.pollCount() >= 2 })
	_ = filepath.WalkDir(p.Dir, func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && path != filepath.Join(p.State, "secrets.json") {
			b, _ := os.ReadFile(path)
			for _, tok := range []string{webToken, webGitToken} {
				if strings.Contains(string(b), tok) {
					t.Errorf("%s holds a token", path)
				}
			}
		}
		return nil
	})
	for _, b := range a.bodies {
		if strings.Contains(b, webToken) || strings.Contains(b, webGitToken) {
			t.Errorf("a request body holds a token: %s", b)
		}
	}
}

// CLR-487: a poke, the page's after it made or closed a code, makes the
// asker read the code at once instead of at the next interval, so the
// page's status shows the new window, or none, within its stream's second.
func TestSetupPokeAsksAtOnce(t *testing.T) {
	every := setupEvery
	t.Cleanup(func() { setupEvery = every }) // after run's end, registered later
	setupEvery = time.Hour
	s, clk, _ := newAsker(t)
	s.wake = make(chan struct{}, 1)
	a := newSetupApp(t, cinderline.SetupWaiting)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 1, clk.now()); err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	running.Go(func() { s.run(ctx) })
	t.Cleanup(func() { cancel(); running.Wait() })
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for start := time.Now(); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatalf("no %s", what)
			}
		}
	}
	waitFor("first ask", func() bool { return len(a.requests()) == 1 })
	sc, err := manage.MakeSetupCode(ctx, s.sec, "1.2.3", a.url, 24, clk.now())
	if err != nil {
		t.Fatal(err)
	}
	s.poke()
	waitFor("window of the new code", func() bool { w := s.status(); return w != nil && w.Until.Equal(sc.ExpiresAt) })
	if _, _, err := manage.CloseSetupCode(ctx, s.sec, "1.2.3", clk.now()); err != nil {
		t.Fatal(err)
	}
	s.poke()
	s.poke() // a second one waits with the first, never blocks
	waitFor("end of the window", func() bool { return s.status() == nil })
}
