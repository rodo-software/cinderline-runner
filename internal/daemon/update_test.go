package daemon

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/web"
)

// CLR-303: an update from the page drains the daemon, and Run then returns
// ErrRestart, so `run` runs the new binary in its place (decision
// 2026-11-28-update-restart).
func TestUpdateFromThePageRestarts(t *testing.T) {
	keyring.MockInit()
	defer func(x func(context.Context, []string, ...string) (string, error)) { webExec = x }(webExec)
	answered := make(chan struct{}) // the update takes longer than its answer, or the restart closes the page before it
	webExec = func(_ context.Context, _ []string, argv ...string) (string, error) {
		<-answered
		if argv[len(argv)-1] == "version" {
			return name.Name + " 9.9.9\n", nil
		}
		return "", nil // the install script and update --refresh
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	p := paths(t)
	if err := (&config.Config{Projects: []config.Project{}, Web: "on", WebPort: port}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	_, done := start(t, p)
	tok, err := web.Token(p.State)
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	var resp *http.Response
	waitFor(t, "the page", func() bool {
		req, _ := http.NewRequest("POST", origin+"/api/daemon/update", strings.NewReader(""))
		req.Header.Set("Origin", origin)
		req.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
		resp, err = http.DefaultClient.Do(req)
		return err == nil
	})
	close(answered)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/daemon/update = %d, want 202", resp.StatusCode)
	}
	select {
	case err := <-done:
		if err != ErrRestart {
			t.Fatalf("Run = %v, want ErrRestart", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the update")
	}
}

// CLR-464: a plain drain asked for once an update's restart drain has begun
// wins, as a plain stop does: the runner stays stopped, so `stop --drain` is
// answered and Run returns nil, not ErrRestart.
func TestDrainAfterTheUpdateDrainWins(t *testing.T) {
	u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
	u.gate = make(chan struct{})
	busyAs(t) // the run below is held, but reported idle, so the update starts
	f, p, pr, release := rolling(t, "A")
	saveConfig(t, p, nil, pr...)
	c, done := start(t, p)
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	waitFor(t, "the install", func() bool { return u.installs.Load() == 1 })
	close(u.gate) // the install ends: the restart drain begins
	waitFor(t, "the restart's drain", func() bool { return logged(p, `"msg":"draining","update":true`) })
	if err := c.Drain(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// The drain is answered before it begins: wait for it, or the run's end may come first.
	waitFor(t, "the drain to win", func() bool { return !f.current("A").Update().Restarting })
	close(release) // the run in flight ends
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil: the drain after the update's drain wins", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the drain won")
	}
	if len(f.cuts()) != 0 {
		t.Errorf("runs cut: %v", f.cuts())
	}
}

// CLR-507: a drain or stop that arrives while a restart sends its leaving
// polls, after the last loop has ended, still wins: the socket answers it, so
// Run returns nil, not ErrRestart.
func TestStopDuringTheRestartsLeavingPollsWins(t *testing.T) {
	for _, how := range []string{"drain", "stop"} {
		t.Run(how, func(t *testing.T) {
			updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
			busyAs(t)
			f, p, pr, release := rolling(t, "A")
			close(release) // no run in flight
			left := make(chan struct{})
			leavePoll = func(*cinderline.Client, context.Context) error { <-left; return nil }
			var daemonCtx atomic.Value
			loop := runLoop
			runLoop = func(p *run.Project, ctx context.Context, c *cinderline.Client, drain <-chan struct{}) {
				daemonCtx.Store(&ctx)
				loop(p, ctx, c, drain)
			}
			saveConfig(t, p, nil, pr...)
			c, done := start(t, p)
			leave := sync.OnceFunc(func() { close(left) })
			t.Cleanup(leave) // a failed test: Run waits for the poll
			waitFor(t, "the restart", func() bool { return logged(p, "restarting with the new binary\"") })
			// Both are answered before they take effect: wait for that, or the poll's end may come first.
			if how == "drain" {
				if err := c.Drain(ctxT(t)); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the drain to win", func() bool { return !f.current("A").Update().Restarting })
			} else {
				if err := c.Stop(ctxT(t)); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the stop", func() bool { return (*daemonCtx.Load().(*context.Context)).Err() != nil })
			}
			leave()
			waitStopped(t, done)
		})
	}
}
