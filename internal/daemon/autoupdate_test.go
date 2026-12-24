package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/web"
)

// fakeUpdate is the update's commands, faked: the install script, then the
// new binary's version, which answers to.
type fakeUpdate struct {
	to       string
	installs atomic.Int32
	fail     atomic.Bool   // the install script fails
	gate     chan struct{} // non-nil: the install script ends once it is closed
	answer   chan struct{} // non-nil: the release check is answered once it is closed
}

// updatesTo fakes the update's commands and serves tag as the latest
// release, checked at once and then every checkEvery; the automatic update
// looks every 5 ms and its clock runs offset ahead. requests counts the checks.
func updatesTo(t *testing.T, tag, to string, checkEvery time.Duration) (u *fakeUpdate, offset *atomic.Int64, requests *atomic.Int32) {
	t.Helper()
	keyring.MockInit()
	t.Setenv(strings.ToUpper(name.Name)+"_DOWNLOAD_URL", "")
	u, offset = &fakeUpdate{to: to}, new(atomic.Int64)
	srv, requests := releaseServer(t, func(w http.ResponseWriter) {
		if u.answer != nil {
			select {
			case <-u.answer:
			case <-t.Context().Done(): // a failed test: the server's Close waits for this handler
			}
		}
		w.Write([]byte(`{"tag_name":"` + tag + `","published_at":"2026-12-01T10:00:00Z"}`))
	})
	oldExec, oldURL, oldFirst, oldEvery, oldAuto, oldClock := webExec, releaseURL, firstRelease, releaseEvery, autoEvery, autoClock
	t.Cleanup(func() {
		webExec, releaseURL, firstRelease, releaseEvery, autoEvery, autoClock = oldExec, oldURL, oldFirst, oldEvery, oldAuto, oldClock
	})
	webExec = func(ctx context.Context, _ []string, argv ...string) (string, error) {
		switch argv[len(argv)-1] {
		case "version":
			return name.Name + " " + u.to + "\n", nil
		case "--refresh":
			return "", nil
		}
		u.installs.Add(1)
		if u.gate != nil {
			select {
			case <-u.gate:
			case <-ctx.Done():
				return "", errors.New("signal: killed") // as workspace.RunCommand
			}
		}
		if u.fail.Load() {
			return "", errors.New("checksum mismatch")
		}
		return "", nil
	}
	releaseURL, firstRelease, releaseEvery, autoEvery = srv.URL, 0, checkEvery, 5*time.Millisecond
	autoClock = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	return u, offset, requests
}

// busyAs makes every project's loop report a run in flight while busy holds.
func busyAs(t *testing.T) *atomic.Bool {
	t.Helper()
	busy := new(atomic.Bool)
	old := inFlight
	inFlight = func(*run.Project) bool { return busy.Load() }
	t.Cleanup(func() { inFlight = old })
	return busy
}

