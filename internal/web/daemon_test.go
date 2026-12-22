package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/ca"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// CLR-303: stop and drain answer 204, flushed, before they call their func,
// which ends the server.
func TestAPIStopAndDrainAnswerFirst(t *testing.T) {
	for _, path := range []string{"/api/daemon/stop", "/api/daemon/drain"} {
		dir := t.TempDir()
		var w *httptest.ResponseRecorder
		called := false
		after := func() {
			called = true
			if w.Code != http.StatusNoContent || !w.Flushed {
				t.Errorf("%s: called at %d, flushed %v; want after a flushed 204", path, w.Code, w.Flushed)
			}
		}
		h := Handler(dir, port, Handlers{Stop: after, Drain: after})
		r := httptest.NewRequest("POST", path, nil)
		r.Host = "127.0.0.1:7420"
		r.Header.Set("Origin", "http://127.0.0.1:7420")
		r.AddCookie(&http.Cookie{Name: name.Name, Value: token(t, dir)})
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if !called || w.Code != http.StatusNoContent {
			t.Errorf("%s = %d, called %v; want 204 and the func", path, w.Code, called)
		}
	}
}

// CLR-303: rotate-ca replaces the CA in the state folder.
func TestAPIRotateCA(t *testing.T) {
	dir := t.TempDir()
	old, err := ca.Ensure(ca.Dir(dir), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(dir, port, Handlers{Paths: config.Paths{State: dir}, Log: slog.New(slog.DiscardHandler)})
	if w := send(t, h, "POST", token(t, dir), "/api/daemon/rotate-ca", ""); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s, want 204", w.Code, w.Body)
	}
	now, err := ca.Ensure(ca.Dir(dir), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if now.Cert.Equal(old.Cert) {
		t.Error("the CA was kept")
	}
}

// CLR-303, CLR-371: the update runs in the daemon: 202 once it started,
// 409 while one runs, the button's or the daemon's own, and its state shows
// in the status the page gets.
func TestAPIUpdate(t *testing.T) {
	dir := t.TempDir()
	var running atomic.Bool
	h := Handler(dir, port, Handlers{Status: func() localapi.Status {
		if running.Load() {
			return localapi.Status{Update: "running"}
		}
		return localapi.Status{}
	}, Update: func() bool { return running.CompareAndSwap(false, true) },
		Config: func() *config.Config { return &config.Config{WebLanguage: "nl"} }})
	tok := token(t, dir)
	if w := send(t, h, "POST", tok, "/api/daemon/update", ""); w.Code != http.StatusAccepted {
		t.Fatalf("POST = %d %s, want 202", w.Code, w.Body)
	}
	var st struct{ Update string }
	if getJSON(t, h, tok, "/api/status", &st); st.Update != "running" {
		t.Errorf("update %q while it runs, want running", st.Update)
	}
	if w := send(t, h, "POST", tok, "/api/daemon/update", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "er loopt al een update") {
		t.Errorf("second POST = %d %s, want 409 in Dutch", w.Code, w.Body)
	}
}
