package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/daemon"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// daemonCLI is newCLI with a socket and log in a short temp folder: macOS limits socket paths to 104 bytes.
func daemonCLI(t *testing.T, stdin string) (*CLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	c, out, errb := newCLI(t, stdin)
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	c.Paths.Socket = filepath.Join(dir, "run", "sock")
	c.Paths.Log = filepath.Join(c.Paths.State, "log")
	c.processGone = func(int) bool { return true } // the daemon runs in this process, which never exits
	return c, out, errb
}

// serve serves h on c's socket until the test ends.
func serve(t *testing.T, c *CLI, h localapi.Handlers) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(c.Paths.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := localapi.Listen(c.Paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: localapi.Handler(h)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// startDaemon runs daemon.Run on c's paths and waits for its socket.
func startDaemon(t *testing.T, c *CLI) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, exited := make(chan error, 1), make(chan struct{})
	go func() {
		done <- daemon.Run(ctx, daemon.Options{Paths: c.Paths, Version: "1.2.3", Exec: c.exec})
		close(exited)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			t.Error("daemon.Run did not return after cancel")
		}
	})
	waitFor(t, "the socket", func() bool {
		_, err := (localapi.Client{Socket: c.Paths.Socket}).Status(context.Background())
		return err == nil
	})
	return done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunRefusesHeldSocket(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	saveConfig(t, c)
	startDaemon(t, c)
	if code := c.Run([]string{"run"}); code != 1 {
		t.Fatalf("code %d, want 1; stdout %q", code, out.String())
	}
	if !strings.Contains(errb.String(), "holds the socket") {
		t.Errorf("stderr %q does not say the socket is held", errb.String())
	}
}

// During the update to the release that moved the socket, the old daemon still
// finishes its runs on the old path (decision 2026-12-22-socket-in-config-folder).
func TestOldDaemonIsFound(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	saveConfig(t, c)
	socket := c.Paths.Socket
	c.Paths.OldSocket = filepath.Join(filepath.Dir(filepath.Dir(socket)), "old", "sock")
	reloads := 0
	c.Paths.Socket = c.Paths.OldSocket
	serve(t, c, localapi.Handlers{Version: "old", Status: func() []localapi.ProjectStatus { return nil }, Reload: func() error { reloads++; return nil }})
	c.Paths.Socket = socket

	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), "old is running") {
		t.Errorf("status: code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if err := c.reload(); err != nil || reloads != 1 {
		t.Errorf("reload = %v, the old daemon got %d", err, reloads)
	}
	if code := c.Run([]string{"run"}); code != 1 || !strings.Contains(errb.String(), "holds the socket") {
		t.Errorf("run beside the old daemon: code %d, stderr %q", code, errb.String())
	}

	out.Reset()
	serve(t, c, localapi.Handlers{Version: "new", Status: func() []localapi.ProjectStatus { return nil }})
	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), "new is running") {
		t.Errorf("status with both: code %d, stdout %q", code, out.String())
	}
}