// quiet writes a config without projects and with the page off, auto
// update as autoUpdate.
func quiet(t *testing.T, autoUpdate string) config.Paths {
	t.Helper()
	p := paths(t)
	if err := (&config.Config{Projects: []config.Project{}, Web: "off", AutoUpdate: autoUpdate}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	return p
}

func wantRestart(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != ErrRestart {
			t.Fatalf("Run = %v, want ErrRestart", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not restart")
	}
}

func wantRunning(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("Run returned %v, want it running", err)
	case <-time.After(100 * time.Millisecond): // twenty looks of the automatic update
	}
}

func logged(p config.Paths, s string) bool {
	b, _ := os.ReadFile(p.Log)
	return strings.Contains(string(b), s)
}

// CLR-371: behind, on and idle: the release is installed once and the
// daemon restarts with it.
func TestAutoUpdateWhenIdle(t *testing.T) {
	u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
	p := quiet(t, "")
	var fine atomic.Value
	fine.Store(environment.DockerFine)
	done := make(chan error, 1)
	go func() { done <- Run(ctxT(t), Options{Paths: p, Version: "1.2.3", Exec: dockerAs(&fine)}) }() // it may restart before start would see its socket
	wantRestart(t, done)
	if n := u.installs.Load(); n != 1 {
		t.Errorf("%d installs, want 1", n)
	}
	if !logged(p, `"from":"1.2.3","to":"9.9.9"`) {
		t.Error("no log line of the update started with from and to")
	}
}

// CLR-371: with auto-update off, a dev build or the latest release
// running, nothing is installed.
func TestNoAutoUpdate(t *testing.T) {
	for what, c := range map[string]struct{ version, tag, auto string }{
		"off":        {"1.2.3", "v9.9.9", "off"},
		"dev":        {"dev", "v9.9.9", ""},
		"not behind": {"1.2.3", "v1.2.3", ""},
	} {
		t.Run(what, func(t *testing.T) {
			u, _, requests := updatesTo(t, c.tag, "9.9.9", time.Hour)
			p := quiet(t, c.auto)
			var fine atomic.Value
			fine.Store(environment.DockerFine)
			_, done := startWith(t, Options{Paths: p, Version: c.version, Exec: dockerAs(&fine)})
			if c.version != "dev" {
				waitFor(t, "the release check", func() bool { return requests.Load() == 1 })
			}
			wantRunning(t, done)
			if n := u.installs.Load(); n != 0 {
				t.Errorf("%d installs, want none", n)
			}
		})
	}
}

// CLR-371: a run in flight holds the update back until it ends; then the
// release is installed and the daemon restarts after the run.
func TestAutoUpdateWaitsForTheRun(t *testing.T) {
	u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
	u.answer = make(chan struct{})
	busy := busyAs(t)
	busy.Store(true)
	f, p, pr, release := rolling(t, "A")
	saveConfig(t, p, nil, pr...)
	_, done := start(t, p)
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	close(u.answer) // before A started, nothing would run and the update would not wait
	waitFor(t, "the update to wait", func() bool { return logged(p, "update waits for the runs in flight") })
	wantRunning(t, done)
	if n := u.installs.Load(); n != 0 {
		t.Fatalf("%d installs while a run is in flight, want none", n)
	}
	busy.Store(false)
	waitFor(t, "the install", func() bool { return u.installs.Load() == 1 })
	close(release)
	wantRestart(t, done)
	if n := u.installs.Load(); n != 1 || len(f.cuts()) != 0 {
		t.Errorf("%d installs, runs cut %v; want 1 and none", n, f.cuts())
	}
}

// CLR-371: after 24 hours of runs in flight the release is installed
// anyway and the daemon drains: it restarts once the run has ended, and a
// stop during the drain leaves it stopped.
func TestAutoUpdateAfter24Hours(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run("stop="+strconv.FormatBool(stop), func(t *testing.T) {
			u, offset, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
			u.answer = make(chan struct{})
			busyAs(t).Store(true)
			f, p, pr, release := rolling(t, "A")
			saveConfig(t, p, nil, pr...)
			c, done := start(t, p)
			waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
			close(u.answer) // before A started, nothing would run and the update would not wait
			waitFor(t, "the update to wait", func() bool { return logged(p, "update waits for the runs in flight") })
			offset.Store(int64(23 * time.Hour))
			wantRunning(t, done)
			if n := u.installs.Load(); n != 0 {
				t.Fatalf("%d installs after 23 hours, want none", n)
			}
			offset.Store(int64(24 * time.Hour))
			waitFor(t, "the install", func() bool { return u.installs.Load() == 1 })
			if !logged(p, "24 hours") {
				t.Error("no log line of the forced update")
			}
			waitFor(t, "the drain", func() bool { return logged(p, `"msg":"draining"`) })
			wantRunning(t, done)
			if stop {
				if err := c.Stop(ctxT(t)); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatalf("Run = %v after a stop during the drain, want nil", err)
				}
				close(release)
				return
			}
			close(release)
			wantRestart(t, done)
			if len(f.cuts()) != 0 {
				t.Errorf("runs cut: %v", f.cuts())
			}
		})
	}
}

// CLR-371: a failed update leaves the runner running with the reason in
// its status, is tried again at the next release check, not before, and a
// success clears it.
func TestAutoUpdateFailsAndTriesAgain(t *testing.T) {
	u, _, requests := updatesTo(t, "v9.9.9", "9.9.9", 50*time.Millisecond)
	u.fail.Store(true)
	p := quiet(t, "")
	c, done := start(t, p)
	var st localapi.Status
	waitFor(t, "the failure in the status", func() bool {
		st, _ = c.Status(ctxT(t))
		return strings.HasPrefix(st.Update, "failed: ")
	})
	if !strings.Contains(st.Update, "checksum mismatch") || !logged(p, `"level":"ERROR"`) {
		t.Errorf("status %q; want the reason, and an error logged", st.Update)
	}
	waitFor(t, "a second try", func() bool { return u.installs.Load() >= 2 })
	wantRunning(t, done)
	if n, m := u.installs.Load(), requests.Load(); n > m {
		t.Errorf("%d installs in %d release checks, want at most one per check", n, m)
	}
	u.fail.Store(false)
	waitFor(t, "the success", func() bool {
		st, err := c.Status(ctxT(t))
		return err != nil || st.Update == "running"
	})
	wantRestart(t, done)
}

