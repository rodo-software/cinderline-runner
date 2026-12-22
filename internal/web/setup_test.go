package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// setupPage is the page on a fresh state folder, with an app at url that
// records each setup request's bearer token and body and answers closed.
type setupPage struct {
	h     http.Handler
	tok   string
	sec   *secrets.Secrets
	url   string
	pokes int

	mu    sync.Mutex
	asked []string // "token body"
}

func newSetupPage(t *testing.T) *setupPage {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	p := &setupPage{sec: secrets.New(dir)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.asked = append(p.asked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+" "+string(b))
		p.mu.Unlock()
		io.WriteString(w, `{"status":"closed"}`)
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	paths := config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: dir}
	p.h = Handler(dir, port, Handlers{Paths: paths, Secrets: p.sec, Version: "1.2.3", Log: slog.New(slog.DiscardHandler),
		SetupChanged: func() { p.pokes++ }, Status: func() localapi.Status { return localapi.Status{} }})
	p.tok = token(t, dir)
	return p
}

func (p *setupPage) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.asked...)
}

// make sends POST /api/setup-code with body and returns the code made.
func (p *setupPage) make(t *testing.T, body string) manage.SetupCode {
	t.Helper()
	w := send(t, p.h, "POST", p.tok, "/api/setup-code", body)
	var sc manage.SetupCode
	if json.Unmarshal(w.Body.Bytes(), &sc); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST %s = %d %v %s, want 200, not stored", body, w.Code, w.Header(), w.Body)
	}
	return sc
}

// CLR-487: the page makes the code `setup-code` makes, the one the daemon
// then asks with, and only that answer holds it; a new code ends the open
// one as the CLI's does.
func TestAPISetupCodeMake(t *testing.T) {
	p := newSetupPage(t)
	start := time.Now()
	sc := p.make(t, `{"url": "`+p.url+`/", "hours": 1}`)
	stored, ok, err := manage.StoredSetupCode(p.sec, time.Now())
	if err != nil || !ok || stored != sc || !regexp.MustCompile(`^cls_[0-9a-f]{64}$`).MatchString(sc.Code) || sc.URL != p.url {
		t.Fatalf("answered %+v, stored %+v %v %v", sc, stored, ok, err)
	}
	if end := start.Add(time.Hour).Truncate(time.Second); sc.ExpiresAt.Before(end) || sc.ExpiresAt.After(end.Add(2*time.Second)) {
		t.Errorf("ends at %v, want an hour from %v", sc.ExpiresAt, start)
	}
	if p.pokes != 1 {
		t.Errorf("%d pokes, want the daemon told once", p.pokes)
	}
	for _, path := range []string{"/api/status", "/api/config", "/api/keys"} {
		if w := doTo(t, p.h, "GET", path, p.tok, nil); strings.Contains(w.Body.String(), sc.Code) {
			t.Errorf("GET %s holds the code: %s", path, w.Body)
		}
	}
	next := p.make(t, `{"url": "`+p.url+`", "hours": 24}`)
	if got := p.requests(); len(got) != 1 || !strings.HasPrefix(got[0], sc.Code+" ") || !strings.Contains(got[0], `"closing":true`) {
		t.Errorf("app got %q, want the old code closed", got)
	}
	if stored, _, _ := manage.StoredSetupCode(p.sec, time.Now()); stored != next || !next.ExpiresAt.After(sc.ExpiresAt.Add(22*time.Hour)) {
		t.Errorf("stored %+v, want the 24-hour code %+v", stored, next)
	}
}

