package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// releaseServer serves GitHub's latest release as answer gives it and
// counts the requests.
func releaseServer(t *testing.T, answer func(w http.ResponseWriter)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		answer(w)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// lockedBuffer is a log both a test and Run's goroutine write.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newReleasesTo(url, version string, log *lockedBuffer) *releases {
	r := newReleases(version, slog.New(slog.NewTextHandler(log, nil)))
	r.url, r.http = url, &http.Client{Timeout: 200 * time.Millisecond}
	return r
}

func TestReleaseCheckTellsWhetherTheRunnerIsBehind(t *testing.T) {
	published := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		tag, latest string
		behind      bool
	}{
		{"v1.3.0", "1.3.0", true},
		{"1.10.0", "1.10.0", true}, // numbers, not text
		{"v1.2.3.1", "1.2.3.1", true},
		{"v1.2.3", "1.2.3", false},
		{"v1.2", "1.2", false},
		{"v0.9.9", "0.9.9", false},
	} {
		tag := c.tag
		srv, _ := releaseServer(t, func(w http.ResponseWriter) {
			w.Write([]byte(`{"tag_name":"` + tag + `","published_at":"2026-12-01T10:00:00Z","assets":[]}`))
		})
		r := newReleasesTo(srv.URL, "1.2.3", &lockedBuffer{})
		if got := r.Latest(); got != nil {
			t.Fatalf("before the first check: %+v, want nil", got)
		}
		r.check(context.Background())
		want := localapi.Release{Latest: c.latest, Published: published, Behind: c.behind}
		if got := r.Latest(); got == nil || *got != want {
			t.Errorf("tag %s: %+v, want %+v", c.tag, got, want)
		}
	}
}

func TestAFailedReleaseCheckKeepsTheLastAndWarns(t *testing.T) {
	for what, answer := range map[string]func(w http.ResponseWriter){
		"a tag that is not digits and dots": func(w http.ResponseWriter) {
			w.Write([]byte(`{"tag_name":"v1.4.0-rc1","published_at":"2026-12-02T10:00:00Z"}`))
		},
		"a tag that is a word": func(w http.ResponseWriter) {
			w.Write([]byte(`{"tag_name":"latest","published_at":"2026-12-02T10:00:00Z"}`))
		},
		"no publication time": func(w http.ResponseWriter) { w.Write([]byte(`{"tag_name":"v1.4.0"}`)) },
		"a non-200 answer":    func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) },
		"a timeout":           func(w http.ResponseWriter) { time.Sleep(time.Second) },
	} {
		failing := atomic.Bool{}
		srv, _ := releaseServer(t, func(w http.ResponseWriter) {
			if failing.Load() {
				answer(w)
				return
			}
			w.Write([]byte(`{"tag_name":"v1.3.0","published_at":"2026-12-01T10:00:00Z"}`))
		})
		log := &lockedBuffer{}
		r := newReleasesTo(srv.URL, "1.2.3", log)
		r.check(context.Background())
		before := *r.Latest()
		failing.Store(true)
		r.check(context.Background())
		if got := r.Latest(); got == nil || *got != before {
			t.Errorf("%s: %+v, want the last result %+v kept", what, got, before)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != 1 {
			t.Errorf("%s: %d warnings, want 1:\n%s", what, n, log)
		}
	}
}

func TestNoReleaseCheckForADevBuildOrADownloadURL(t *testing.T) {
	for what, c := range map[string]struct{ version, url string }{
		"a dev build":             {"dev", ""},
		"a version with a suffix": {"1.2.3-rc1", ""},
		"a set download URL":      {"1.2.3", "http://127.0.0.1:1/download"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Setenv(strings.ToUpper(name.Name)+"_DOWNLOAD_URL", c.url)
			srv, n := releaseServer(t, func(w http.ResponseWriter) {})
			r := newReleasesTo(srv.URL, c.version, &lockedBuffer{})
			r.UpgradeRequired()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			r.Run(ctx) // returns at once: no check
			if ctx.Err() != nil || n.Load() != 0 || r.Latest() != nil {
				t.Errorf("Run waited or asked: %d requests, %+v", n.Load(), r.Latest())
			}
		})
	}
}

func TestA426ChecksAtOnce(t *testing.T) {
	t.Setenv(strings.ToUpper(name.Name)+"_DOWNLOAD_URL", "")
	srv, n := releaseServer(t, func(w http.ResponseWriter) {
		w.Write([]byte(`{"tag_name":"v1.3.0","published_at":"2026-12-01T10:00:00Z"}`))
	})
	r := newReleasesTo(srv.URL, "1.2.3", &lockedBuffer{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	r.UpgradeRequired()
	waitFor(t, "the check after a 426", func() bool { return r.Latest() != nil })
	if n.Load() != 1 {
		t.Errorf("%d requests, want 1", n.Load())
	}
}