// CLR-562: an update that hangs is given up after updateLimit: the status
// says so and a new update can start.
func TestUpdateThatHangsFails(t *testing.T) {
	u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", 50*time.Millisecond)
	u.gate = make(chan struct{}) // never closed: the install script hangs
	old := updateLimit
	t.Cleanup(func() { updateLimit = old })
	updateLimit = 50 * time.Millisecond
	c, done := start(t, quiet(t, ""))
	waitFor(t, "the failure in the status", func() bool {
		st, _ := c.Status(ctxT(t))
		return strings.HasPrefix(st.Update, "failed: not finished after 50ms")
	})
	waitFor(t, "a new update", func() bool { return u.installs.Load() >= 2 })
	wantRunning(t, done)
}

// CLR-371: the button's update and the automatic one share one state:
// while either runs, the other does not start.
func TestAutoUpdateAndTheButtonNeverTogether(t *testing.T) {
	for _, autoFirst := range []bool{true, false} {
		t.Run("auto first="+strconv.FormatBool(autoFirst), func(t *testing.T) {
			u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
			u.gate, u.answer = make(chan struct{}), make(chan struct{})
			busy := busyAs(t)
			busy.Store(!autoFirst)
			f, p, pr, release := rolling(t, "A")
			close(release)
			port := freePort(t)
			if err := (&config.Config{Projects: pr, Web: "on", WebPort: port}).Save(p.File); err != nil {
				t.Fatal(err)
			}
			c, done := start(t, p)
			waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
			close(u.answer) // before A started, nothing would run and the update would not wait
			if autoFirst {
				waitFor(t, "the automatic install", func() bool { return u.installs.Load() == 1 })
			} else {
				waitFor(t, "the update to wait", func() bool { return logged(p, "update waits for the runs in flight") })
			}
			code := postUpdate(t, p, port)
			if autoFirst && code != http.StatusConflict {
				t.Errorf("POST /api/daemon/update while the automatic update runs = %d, want 409", code)
			}
			if !autoFirst {
				if code != http.StatusAccepted {
					t.Fatalf("POST /api/daemon/update = %d, want 202", code)
				}
				waitFor(t, "the button's install", func() bool { return u.installs.Load() == 1 })
				busy.Store(false)
				wantRunning(t, done)
			}
			if st, err := c.Status(ctxT(t)); err != nil || st.Update != "running" {
				t.Errorf("status update %q (%v), want running", st.Update, err)
			}
			close(u.gate)
			wantRestart(t, done)
			if n := u.installs.Load(); n != 1 {
				t.Errorf("%d installs, want 1", n)
			}
		})
	}
}

// postUpdate presses the page's Update button on port.
func postUpdate(t *testing.T, p config.Paths, port int) int {
	t.Helper()
	return postPage(t, p, port, "/api/daemon/update", "")
}

// postPage posts body to path of the page on port and returns the status.
func postPage(t *testing.T, p config.Paths, port int, path, body string) int {
	t.Helper()
	var code int
	waitFor(t, "the page", func() bool {
		var err error
		code, _, err = askPage(p, port, "POST", path, body)
		return err == nil
	})
	return code
}