// 1 and 24 hours are the only ones, and the address is checked as Add
// project checks it; a refusal names its field, and stores nothing.
func TestAPISetupCodeRefuses(t *testing.T) {
	p := newSetupPage(t)
	for body, field := range map[string]string{
		`{"url": "` + p.url + `", "hours": 2}`:                   "hours",
		`{"url": "` + p.url + `", "hours": 0}`:                   "hours",
		`{"url": "` + p.url + `", "hours": 25}`:                  "hours",
		`{"url": "` + p.url + `", "hours": -1}`:                  "hours",
		`{"url": "` + p.url + `"}`:                               "hours",
		`{"url": "` + p.url + `", "hours": "1"}`:                 "hours",
		`{"url": "` + p.url + `", "hours": 1.5}`:                 "hours",
		`{"url": "http://cl.example.com", "hours": 1}`:           "url",
		`{"url": "", "hours": 1}`:                                "url",
		`{"url": "` + p.url + `", "hours": 1, "code": "cls_00"}`: "",
	} {
		w := send(t, p.h, "POST", p.tok, "/api/setup-code", body)
		var e struct{ Error, Field string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || e.Error == "" || e.Field != field {
			t.Errorf("%s = %d %s, want 400 at field %q", body, w.Code, w.Body, field)
		}
	}
	if _, ok, _ := manage.StoredSetupCode(p.sec, time.Now()); ok || p.pokes != 0 {
		t.Errorf("a refused code was stored, or the daemon told (%d)", p.pokes)
	}
}

// "Close now" ends the window as `setup-code close` does: the code is
// forgotten and the app told, best effort; the answer says which happened.
func TestAPISetupCodeClose(t *testing.T) {
	p := newSetupPage(t)
	closeNow := func() (closed, told bool) {
		t.Helper()
		w := send(t, p.h, "DELETE", p.tok, "/api/setup-code", "")
		var b struct{ Closed, Told bool }
		if err := json.Unmarshal(w.Body.Bytes(), &b); w.Code != http.StatusOK || err != nil {
			t.Fatalf("DELETE = %d %s", w.Code, w.Body)
		}
		return b.Closed, b.Told
	}
	if closed, told := closeNow(); closed || !told {
		t.Errorf("without a code: closed %v told %v, want neither closed nor a failure", closed, told)
	}
	sc := p.make(t, `{"url": "`+p.url+`", "hours": 1}`)
	if closed, told := closeNow(); !closed || !told {
		t.Errorf("closed %v told %v, want both", closed, told)
	}
	if _, ok, _ := manage.StoredSetupCode(p.sec, time.Now()); ok {
		t.Error("the closed code is still stored")
	}
	if got := p.requests(); len(got) != 1 || !strings.HasPrefix(got[0], sc.Code+" ") || !strings.Contains(got[0], `"closing":true`) {
		t.Errorf("app got %q, want one closing request with the code", got)
	}
	if p.pokes != 3 {
		t.Errorf("%d pokes, want one per make and close", p.pokes)
	}
	// An app that cannot be reached is not told; the code is forgotten all the same.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	p.make(t, `{"url": "`+gone.URL+`", "hours": 1}`)
	if closed, told := closeNow(); !closed || told {
		t.Errorf("closed %v told %v, want closed and not told", closed, told)
	}
	if _, ok, _ := manage.StoredSetupCode(p.sec, time.Now()); ok {
		t.Error("the code is still stored")
	}
}

// Making and closing keep the page's checks: without its cookie, with a
// foreign Host or from another origin, nothing is made or closed.
func TestAPISetupCodeGuarded(t *testing.T) {
	p := newSetupPage(t)
	body := `{"url": "` + p.url + `", "hours": 1}`
	try := func(method, what string, edit func(*http.Request), want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/setup-code", strings.NewReader(body))
		r.Host = "127.0.0.1:7420"
		r.Header.Set("Origin", "http://127.0.0.1:7420")
		r.AddCookie(&http.Cookie{Name: name.Name, Value: p.tok})
		edit(r)
		w := httptest.NewRecorder()
		p.h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s: %d, want %d", method, what, w.Code, want)
		}
	}
	for _, method := range []string{"POST", "DELETE"} {
		if method == "DELETE" {
			p.make(t, body)
		}
		try(method, "without the cookie", func(r *http.Request) { r.Header.Del("Cookie") }, http.StatusUnauthorized)
		try(method, "with a wrong token", func(r *http.Request) {
			r.Header.Del("Cookie")
			r.AddCookie(&http.Cookie{Name: name.Name, Value: strings.Repeat("0", 64)})
		}, http.StatusUnauthorized)
		try(method, "with a foreign Host", func(r *http.Request) { r.Host = "evil.example:7420" }, http.StatusForbidden)
		try(method, "from another origin", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }, http.StatusForbidden)
		try(method, "without an origin", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden)
		_, ok, _ := manage.StoredSetupCode(p.sec, time.Now())
		if method == "POST" && ok || method == "DELETE" && !ok {
			t.Errorf("%s refused, yet the code is stored: %v", method, ok)
		}
	}
	if p.pokes != 1 {
		t.Errorf("%d pokes, want only the test's own make", p.pokes)
	}
}
