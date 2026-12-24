package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// pageDocker replaces the docker of the page's handlers by one with a single
// volume, and returns the commands it got so far.
func pageDocker(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	old := webExec
	webExec = func(_ context.Context, _ []string, argv ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, strings.Join(argv, " "))
		if slices.Contains(argv, "volume") && slices.Contains(argv, "ls") {
			return "cinderline-A-repo\n", nil
		}
		return "", nil
	}
	t.Cleanup(func() { webExec = old })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

const rmVolume = "docker volume rm --force cinderline-A-repo"

// hasTokens says whether both tokens of pr are stored; one of the two is an error.
func hasTokens(t *testing.T, p config.Paths, pr config.Project) bool {
	t.Helper()
	n := 0
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, _, err := secrets.New(p.State).Get(pr, k); err == nil {
			n++
		} else if !errors.Is(err, secrets.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if n == 1 {
		t.Error("one of the two tokens is stored")
	}
	return n > 0
}

// pageWith is rolling's project A, with a run in flight, and the page on a port.
func pageWith(t *testing.T) (f *fakeLoops, p config.Paths, a config.Project, port int, release chan struct{}, c localapi.Client, done <-chan error) {
	t.Helper()
	f, p, projects, release := rolling(t, "A")
	port = freePort(t)
	if err := (&config.Config{Projects: projects, Web: "on", WebPort: port}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	c, done = start(t, p)
	waitFor(t, "the page and A", func() bool { return serves(port) && len(f.of("A")) == 1 })
	return f, p, projects[0], port, release, c, done
}

// CLR-589: while the daemon waits for its last run, its page refuses to
// remove, rename or set anything and still shows; after the next start the
// same requests work.
func TestThePageRefusesChangesWhileDraining(t *testing.T) {
	calls := pageDocker(t)
	f, p, a, port, release, c, done := pageWith(t)
	before, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Drain(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the drain", func() bool { return logged(p, `"msg":"draining"`) })
	for _, r := range [][3]string{
		{"DELETE", "/api/projects/A", `{"confirm": "A"}`},
		{"POST", "/api/projects/A/rename", `{"confirm": "A"}`},
		{"PUT", "/api/settings/host-policy", `{"policy": "strict"}`},
	} {
		code, body, err := askPage(p, port, r[0], r[1], r[2])
		if err != nil || code != http.StatusServiceUnavailable || !strings.Contains(body, "nothing was changed") {
			t.Errorf("%s %s = %d %s, %v; want 503", r[0], r[1], code, body, err)
		}
	}
	for _, path := range []string{"/", "/api/config", "/api/status"} {
		if code, body, err := askPage(p, port, "GET", path, ""); err != nil || code != http.StatusOK {
			t.Errorf("GET %s = %d %s, %v; want 200", path, code, body, err)
		}
	}
	if after, err := os.ReadFile(p.File); err != nil || string(after) != string(before) || !hasTokens(t, p, a) {
		t.Errorf("config %s, %v; want it and the tokens as they were", after, err)
	}
	close(release)
	waitStopped(t, done)

	start(t, p)
	waitFor(t, "the page and A again", func() bool { return serves(port) && len(f.of("A")) == 2 })
	if code, body, err := askPage(p, port, "PUT", "/api/settings/host-policy", `{"policy": "strict"}`); err != nil || code != http.StatusNoContent {
		t.Errorf("setting after the start = %d %s, %v; want 204", code, body, err)
	}
	if code, body, err := askPage(p, port, "DELETE", "/api/projects/A", `{"confirm": "A"}`); err != nil || code != http.StatusNoContent {
		t.Errorf("remove after the start = %d %s, %v; want 204", code, body, err)
	}
	waitFor(t, "the clean-up", func() bool { return logged(p, "removed the project's stored secrets") })
	if hasTokens(t, p, a) || !slices.Contains(calls(), rmVolume) {
		t.Errorf("tokens or volumes kept; docker calls %q", calls())
	}
}

// CLR-589: a stop, drained or not, that begins between the page's check and
// the reload keeps the removal, and Run returns only once the project's
// tokens and volumes are gone, which its run in flight has until its end.
func TestAStopRightAfterThePagesCheckStillCleansUp(t *testing.T) {
	for _, how := range []string{"drain", "stop"} {
		t.Run(how, func(t *testing.T) {
			calls := pageDocker(t)
			_, p, a, port, release, c, done := pageWith(t)
			// The removal waits for the config's lock, past the check.
			unlock, err := config.LockWrites(p.File)
			if err != nil {
				t.Fatal(err)
			}
			unlock = sync.OnceFunc(unlock)
			defer unlock()
			answered := make(chan struct {
				code int
				err  error
			}, 1)
			go func() {
				code, _, err := askPage(p, port, "DELETE", "/api/projects/A", `{"confirm": "A"}`)
				answered <- struct {
					code int
					err  error
				}{code, err}
			}()
			waitFor(t, "the removal to begin", func() bool {
				if manage.Writes.TryLock() {
					manage.Writes.Unlock()
					return false
				}
				return true
			})
			time.Sleep(200 * time.Millisecond) // from the lock to the check
			if how == "drain" {
				err = c.Drain(ctxT(t))
				waitFor(t, "the drain", func() bool { return logged(p, `"msg":"draining"`) })
			} else {
				err = c.Stop(ctxT(t))
				waitFor(t, "the stop", func() bool { return logged(p, `"msg":"project stopped"`) })
			}
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			if how == "drain" {
				if r := <-answered; r.err != nil || r.code != http.StatusNoContent {
					t.Errorf("remove = %d, %v; want 204, as it is saved", r.code, r.err)
				}
				time.Sleep(50 * time.Millisecond)
				if !hasTokens(t, p, a) || len(calls()) != 0 {
					t.Errorf("cleaned up under the run in flight; docker calls %q", calls())
				}
				close(release)
			}
			waitStopped(t, done)
			if cfg, err := config.Load(p.File); err != nil || len(cfg.Projects) != 0 {
				t.Errorf("config %+v, %v; want A removed", cfg, err)
			}
			if hasTokens(t, p, a) || !slices.Contains(calls(), rmVolume) {
				t.Errorf("Run returned with A's tokens or volumes kept; docker calls %q", calls())
			}
		})
	}
}

// CLR-589: a clean-up that hangs, as Docker may, does not hold the stop.
func TestAHangingCleanUpDoesNotHoldTheStop(t *testing.T) {
	defer func(d time.Duration) { cleanUpTimeout = d }(cleanUpTimeout)
	cleanUpTimeout = 20 * time.Millisecond
	pageDocker(t)
	hang := make(chan struct{})
	webExec = func(context.Context, []string, ...string) (string, error) { <-hang; return "", errors.New("hung") }
	_, p, _, port, release, c, done := pageWith(t)
	close(release)
	if code, body, err := askPage(p, port, "DELETE", "/api/projects/A", `{"confirm": "A"}`); err != nil || code != http.StatusNoContent {
		t.Fatalf("remove = %d %s, %v; want 204", code, body, err)
	}
	stopAndWait(t, false, c, done)
	if !logged(p, "stopping before the clean-up") {
		t.Error("the stop does not log that the clean-up did not finish")
	}
	close(hang)
	// It still holds manage.Writes, which every daemon of this package shares.
	manage.Writes.Lock()
	//lint:ignore SA2001 taken only to wait for it
	manage.Writes.Unlock()
}