// askPage sends one request to the page on port and returns its status and body.
func askPage(p config.Paths, port int, method, path, body string) (int, string, error) {
	tok, err := web.Token(p.State)
	if err != nil {
		return 0, "", err
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	req, _ := http.NewRequest(method, origin+path, strings.NewReader(body))
	req.Header.Set("Origin", origin)
	req.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// An install that brings no new version, as when GitHub's latest is not
// yet downloadable, restarts nothing, clears the state and waits for the
// next release check.
func TestAutoUpdateAlreadyCurrent(t *testing.T) {
	u, _, requests := updatesTo(t, "v9.9.9", "1.2.3", time.Hour)
	c, done := start(t, quiet(t, ""))
	waitFor(t, "the install", func() bool { return u.installs.Load() == 1 })
	wantRunning(t, done)
	if st, err := c.Status(ctxT(t)); err != nil || st.Update != "" || u.installs.Load() != 1 || requests.Load() != 1 {
		t.Errorf("update %q (%v), %d installs in %d checks; want none, 1 in 1", st.Update, err, u.installs.Load(), requests.Load())
	}
}

// CLR-371: a drain that begins while the automatic install runs wins: the
// runner stops once its run has ended, without restarting.
func TestDrainDuringAutoUpdateStops(t *testing.T) {
	u, _, _ := updatesTo(t, "v9.9.9", "9.9.9", time.Hour)
	u.gate = make(chan struct{})
	busyAs(t) // the run below is held, but reported idle, so the update starts
	f, p, pr, release := rolling(t, "A")
	saveConfig(t, p, nil, pr...)
	c, done := start(t, p)
	waitFor(t, "the install", func() bool { return u.installs.Load() == 1 })
	if err := c.Drain(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// The drain is answered before it begins: wait for it, or the install's end may come first.
	waitFor(t, "the drain", func() bool { return logged(p, `"msg":"draining"`) })
	close(u.gate)
	waitFor(t, "the update's end", func() bool { return logged(p, "updated; restarting") })
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if len(f.cuts()) != 0 {
		t.Errorf("runs cut: %v", f.cuts())
	}
}

// pollWith starts a daemon of version with project A of a, which answers
// with poll_after 1, and auto-update as autoUpdate.
func pollWith(t *testing.T, a *app, version, autoUpdate string) (config.Paths, *config.Config, localapi.Client) {
	t.Helper()
	a.pollAfter.Store(1)
	p := paths(t)
	pa := project(a.url, "A")
	cfg := &config.Config{Projects: []config.Project{pa}, AutoUpdate: autoUpdate}
	if err := cfg.Save(p.File); err != nil {
		t.Fatal(err)
	}
	setToken(t, p, pa)
	var fine atomic.Value
	fine.Store(environment.DockerFine)
	c, _ := startWith(t, Options{Paths: p, Version: version, Exec: dockerAs(&fine)})
	return p, cfg, c
}

// CLR-372: every poll carries the setting and the last release check's
// result, and a changed setting is in the next poll.
func TestThePollReportsTheUpdate(t *testing.T) {
	updatesTo(t, "v1.2.3", "1.2.3", time.Hour) // the running release: nothing to install
	a := newApp(t)
	p, cfg, c := pollWith(t, a, "1.2.3", "off")
	const release = `"latest_version":"1.2.3","published_at":"2026-12-01T10:00:00Z"}`
	waitFor(t, "a poll with the release", func() bool { r, _ := a.last(); return strings.Contains(r, `"update":{"auto_update":false,`+release) })
	cfg.AutoUpdate = ""
	if err := cfg.Save(p.File); err != nil {
		t.Fatal(err)
	}
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a poll with auto-update on", func() bool { r, _ := a.last(); return strings.Contains(r, `"update":{"auto_update":true,`+release) })
}

// CLR-372: a dev build never checks, so it sends the setting with nulls.
func TestADevBuildReportsTheSettingWithNulls(t *testing.T) {
	_, _, requests := updatesTo(t, "v1.2.3", "1.2.3", time.Hour)
	a := newApp(t)
	pollWith(t, a, "dev", "off")
	waitFor(t, "a second poll", func() bool { return a.count() >= 2 })
	if r, _ := a.last(); !strings.Contains(r, `"update":{"auto_update":false,"latest_version":null,"published_at":null}`) || requests.Load() != 0 {
		t.Errorf("report %s after %d release checks; want auto-update off with nulls and no check", r, requests.Load())
	}
}

// CLR-438: `update`'s drain keeps an idle project polling, saying
// restarting, until no project has anything in flight; then Run ends, and
// a plain drain says nothing of it (TestDrain).
func TestUpdateDrainKeepsPollingUntilIdle(t *testing.T) {
	updatesTo(t, "v1.2.3", "1.2.3", time.Hour)
	old := idleEvery
	t.Cleanup(func() { idleEvery = old })
	idleEvery = 5 * time.Millisecond
	busy := busyAs(t) // another project's run, as far as the drain can tell
	busy.Store(true)
	a := newApp(t)
	a.pollAfter.Store(1)
	p := paths(t)
	pa := project(a.url, "A")
	if err := (&config.Config{Projects: []config.Project{pa}, AutoUpdate: "off"}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	setToken(t, p, pa)
	var fine atomic.Value
	fine.Store(environment.DockerFine)
	c, done := startWith(t, Options{Paths: p, Version: "1.2.3", Exec: dockerAs(&fine)})
	waitFor(t, "a first poll", func() bool { return a.count() >= 1 })
	if r, _ := a.last(); strings.Contains(r, `"restarting"`) {
		t.Errorf("report %s says restarting before a drain", r)
	}
	if err := c.DrainForUpdate(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	n := a.count()
	waitFor(t, "a poll that says restarting", func() bool {
		r, idle := a.last()
		return a.count() > n && strings.Contains(r, `"restarting":true`) && !idle
	})
	wantRunning(t, done)
	busy.Store(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil: `update` starts the new release itself", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return once nothing was in flight")
	}
}