func TestStatusPrintsEachProject(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	at := time.Date(2026, 11, 6, 14, 30, 0, 0, time.Local)
	serve(t, c, localapi.Handlers{Version: "4.5.6", Status: func() []localapi.ProjectStatus {
		return []localapi.ProjectStatus{
			{Project: "WEB", Connected: true, LastPoll: at, Issues: []string{"WEB-7"}, Managers: []string{"WEB-9", "WEB-10"}, Draining: true},
			{Project: "API", LastError: "token not found", LastErrorAt: at, Moved: &config.Move{From: "https://a.cinderline.dev", To: "https://b.cinderline.dev", At: at}},
			{Project: "OPS", LastPoll: at, StandingBy: "another runner uses your runner token for this project."},
		}
	}})
	if code := c.Run([]string{"status"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(got) != 5 {
		t.Fatalf("want a version line, three project lines and the web page's:\n%s", out.String())
	}
	if want := "Web page: http://127.0.0.1:7420, open it with: " + name.Name + " web"; got[4] != want {
		t.Errorf("last line %q, want %q", got[4], want)
	}
	// Decision 2026-12-05-one-active-runner: standing by, and why.
	if want := "OPS: standing by, last poll 2026-11-06 14:30:00, another runner uses your runner token for this project."; got[3] != want {
		t.Errorf("line %q, want %q", got[3], want)
	}
	if want := "moved from https://a.cinderline.dev to https://b.cinderline.dev on 2026-11-06 14:30:00"; !strings.Contains(got[2], want) {
		t.Errorf("line %q lacks %q", got[2], want)
	}
	if !strings.Contains(got[0], "4.5.6") {
		t.Errorf("line %q lacks the daemon version", got[0])
	}
	for _, s := range []string{"WEB", "connected", "last poll 2026-11-06 14:30:00", "working on WEB-7", "Project Manager on WEB-9, WEB-10", "takes the new config when its runs have finished"} {
		if !strings.Contains(got[1], s) {
			t.Errorf("line %q lacks %q", got[1], s)
		}
	}
	for _, s := range []string{"API", "not connected", "never polled", "last error 2026-11-06 14:30:00: token not found"} {
		if !strings.Contains(got[2], s) {
			t.Errorf("line %q lacks %q", got[2], s)
		}
	}
	if strings.Contains(got[2], "working on") || strings.Contains(got[2], "Project Manager") || strings.Contains(got[2], "new config") {
		t.Errorf("line %q names an issue", got[2])
	}
}

func TestStatusNoProjects(t *testing.T) {
	c, out, _ := daemonCLI(t, "")
	if err := (&config.Config{Web: "off"}).Save(c.Paths.File); err != nil {
		t.Fatal(err)
	}
	serve(t, c, localapi.Handlers{Version: "4.5.6", Status: func() []localapi.ProjectStatus { return nil }})
	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), "no projects") {
		t.Errorf("code %d, stdout %q", code, out.String())
	}
	if want := "Web page: off, turn it on with: " + name.Name + " web on\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("stdout %q does not end with %q", out.String(), want)
	}
}

func TestLogsPrintsTailThenFollows(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	var mu sync.Mutex
	var asked []int
	serve(t, c, localapi.Handlers{Follow: func(n int) ([]byte, <-chan []byte, func(), error) {
		mu.Lock()
		asked = append(asked, n)
		mu.Unlock()
		lines := make(chan []byte, 2)
		lines <- []byte("new 1\n")
		lines <- []byte("new 2\n")
		close(lines) // the daemon dropped us: the stream ends and logs returns
		return []byte("old 1\nold 2\n"), lines, func() {}, nil
	}})
	if code := c.Run([]string{"logs"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if want := "old 1\nold 2\nnew 1\nnew 2\n"; out.String() != want {
		t.Errorf("stdout %q, want %q", out.String(), want)
	}
	if code := c.Run([]string{"logs", "-n", "5"}); code != 0 {
		t.Fatalf("-n 5: code %d, stderr %q", code, errb.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 || asked[0] != 100 || asked[1] != 5 {
		t.Errorf("tails asked %v, want [100 5]", asked)
	}
}

func TestStopEndsRunningDaemon(t *testing.T) {
	c, _, errb := daemonCLI(t, "")
	saveConfig(t, c)
	done := startDaemon(t, c)
	if code := c.Run([]string{"stop"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon.Run = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("daemon did not stop within a second")
	}
}

func TestNotRunning(t *testing.T) {
	for _, args := range [][]string{{"status"}, {"logs"}, {"stop"}} {
		c, out, errb := daemonCLI(t, "")
		if code := c.Run(args); code != 1 {
			t.Errorf("%v: code %d, want 1", args, code)
		}
		if !strings.Contains(errb.String(), "not running") {
			t.Errorf("%v: stderr %q lacks not running", args, errb.String())
		}
		if out.Len() != 0 {
			t.Errorf("%v: stdout %q", args, out.String())
		}
	}
}

// app is a fake Cinderline for the M2 check: it knows goodToken's project
// WEB, has no work, and counts the polls it gets.
type app struct {
	url    string
	mu     sync.Mutex
	polls  int
	report string
}

func (a *app) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.polls
}

func newApp(t *testing.T) *app {
	a := &app{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method+" "+r.URL.Path != "POST /api/runner/v2/poll" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Report json.RawMessage `json:"report"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.mu.Lock()
		a.polls++
		a.report = string(req.Report)
		a.mu.Unlock()
		// 1, so a test that needs a second poll gets it within waitFor's 3 seconds.
		io.WriteString(w, `{"poll_after":1,"review_after":300,"project":{"key":"WEB","name":"Web shop","repository_url":"`+repoURL+`","forge":"gitlab","base_branch":"main","environment":"default","idle_minutes":20,"linked_projects":[]},"job":null,"stop":[]}`)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

// TestM2AddRunStatus is the M2 check against fakes: add a project, run the
// daemon, see it poll with its report and find no work, and see that in status.
func TestM2AddRunStatus(t *testing.T) {
	// daemon startup cleanup shells out to docker; empty PATH keeps it off the host's real Docker
	t.Setenv("PATH", t.TempDir())
	a := newApp(t)
	c, out, errb := daemonCLI(t, lines(a.url, goodToken, repoURL, "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("add: code %d, stderr %q", code, errb.String())
	}

	ran := make(chan int, 1)
	go func() { ran <- c.Run([]string{"run"}) }()
	sc := localapi.Client{Socket: c.Paths.Socket}
	waitFor(t, "WEB to poll", func() bool {
		s, err := sc.Status(context.Background())
		return err == nil && len(s.Projects) == 1 && s.Projects[0].Connected
	})
	waitFor(t, "a poll", func() bool { return a.count() > 0 })
	a.mu.Lock()
	if !strings.Contains(a.report, `"runner_version":"1.2.3"`) {
		t.Errorf("report %s lacks the runner version", a.report)
	}
	a.mu.Unlock()
	// CLR-392: the forge the app names is taken into config.json, and the
	// report names it.
	waitFor(t, "the forge taken over", func() bool {
		ps := projects(t, c)
		return len(ps) == 1 && ps[0].Forge == "gitlab"
	})
	waitFor(t, "a report of the forge", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return strings.Contains(a.report, `"forge":"gitlab"`)
	})

	// Waited for: once Docker is fine the daemon restarts a project whose
	// sign-ins it could not check, and the new loop has not polled yet.
	waitFor(t, "status to show WEB connected", func() bool {
		out.Reset()
		if code := c.Run([]string{"status"}); code != 0 {
			t.Fatalf("status: code %d, stderr %q", code, errb.String())
		}
		return strings.Contains(out.String(), "WEB: connected, last poll")
	})
	if s := out.String(); !strings.Contains(s, "WEB: connected, last poll") || strings.Contains(s, "working on") || strings.Contains(s, "error") {
		t.Errorf("status shows %q, want WEB connected with a poll, no issue and no error", s)
	}

	if code := c.Run([]string{"stop"}); code != 0 {
		t.Fatalf("stop: code %d, stderr %q", code, errb.String())
	}
	select {
	case code := <-ran:
		if code != 0 {
			t.Errorf("run: code %d, stderr %q", code, errb.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return after stop")
	}
}

// CSR-44: stop --drain asks the daemon to drain and waits until it has exited.
func TestStopDrainWaitsForDaemonToExit(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	c, out, errb := daemonCLI(t, "")
	saveConfig(t, c)
	done := startDaemon(t, c)
	if code := c.Run([]string{"stop", "--drain"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon.Run = %v, want nil", err)
		}
	case <-time.After(time.Second): // the socket closes in Run's defers, a moment before Run returns
		t.Fatal("stop --drain returned before the daemon exited")
	}
	if !strings.Contains(out.String(), "Stopped") {
		t.Errorf("stdout %q, want it to say the daemon stopped", out.String())
	}
}

// CSR-44: while draining, stop --drain says which issues it waits for, and
// returns once the daemon has gone.
func TestStopDrainNamesIssuesInFlight(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	c, out, errb := daemonCLI(t, "")
	if err := os.MkdirAll(filepath.Dir(c.Paths.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := localapi.Listen(c.Paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	drained, polls := false, 0
	srv := &http.Server{}
	srv.Handler = localapi.Handler(localapi.Handlers{
		Drain:          func() { mu.Lock(); drained = true; mu.Unlock() },
		DrainForUpdate: func() { t.Error("stop --drain drained for an update (CLR-438)") },
		Status: func() []localapi.ProjectStatus {
			mu.Lock()
			defer mu.Unlock()
			if polls++; drained && polls > 2 {
				go srv.Close() // the run finished and the daemon exits
			}
			return []localapi.ProjectStatus{{Project: "CSR", Connected: true, Issues: []string{"CSR-7"}}}
		},
	})
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	if code := c.Run([]string{"stop", "--drain"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "CSR-7") {
		t.Errorf("stdout %q, want it to name CSR-7", out.String())
	}
}

// syncBuffer is a bytes.Buffer the daemon's goroutines can write while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// CSR-152: run -v also logs to stderr as text, and both outputs log at Debug; no secret is in any line.
func TestRunVerbose(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // as in TestM2AddRunStatus: keep startup cleanup off the host's Docker
	const modelKey = "sk-ant-model-secret"
	for _, verbose := range []bool{true, false} {
		t.Run(fmt.Sprint("verbose=", verbose), func(t *testing.T) {
			a := newApp(t)
			c, _, errb := daemonCLI(t, lines(a.url, goodToken, repoURL, "", "git-tok-secret"))
			if code := c.Run([]string{"add"}); code != 0 {
				t.Fatalf("add: code %d, stderr %q", code, errb.String())
			}
			cfg, err := c.loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Secrets.Set(cfg.Projects[0], secrets.AnthropicCredential, modelKey); err != nil {
				t.Fatal(err)
			}
			stderr := &syncBuffer{}
			c.Stderr = stderr

			args := []string{"run"}
			if verbose {
				args = append(args, "-v")
			}
			added := a.count() // add's own poll
			ran := make(chan int, 1)
			go func() { ran <- c.Run(args) }()
			waitFor(t, "a poll", func() bool { return a.count() > added })
			if code := c.Run([]string{"stop"}); code != 0 {
				t.Fatalf("stop: code %d", code)
			}
			select {
			case code := <-ran:
				if code != 0 {
					t.Fatalf("run: code %d, stderr %q", code, stderr.String())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("run did not return after stop")
			}

			raw, err := os.ReadFile(c.Paths.Log)
			if err != nil {
				t.Fatal(err)
			}
			file, term := string(raw), stderr.String()
			if verbose {
				if !strings.Contains(term, "level=DEBUG") || !strings.Contains(term, `msg="runner api request"`) {
					t.Errorf("stderr has no Debug request line:\n%s", term)
				}
				if !strings.Contains(term, "msg=started") {
					t.Errorf("stderr lacks the Info lines:\n%s", term)
				}
				if !strings.Contains(file, `"level":"DEBUG","msg":"runner api request"`) {
					t.Errorf("log file has no Debug request line:\n%s", file)
				}
			} else {
				if term != "" {
					t.Errorf("stderr = %q, want empty", term)
				}
				if strings.Contains(file, `"level":"DEBUG"`) {
					t.Errorf("log file has Debug lines without -v:\n%s", file)
				}
			}
			for _, secret := range []string{goodToken, "git-tok-secret", modelKey} {
				if strings.Contains(term, secret) || strings.Contains(file, secret) {
					t.Errorf("%q is in the log:\nstderr:\n%s\nfile:\n%s", secret, term, file)
				}
			}
		})
	}
}

// CLR-194: a Project Manager run is in flight like the team's run.
func TestInFlightNamesManagerRuns(t *testing.T) {
	st := localapi.Status{Projects: []localapi.ProjectStatus{{Issues: []string{"WEB-7"}, Managers: []string{"WEB-9", "WEB-10"}}, {Managers: []string{"API-2"}}, {}}}
	if got := inFlight(st.Projects); !slices.Equal(got, []string{"WEB-7", "WEB-9", "WEB-10", "API-2"}) {
		t.Errorf("inFlight = %q", got)
	}
}

// CLR-216: status shows the memory budget, what runs reserve of it, and
// which projects wait for memory.
func TestStatusPrintsMemory(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	serve(t, c, localapi.Handlers{Version: "4.5.6",
		Status: func() []localapi.ProjectStatus {
			return []localapi.ProjectStatus{
				{Project: "WEB", Connected: true, Issues: []string{"WEB-7"}, RunMemory: 5 << 29},
				{Project: "API", Connected: true, RunMemory: 4 << 30, WaitsForMemory: true},
			}
		},
		Memory: func() localapi.Memory { return localapi.Memory{Budget: 7 << 30, Reserved: 5 << 29} },
	})
	if code := c.Run([]string{"status"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(got) != 5 {
		t.Fatalf("want a version line, two project lines, a memory line and the web page's:\n%s", out.String())
	}
	if !strings.Contains(got[1], "a run takes 2.5 GiB") || strings.Contains(got[1], "waits") {
		t.Errorf("line %q, want WEB's run size and no wait", got[1])
	}
	if !strings.Contains(got[2], "waits for memory") || !strings.Contains(got[2], "a run takes 4.0 GiB") {
		t.Errorf("line %q, want API waiting for memory", got[2])
	}
	if got[3] != "memory: 2.5 GiB of 7.0 GiB reserved for runs" {
		t.Errorf("memory line %q", got[3])
	}

	out.Reset()
	c, out, _ = daemonCLI(t, "")
	serve(t, c, localapi.Handlers{Version: "4.5.6", Status: func() []localapi.ProjectStatus { return nil },
		Memory: func() localapi.Memory { return localapi.Memory{} }})
	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), "memory: Docker's memory not known yet") {
		t.Errorf("code %d, stdout %q, want the budget not known yet", code, out.String())
	}
}

// CLR-373: status prints the update's sentence of the daemon's status, and
// nothing once auto-update is on (decision 2026-12-05-auto-update).
func TestStatusPrintsTheUpdateSentence(t *testing.T) {
	var on atomic.Bool // read by the server's goroutine
	c, out, errb := daemonCLI(t, "")
	h := localapi.Handlers{Version: "1.2.3", Status: func() []localapi.ProjectStatus { return nil },
		Release:    func() *localapi.Release { return &localapi.Release{Latest: "1.3.0", Behind: true} },
		AutoUpdate: on.Load}
	serve(t, c, h)
	want := h.Snapshot().UpdateSentence
	if want == "" {
		t.Fatal("no sentence for a runner behind with auto-update off")
	}
	if code := c.Run([]string{"status"}); code != 0 || !strings.Contains(out.String(), want+"\n") {
		t.Errorf("code %d, stdout %q, stderr %q; want the line %q", code, out.String(), errb.String(), want)
	}
	on.Store(true)
	out.Reset()
	if code := c.Run([]string{"status"}); code != 0 || strings.Contains(out.String(), "1.3.0") {
		t.Errorf("code %d, stdout %q; want no update sentence with auto-update on", code, out.String())
	}
}

// Decision 2026-12-14-key-and-sign-in-at-once: status shows each client's
// sign-in and key under its project.
func TestStatusPrintsTheAccesses(t *testing.T) {
	c, out, errb := daemonCLI(t, "")
	serve(t, c, localapi.Handlers{Version: "4.5.6", Status: func() []localapi.ProjectStatus {
		return []localapi.ProjectStatus{{Project: "WEB", Accesses: []localapi.ClientAccesses{
			{Client: "claude", Signin: "usage_held", Key: "ready"},
			{Client: "codex", Key: "invalid_credential"},
			{Client: "agy"},
		}}}
	}})
	if code := c.Run([]string{"status"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"WEB: not connected", "\n  claude: sign-in held back by a usage limit, key ready\n", "\n  codex: key refused\n", "\n  agy: no sign-in or key\n"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
}
