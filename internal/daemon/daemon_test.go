package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/ca"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// app is a fake Cinderline: it answers every poll with the token's project
// and a job its runner cannot start (an agent on a client nobody runs), so
// each loop logs one line about it. polls are the polls' tokens and
// reports, in order.
type app struct {
	url       string
	pollAfter atomic.Int32 // the answers' poll_after; 0: 30
	mu        sync.Mutex
	polls     []string
	idle      []bool   // per poll, whether it offered a team slot
	instances []string // per poll, its token's key and its instance id
	leaving   []bool   // per poll, whether it was a leaving poll
	locked    string   // the key whose polls, not leaving ones, are answered 423
	leave     int      // the status of leaving polls, 0: 200; -1: no answer
}

// last is the last poll and whether it offered a slot.
func (a *app) last() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.polls) == 0 {
		return "", false
	}
	return a.polls[len(a.polls)-1], a.idle[len(a.idle)-1]
}

// idleSince says whether a poll after the first n offered a slot.
func (a *app) idleSince(n int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.idle[min(n, len(a.idle)):], true)
}

func (a *app) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.polls)
}

// leavingOf is, per poll of project key so far, whether it was a leaving
// poll without a report and with the instance id of the key's other polls.
func (a *app) leavingOf(key string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	id := ""
	for i, p := range a.polls {
		k, in, _ := strings.Cut(a.instances[i], " ")
		if k != key {
			continue
		}
		switch {
		case !a.leaving[i]:
			out, id = append(out, "poll"), in
		case p == "Bearer tok-"+key+" " && in != "" && in == id:
			out = append(out, "leaving")
		default:
			out = append(out, "leaving with report "+p+" from instance "+in)
		}
	}
	return out
}

// countOf is the polls of project key so far.
func (a *app) countOf(key string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, p := range a.polls {
		if strings.HasPrefix(p, "Bearer tok-"+key+" ") {
			n++
		}
	}
	return n
}

func newApp(t *testing.T) *app {
	a := &app{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "POST /api/runner/v2/poll" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Report  json.RawMessage `json:"report"`
			Idle    bool            `json:"idle"`
			Leaving bool            `json:"leaving"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
		a.mu.Lock()
		a.polls = append(a.polls, r.Header.Get("Authorization")+" "+string(req.Report))
		a.idle = append(a.idle, req.Idle)
		a.instances = append(a.instances, key+" "+r.Header.Get("Cinderline-Runner-Instance"))
		a.leaving = append(a.leaving, req.Leaving)
		locked, leave := a.locked == key, a.leave
		a.mu.Unlock()
		switch {
		case req.Leaving && leave == -1:
			<-r.Context().Done()
			return
		case req.Leaving && leave != 0:
			w.WriteHeader(leave)
			return
		case locked && !req.Leaving:
			w.WriteHeader(http.StatusLocked)
			io.WriteString(w, `{"message":"another runner"}`)
			return
		}
		job := "null"
		if req.Idle {
			job = `{"issue":{"ref":"` + key + `-1","title":"T","body":""},"team":{"name":"Dev","max_minutes":10,"max_turns":50,"agents":[{"name":"X","client":"nope"}]}}`
		}
		io.WriteString(w, `{"poll_after":`+fmt.Sprint(cmp.Or(a.pollAfter.Load(), 30))+`,"review_after":300,"project":{"key":"`+key+`","repository_url":"https://git.example.com/`+key+`","forge":"forgejo","base_branch":"main","environment":"default","idle_minutes":20,"linked_projects":[]},"job":`+job+`,"stop":[]}`)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

// paths returns paths in a short temp folder: not t.TempDir(), macOS limits socket paths to 104 bytes.
func paths(t *testing.T) config.Paths {
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return config.Paths{
		Dir:    dir,
		File:   filepath.Join(dir, "config.json"),
		Log:    filepath.Join(dir, "state", "log"),
		State:  filepath.Join(dir, "state"),
		Socket: filepath.Join(dir, "run", "sock"),
	}
}

func project(url, key string) config.Project {
	return config.Project{URL: url, Key: key, Workspace: config.DefaultWorkspace, Repository: "https://git.example.com/" + key}
}

func writeConfig(t *testing.T, p config.Paths, projects ...config.Project) {
	t.Helper()
	if err := (&config.Config{Projects: projects}).Save(p.File); err != nil {
		t.Fatal(err)
	}
}

// setToken stores the two tokens `add` always stores together.
func setToken(t *testing.T, p config.Paths, pr config.Project) {
	t.Helper()
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, err := secrets.New(p.State).Set(pr, k, "tok-"+pr.Key); err != nil {
			t.Fatal(err)
		}
	}
}

// start runs the daemon, with a Docker that is fine, until the test ends and
// waits for its socket.
func start(t *testing.T, p config.Paths) (localapi.Client, <-chan error) {
	t.Helper()
	return startVerbose(t, p, nil)
}

func startVerbose(t *testing.T, p config.Paths, verbose io.Writer) (localapi.Client, <-chan error) {
	t.Helper()
	var fine atomic.Value
	fine.Store(environment.DockerFine)
	return startWith(t, Options{Paths: p, Version: "1.2.3", Exec: dockerAs(&fine), Verbose: verbose})
}

// startWith is start with o.
func startWith(t *testing.T, o Options) (localapi.Client, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, exited := make(chan error, 1), make(chan struct{})
	go func() { done <- Run(ctx, o); close(exited) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	c := localapi.Client{Socket: o.Paths.Socket}
	waitFor(t, "the socket", func() bool { _, err := c.Status(ctxT(t)); return err == nil })
	return c, done
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Generous: a loop shells out to the real docker before its first poll, which takes seconds on CI's Windows runners (CSR-154).
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func status(t *testing.T, c localapi.Client) map[string]localapi.ProjectStatus {
	t.Helper()
	s, err := c.Status(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != "1.2.3" {
		t.Errorf("version = %q", s.Version)
	}
	m := map[string]localapi.ProjectStatus{}
	for _, p := range s.Projects {
		m[p.Project] = p
	}
	return m
}

// Decision 2026-12-05-one-active-runner: the project loops of one process
// send one instance id, a second process another, and neither is written to
// the config or the state folder, so a copied folder does not copy it.
func TestOneInstanceIDPerProcess(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	pa, pb := project(a.url, "A"), project(a.url, "B")
	first, second := paths(t), paths(t)
	for _, p := range []config.Paths{first, second} {
		writeConfig(t, p, pa, pb)
		setToken(t, p, pa)
		setToken(t, p, pb)
	}
	// ids are the instance ids the app has seen, by project key.
	ids := func() map[string][]string {
		a.mu.Lock()
		defer a.mu.Unlock()
		m := map[string][]string{}
		for _, in := range a.instances {
			key, id, _ := strings.Cut(in, " ")
			if !slices.Contains(m[key], id) {
				m[key] = append(m[key], id)
			}
		}
		return m
	}
	start(t, first)
	waitFor(t, "both projects to poll", func() bool { return a.countOf("A") > 0 && a.countOf("B") > 0 })
	m := ids()
	one := m["A"][0]
	if len(m["A"]) != 1 || !slices.Equal(m["B"], m["A"]) || !regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`).MatchString(one) {
		t.Fatalf("instance ids %v; want one of the contract's shape for both projects", m)
	}
	start(t, second)
	waitFor(t, "the second process to poll", func() bool { m := ids(); return len(m["A"]) > 1 && len(m["B"]) > 1 })
	if m = ids(); len(m["A"]) != 2 || !slices.Equal(m["B"], m["A"]) || m["A"][1] == one {
		t.Fatalf("instance ids %v; want another one for the second process, the same for both its projects", m)
	}
	for _, p := range []config.Paths{first, second} {
		_ = filepath.WalkDir(p.Dir, func(path string, e os.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if b, _ := os.ReadFile(path); strings.Contains(string(b), m["A"][0]) || strings.Contains(string(b), m["A"][1]) {
					t.Errorf("%s holds an instance id", path)
				}
			}
			return nil
		})
	}
}

func TestStatus(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	withToken, without := project(a.url, "A"), project(a.url, "B")
	writeConfig(t, p, withToken, without)
	setToken(t, p, withToken)
	c, _ := start(t, p)
	waitFor(t, "A to poll", func() bool { return status(t, c)["A"].Connected })
	waitFor(t, "B's token error", func() bool { return status(t, c)["B"].LastError != "" }) // B's loop runs next to A's (CLR-614)
	m := status(t, c)
	if len(m) != 2 {
		t.Fatalf("status lists %d projects, want 2: %+v", len(m), m)
	}
	if a := m["A"]; a.LastPoll.IsZero() || a.LastError != "" {
		t.Errorf("A = %+v, want a last poll and no error", a)
	}
	if b := m["B"]; b.Connected || !strings.Contains(b.LastError, "not found") || b.LastErrorAt.IsZero() {
		t.Errorf("B = %+v, want not connected with its token error", b)
	}
	// CLR-216: the status carries the runner's one memory budget.
	if s, err := c.Status(ctxT(t)); err != nil || s.Memory == nil {
		t.Errorf("status = %+v, %v; want the memory budget", s, err)
	}
	if raw, _ := os.ReadFile(p.Log); strings.Contains(string(raw), "tok-A") {
		t.Errorf("the token is in the log:\n%s", raw)
	}
}

// Two projects with one key would share their Docker volumes, so only the
// first runs (decision 2026-11-11-audit-fixes).
func TestSecondProjectWithTheSameKeyDoesNotRun(t *testing.T) {
	keyring.MockInit()
	a, b := newApp(t), newApp(t)
	p := paths(t)
	first, second := project(a.url, "A"), project(b.url, "A")
	writeConfig(t, p, first, second)
	setToken(t, p, first)
	setToken(t, p, second)
	c, _ := start(t, p)
	waitFor(t, "A to poll", func() bool {
		s, err := c.Status(ctxT(t))
		return err == nil && len(s.Projects) == 2 && s.Projects[0].Connected
	})
	s, err := c.Status(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Projects[1]; got.Connected || !strings.Contains(got.LastError, "another project has key A") {
		t.Errorf("the second A = %+v, want not started with the reason", got)
	}
}

// CSR-97: one key in two workspaces on one URL are two projects: both run,
// each under its own name.
func TestSameKeyInTwoWorkspacesRuns(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	acme, beta := project(a.url, "A"), project(a.url, "A")
	acme.Workspace, beta.Workspace = "acme", "beta"
	writeConfig(t, p, acme, beta)
	setToken(t, p, acme)
	setToken(t, p, beta)
	c, _ := start(t, p)
	waitFor(t, "both to poll", func() bool { m := status(t, c); return m["acme-A"].Connected && m["beta-A"].Connected })
}

// CLR-532, CLR-617: the status carries the ID next to the label, for a project
// that runs and for one that does not: transcripts name a project by its ID.
func TestStatusCarriesTheIDNextToTheLabel(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	runs, noToken := project(a.url, "A"), project(a.url, "B")
	runs.Workspace, noToken.Workspace = "acme", "acme"
	runs.LocalID, noToken.LocalID = "old-A", "old-B" // the IDs of an older runner's entries
	writeConfig(t, p, runs, noToken)
	setToken(t, p, runs)
	c, _ := start(t, p)
	waitFor(t, "acme-A to poll", func() bool { return status(t, c)["acme-A"].Connected })
	m := status(t, c)
	if got := m["acme-A"].ID; got != "old-A" {
		t.Errorf("ID of acme-A = %q, want old-A", got)
	}
	if got := m["acme-B"]; got.LastError == "" || got.ID != "old-B" {
		t.Errorf("acme-B = %+v, want not started, with ID old-B", got)
	}
}

// Each project polls at start with its whole report; update's release is
// null before the first check (CLR-372).
func TestPollAtStart(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	pa := project(a.url, "A")
	writeConfig(t, p, pa)
	setToken(t, p, pa)
	start(t, p)
	waitFor(t, "a poll", func() bool { return a.count() > 0 })
	a.mu.Lock()
	defer a.mu.Unlock()
	// clients is left out: detection runs alongside the first poll and may land before it.
	auth, body, _ := strings.Cut(strings.TrimSpace(a.polls[0]), " {")
	var r map[string]json.RawMessage
	if err := json.Unmarshal([]byte("{"+body), &r); err != nil {
		t.Fatalf("report %s: %v", a.polls[0], err)
	}
	delete(r, "clients")
	got, _ := json.Marshal(r)
	if want := `{"environments":["default","docker"],"errors":[],"forge":"forgejo","host_policy":"consent","mcp_server_sign_ins":[],"mcp_servers":[],"model_providers":[],"provider_models":[],"refused_connections":0,"runner_version":"1.2.3","strict_hosts":false,"update":{"auto_update":true,"latest_version":null,"published_at":null}}`; auth != "Bearer tok-A" || string(got) != want {
		t.Errorf("report = %s, want Bearer tok-A with %s", a.polls[0], want)
	}
}

// CLR-478: a project without a repository starts with only its runner
// token, reports repository false and no forge, and says so in its status.
func TestProjectWithoutRepositoryStarts(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	pa := project(a.url, "A")
	pa.Repository, pa.NoRepository = "", true
	writeConfig(t, p, pa)
	if _, err := secrets.New(p.State).Set(pa, secrets.RunnerToken, "tok-A"); err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	waitFor(t, "a poll", func() bool { return a.count() > 0 })
	a.mu.Lock()
	poll := a.polls[0]
	a.mu.Unlock()
	if !strings.Contains(poll, `"repository":false`) || strings.Contains(poll, `"forge"`) {
		t.Errorf("report = %s, want repository false and no forge", poll)
	}
	if !status(t, c)["A"].NoRepository {
		t.Error("the status does not say no repository")
	}
}

// Decision 2026-11-17-local-model-providers: the runner's providers reach
// the report of every project, and so does its strict host blocking.
func TestEveryProjectReportsTheRunnersProviders(t *testing.T) {
	keyring.MockInit()
	a, b := newApp(t), newApp(t)
	p := paths(t)
	pa, pb := project(a.url, "A"), project(b.url, "B")
	// The daemon fetches the provider's models: a loopback provider (CLR-202).
	lan := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"data":[]}`) }))
	t.Cleanup(lan.Close)
	cfg := &config.Config{Projects: []config.Project{pa, pb}, Providers: []config.Provider{{Name: "lan", BaseURL: lan.URL + "/v1"}}, HostPolicy: config.HostsStrict}
	if err := cfg.Save(p.File); err != nil {
		t.Fatal(err)
	}
	setToken(t, p, pa)
	setToken(t, p, pb)
	start(t, p)
	for _, app := range []*app{a, b} {
		waitFor(t, "a poll", func() bool { return app.count() > 0 })
		app.mu.Lock()
		poll := app.polls[0]
		app.mu.Unlock()
		if !strings.Contains(poll, `"model_providers":["lan"]`) || !strings.Contains(poll, `"strict_hosts":true`) {
			t.Errorf("report %s, want lan and strict hosts (CLR-193)", poll)
		}
	}
}

func TestLogStream(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	pa := project(a.url, "A")
	writeConfig(t, p, pa)
	setToken(t, p, pa)
	c, _ := start(t, p)
	waitFor(t, "the first poll", func() bool { return a.count() >= 1 })
	const line = "run did not start"

	pr, pw := io.Pipe()
	defer pr.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { pw.CloseWithError(c.Logs(ctx, 100, pw)) }()
	lines := bufio.NewScanner(pr)
	var got []map[string]any
	next := func() map[string]any {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("stream ended: %v", lines.Err())
		}
		var m map[string]any
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", lines.Bytes(), err)
		}
		got = append(got, m)
		return m
	}
	// The tail: up to the first line about A-1, which the loop logged before we connected.
	for m := next(); m["msg"] != line; m = next() {
	}
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// Followed: the new loop's line, logged after the stream was opened.
	for m := next(); m["msg"] != line; m = next() {
	}
	reloads := 0
	for _, m := range got {
		if m["msg"] == "reloading" {
			reloads++
		}
		if m["msg"] == line && (m["project"] != "A" || m["issue"] != "A-1") {
			t.Errorf("loop line without project and issue: %v", m)
		}
	}
	if reloads != 1 {
		t.Errorf("got %d reload lines in the stream, want 1: %v", reloads, got)
	}
}

// CLR-576: a start that fails ends the process, so the service manager and
// the user see it.
func TestAFailedStartReturns(t *testing.T) {
	keyring.MockInit()
	for _, tc := range []struct {
		name, log string
		breakIt   func(config.Paths) error
	}{
		{"config", "config failed to load", func(p config.Paths) error {
			return os.WriteFile(p.File, []byte(`{"projects": [`), 0o600)
		}},
		{"CA", "the runner's CA failed to load", func(p config.Paths) error {
			if err := os.MkdirAll(p.State, 0o700); err != nil {
				return err
			}
			return os.WriteFile(ca.Dir(p.State), nil, 0o600) // a file where the CA's folder goes
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := paths(t)
			if err := tc.breakIt(p); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, Options{Paths: p, Version: "1.2.3"}) }()
			select {
			case err := <-done:
				if err == nil {
					t.Error("Run = nil, want the error")
				}
			case <-time.After(5 * time.Second):
				t.Error("Run did not return")
			}
			if !logged(p, tc.log) {
				t.Errorf("the log has no %q", tc.log)
			}
		})
	}
}

func TestStop(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	writeConfig(t, p)
	c, done := start(t, p)
	if err := c.Stop(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return within a second of stop")
	}
	if _, err := os.Stat(p.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket left behind: %v", err)
	}
	if _, err := c.Status(ctxT(t)); !errors.Is(err, localapi.ErrNotRunning) {
		t.Errorf("Status after stop = %v, want ErrNotRunning", err)
	}
}

// CLR-581: a stop while the projects start and Docker does not answer their
// sign-in checks ends the check in flight and starts no further project.
func TestStopWhileProjectsStart(t *testing.T) {
	keyring.MockInit()
	old := projectExec
	t.Cleanup(func() { projectExec = old })
	asked := make(chan struct{}, 100)
	projectExec = func(ctx context.Context, _ []string, _ ...string) (string, error) {
		asked <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	a := newApp(t)
	p := paths(t)
	pa, pb := project(a.url, "A"), project(a.url, "B")
	writeConfig(t, p, pa, pb)
	setToken(t, p, pa)
	setToken(t, p, pb)
	c, done := start(t, p)
	<-asked
	stopAndWait(t, false, c, done)
	raw, _ := os.ReadFile(p.Log)
	if strings.Contains(string(raw), `"msg":"project started","project":"B"`) {
		t.Errorf("B started after the stop:\n%s", raw)
	}
}

// CLR-609: a detection that could not look, as here where every Docker command
// fails, is tried again on the round of the model lists, not an hour later.
func TestAFailedDetectionIsTriedAgainOnTheModelsRound(t *testing.T) {
	keyring.MockInit()
	old := run.ModelsEvery
	t.Cleanup(func() { run.ModelsEvery = old })
	run.ModelsEvery = 10 * time.Millisecond
	a := newApp(t)
	p := paths(t)
	pa := project(a.url, "A")
	writeConfig(t, p, pa)
	setToken(t, p, pa)
	start(t, p)
	waitFor(t, "more detections than the start and Docker's first check make", func() bool {
		raw, _ := os.ReadFile(p.Log)
		return strings.Count(string(raw), `"msg":"detection failed"`) >= 5
	})
}

func TestReload(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	pa, pb := project(a.url, "A"), project(a.url, "B")
	writeConfig(t, p, pa)
	setToken(t, p, pa)
	setToken(t, p, pb)
	c, _ := start(t, p)
	waitFor(t, "A to poll", func() bool { return a.countOf("A") >= 1 })
	before := a.countOf("A")

	writeConfig(t, p, pa, pb)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if _, ok := status(t, c)["B"]; !ok {
		t.Fatal("status does not list B after reload")
	}
	// A's loop takes the new config and polls on; B polls for the first time.
	var raw []byte
	waitFor(t, "both loops to poll", func() bool {
		raw, _ = os.ReadFile(p.Log)
		return a.countOf("A") > before && a.countOf("B") >= 1 && !status(t, c)["A"].Draining &&
			strings.Contains(string(raw), `"msg":"project takes the new config","project":"A"`)
	})
	// CLR-376: the process and its id stay, so A's old loop sends no leaving poll.
	if got := a.leavingOf("A"); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "leaving") }) {
		t.Errorf("A's polls %q after a reload", got)
	}
	// Decision 2026-12-09-reload-in-place: A, unchanged, keeps its loop; B starts.
	if a, b, m := strings.Count(string(raw), `"msg":"project started","project":"A"`), strings.Count(string(raw), `"msg":"project started","project":"B"`), strings.Count(string(raw), `"msg":"project stopped"`); a != 1 || b != 1 || m != 0 {
		t.Errorf("A started %d, B %d times, a project stopped %d times; want 1, 1 and 0:\n%s", a, b, m, raw)
	}

	// CLR-370: the status carries auto-update, on while unset, and a reload
	// changes it.
	if s, err := c.Status(ctxT(t)); err != nil || !s.AutoUpdate {
		t.Errorf("status = %+v, %v; want auto-update on", s, err)
	}
	if err := (&config.Config{AutoUpdate: "off", Projects: []config.Project{pa, pb}}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if s, err := c.Status(ctxT(t)); err != nil || s.AutoUpdate {
		t.Errorf("status = %+v, %v; want auto-update off after the reload", s, err)
	}

	if err := os.WriteFile(p.File, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Reload(ctxT(t)); err == nil {
		t.Fatal("Reload of a broken config gave no error")
	}
	if m := status(t, c); len(m) != 2 {
		t.Errorf("after a failed reload status = %+v, want the old two projects", m)
	}
}

// CLR-509: a provider's server that does not answer while the daemon reloads
// keeps its last good list in the polls from then on, with its age.
func TestAReloadKeepsTheProvidersLastGoodModels(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	a.pollAfter.Store(1) // so a poll soon carries the first fetch
	p := paths(t)
	pa := project(a.url, "A")
	var down atomic.Bool
	lan := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			<-r.Context().Done()
			return
		}
		io.WriteString(w, `{"data":[{"id":"gemma"}]}`)
	}))
	t.Cleanup(lan.Close)
	cfg := &config.Config{Projects: []config.Project{pa}, Providers: []config.Provider{{Name: "lan", BaseURL: lan.URL + "/v1"}}}
	if err := cfg.Save(p.File); err != nil {
		t.Fatal(err)
	}
	setToken(t, p, pa)
	c, _ := start(t, p)
	const list = `"provider_models":[{"provider":"lan","models":["gemma"],"models_age":`
	waitFor(t, "a poll with the provider's models", func() bool {
		poll, _ := a.last()
		return strings.Contains(poll, list)
	})

	down.Store(true)
	before := a.count()
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two polls after the reload", func() bool { return a.count() >= before+2 })
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, poll := range a.polls[before:] {
		if !strings.Contains(poll, list) {
			t.Errorf("a poll after the reload lost the last good list: %s", poll)
		}
	}
}

func TestHeld(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	writeConfig(t, p)
	c, _ := start(t, p)
	err := Run(context.Background(), Options{Paths: p, Version: "x"})
	if !errors.Is(err, localapi.ErrHeld) || !strings.Contains(err.Error(), p.Socket) {
		t.Fatalf("second Run = %v, want ErrHeld naming %s", err, p.Socket)
	}
	if _, err := c.Status(ctxT(t)); err != nil {
		t.Fatalf("first daemon stopped serving: %v", err)
	}
}

// The folder is the local API's only protection, also one that was there before (CLR-523).
func TestSocketFolderIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such mode bits")
	}
	keyring.MockInit()
	p := paths(t)
	writeConfig(t, p)
	dir := filepath.Dir(p.Socket)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // whatever the umask
		t.Fatal(err)
	}
	start(t, p)
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("socket folder is %o, want 700", fi.Mode().Perm())
	}
}

func TestStaleSocket(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	writeConfig(t, p)
	if err := os.MkdirAll(filepath.Dir(p.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", p.Socket)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(p.Socket); err != nil {
		t.Fatalf("no stale socket file: %v", err)
	}
	if _, err := (localapi.Client{Socket: p.Socket}).Status(ctxT(t)); !errors.Is(err, localapi.ErrNotRunning) {
		t.Errorf("Status on a stale socket = %v, want ErrNotRunning", err)
	}
	start(t, p)
}

func TestNotRunning(t *testing.T) {
	c := localapi.Client{Socket: filepath.Join(paths(t).Dir, "none")}
	ctx := ctxT(t)
	for name, err := range map[string]error{
		"status": func() error { _, err := c.Status(ctx); return err }(),
		"logs":   c.Logs(ctx, 1, io.Discard),
		"stop":   c.Stop(ctx),
		"reload": c.Reload(ctx),
	} {
		if !errors.Is(err, localapi.ErrNotRunning) {
			t.Errorf("%s = %v, want ErrNotRunning", name, err)
		}
	}
}

// CSR-44: POST /drain makes an idle daemon exit cleanly, like stop, once its
// loops have finished (the run package's tests cover a run in flight).
func TestDrain(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	writeConfig(t, p)
	c, done := start(t, p)
	if err := c.Drain(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return within a second of a drain with nothing in flight")
	}
	if _, err := c.Status(ctxT(t)); !errors.Is(err, localapi.ErrNotRunning) {
		t.Errorf("Status after drain = %v, want ErrNotRunning", err)
	}
}

// CLR-191: a project renamed with `rename` runs under its old ID, so its
// token is found, and shows its new key.
func TestRenamedProjectShowsItsKey(t *testing.T) {
	keyring.MockInit()
	a := newApp(t)
	p := paths(t)
	renamed := project(a.url, "CLR")
	renamed.LocalID = "CSR"
	writeConfig(t, p, renamed)
	setToken(t, p, renamed)
	c, _ := start(t, p)
	waitFor(t, "CLR to poll", func() bool {
		s, err := c.Status(ctxT(t))
		return err == nil && len(s.Projects) == 1 && s.Projects[0].Connected
	})
	if s, err := c.Status(ctxT(t)); err != nil || s.Projects[0].Project != "CLR" {
		t.Errorf("status %+v, %v; want project CLR", s, err)
	}
}

// CLR-212: runner-wide allow_hosts reach every project's environment allowlist
// alongside that project's own allow_hosts.
func TestRunnerAllowHostsReachEveryProject(t *testing.T) {
	keyring.MockInit()
	f := useFakeLoops(t)
	p := paths(t)
	pa := project("https://a.example.com", "A")
	pa.AllowHosts = []string{"only-a.example.com:443"}
	pb := project("https://b.example.com", "B")
	setToken(t, p, pa)
	setToken(t, p, pb)
	saveConfig(t, p, []string{"global.example.com:443"}, pa, pb)
	start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	allowA, allowB := f.of("A")[0], f.of("B")[0]
	for _, want := range []string{"global.example.com:443", "only-a.example.com:443"} {
		if !slices.Contains(allowA, want) {
			t.Errorf("project A allow = %q, missing %q", allowA, want)
		}
	}
	if !slices.Contains(allowB, "global.example.com:443") || slices.Contains(allowB, "only-a.example.com:443") {
		t.Errorf("project B allow = %q, want global only", allowB)
	}
}

// CLR-257: runner-wide allow_skills reach every project's runs, alongside
// that project's own.
func TestAllowSkillsReachEveryProject(t *testing.T) {
	keyring.MockInit()
	f := useFakeLoops(t)
	p := paths(t)
	global := config.AllowedSkill{Name: "ponytail", URL: "https://github.com/o/ponytail"}
	own := config.AllowedSkill{Name: "impeccable", URL: "https://github.com/o/impeccable"}
	pa := project("https://a.example.com", "A")
	pa.AllowSkills = []config.AllowedSkill{own}
	pb := project("https://b.example.com", "B")
	setToken(t, p, pa)
	setToken(t, p, pb)
	if err := (&config.Config{AllowSkills: []config.AllowedSkill{global}, Projects: []config.Project{pa, pb}}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	f.mu.Lock()
	a, b := f.skills["A"], f.skills["B"]
	f.mu.Unlock()
	if !slices.Equal(a, []config.AllowedSkill{global, own}) || !slices.Equal(b, []config.AllowedSkill{global}) {
		t.Errorf("A allows %v, B %v", a, b)
	}
}

// CLR-283: at start the daemon removes the transcripts each project keeps no
// longer, by the project's own transcript_days or the runner-wide one, and
// a project of 0 days discards each run's when it ends.
func TestSweepsTranscriptsAtStart(t *testing.T) {
	keyring.MockInit()
	f := useFakeLoops(t)
	p := paths(t)
	year, two, zero := 365, 2, 0
	pa := project("https://a.example.com", "A")
	pa.TranscriptDays = &year
	pb := project("https://b.example.com", "B")
	pb.TranscriptDays = &zero
	setToken(t, p, pa)
	setToken(t, p, pb)
	if err := (&config.Config{TranscriptDays: &two, Projects: []config.Project{pa, pb}}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	run := time.Now().Add(-5 * 24 * time.Hour).UTC().Format("20060102T150405Z")
	var dirs []string
	for _, key := range []string{"A", "B", "GONE"} { // GONE: a project no longer in the config
		dir := filepath.Join(p.State, "transcripts", key, key+"-1", run)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-5 * 24 * time.Hour)
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	start(t, p)
	gone := func(dir string) bool { _, err := os.Stat(dir); return os.IsNotExist(err) }
	waitFor(t, "B's and GONE's runs to go", func() bool { return gone(dirs[1]) && gone(dirs[2]) })
	if gone(dirs[0]) {
		t.Error("A's run is gone, though A keeps its runs a year")
	}
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	f.mu.Lock()
	if f.drop["A"] || !f.drop["B"] {
		t.Errorf("DiscardTranscripts A %v, B %v; want B only", f.drop["A"], f.drop["B"])
	}
	f.mu.Unlock()
	waitFor(t, "the log line of the 2 runs removed", func() bool {
		b, _ := os.ReadFile(p.Log)
		return strings.Contains(string(b), `"msg":"transcripts removed","runs":2,"by_age":2,"by_size":0`)
	})
}

// CLR-617: of two projects with one key, the sweep removes only the history of
// the one that keeps none. The history an older runner kept by key moves at
// the first start to the one project with that key, and stays when two have it.
func TestHistoryIsKeptByProjectID(t *testing.T) {
	keyring.MockInit()
	useFakeLoops(t)
	p := paths(t)
	zero, month := 0, 30
	in := func(workspace, key string, days *int) config.Project {
		pr := project("https://"+workspace+".example.com", key)
		pr.Workspace, pr.TranscriptDays = workspace, days
		return pr
	}
	writeConfig(t, p, in("acme", "CLR", &zero), in("beta", "CLR", &month), in("acme", "WEB", &month))
	old := time.Now().Add(-5 * 24 * time.Hour)
	run := func(project, issue string) string {
		dir := filepath.Join(p.State, "transcripts", project, issue, old.UTC().Format("20060102T150405Z"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	there := func(dir string) bool { _, err := os.Stat(dir); return err == nil }
	acme, beta, shared, web := run("acme-CLR", "CLR-1"), run("beta-CLR", "CLR-1"), run("CLR", "CLR-1"), run("WEB", "WEB-1")
	start(t, p)
	waitFor(t, "acme's run to go", func() bool { return !there(acme) })
	if !there(beta) {
		t.Error("beta's run is gone, though beta keeps its runs 30 days")
	}
	if !there(shared) {
		t.Error("the old folder CLR, which two projects may own, did not stay")
	}
	if moved := filepath.Join(p.State, "transcripts", "acme-WEB", "WEB-1", filepath.Base(web)); there(web) || !there(moved) {
		t.Errorf("WEB's old run: under the key %v, under the ID %v; want it moved", there(web), there(moved))
	}
}

// CLR-617: the containers of a run are those of the project with that ID, not
// of another one with its key.
func TestStatsAreOfTheProjectWithThatID(t *testing.T) {
	d := &daemon{slots: map[string]*slot{}}
	var asked []string
	for _, id := range []string{"acme-CLR", "beta-CLR"} {
		d.slots[id] = &slot{id: id, env: &environment.Docker{Project: id, Exec: func(context.Context, []string, ...string) (string, error) {
			asked = append(asked, id)
			return "", nil
		}}}
	}
	for _, id := range []string{"beta-CLR", "acme-CLR", "CLR"} { // CLR: an old folder no project owns
		if cs, err := d.stats(t.Context(), id, "CLR-1"); err != nil || cs == nil || len(cs) != 0 {
			t.Errorf("stats of %s = %v, %v", id, cs, err)
		}
	}
	if got := strings.Join(asked, " "); got != "beta-CLR acme-CLR" {
		t.Errorf("asked the Docker of %s, want beta-CLR acme-CLR", got)
	}
}

// dockerAs answers environment.CheckDocker's docker calls as a Docker in
// state does, the state of the moment; any other command fails, so nothing
// tries to start it.
func dockerAs(state *atomic.Value) workspace.Exec {
	return func(_ context.Context, _ []string, argv ...string) (string, error) {
		s := state.Load().(string)
		switch {
		case argv[0] != "docker" || len(argv) < 2:
			return "", errors.New(argv[0] + ": exit status 1")
		case argv[1] == "version":
			switch s {
			case environment.DockerNotInstalled:
				return "", &exec.Error{Name: "docker", Err: exec.ErrNotFound}
			case environment.DockerNotRunning:
				return "", errors.New("exit status 1")
			case environment.DockerTooOld:
				return "25.0.5\n", nil
			}
			return "27.3.1\n", nil
		case argv[1] != "run":
			return "", errors.New(strings.Join(argv, " ") + ": exit status 1")
		}
		free := 40 << 20
		if s == environment.DockerLowDisk {
			free = 1 << 20
		}
		return fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted on\noverlay 61202244 20414012 %d 36%% /\n", free), nil
	}
}

// quickDocker makes the daemon check Docker every 10 ms and give a start 50 ms.
func quickDocker(t *testing.T) {
	every, wait, goos := dockerEvery, dockerStartWait, dockerOS
	t.Cleanup(func() { dockerEvery, dockerStartWait, dockerOS = every, wait, goos })
	dockerEvery, dockerStartWait, dockerOS = 10*time.Millisecond, 50*time.Millisecond, "linux"
}

// dockerOf is the Docker state the daemon's status says.
func dockerOf(t *testing.T, c localapi.Client) localapi.Docker {
	s, err := c.Status(ctxT(t))
	if err != nil || s.Docker == nil {
		t.Fatalf("status = %+v, %v; want Docker's state", s, err)
	}
	return *s.Docker
}

// Decision 2026-12-04-docker-watched: Docker is watched for as long as the
// daemon runs, and its status follows it both ways. The project's loop
// polls whatever Docker's state is: while Docker is not fine it offers no
// slot and reports why with its code; once Docker is fine it offers its
// slot again, without a restart.
func TestDockerIsWatched(t *testing.T) {
	quickDocker(t)
	for _, down := range []string{environment.DockerNotInstalled, environment.DockerNotRunning, environment.DockerTooOld, environment.DockerLowDisk} {
		t.Run(down, func(t *testing.T) {
			var state atomic.Value
			state.Store(down)
			keyring.MockInit()
			a := newApp(t)
			a.pollAfter.Store(1)
			p := paths(t)
			pa := project(a.url, "A")
			writeConfig(t, p, pa)
			setToken(t, p, pa)
			c, _ := startWith(t, Options{Paths: p, Version: "1.2.3", Exec: dockerAs(&state)})
			_, why := environment.CheckDocker(t.Context(), dockerAs(&state))
			code := `"message_code":"` + text.Of(why).Code + `"`
			waitFor(t, "Docker's state", func() bool { return dockerOf(t, c).State == down })
			if got := dockerOf(t, c); got.Sentence != why.Error() {
				t.Errorf("docker = %+v, want sentence %q", got, why)
			}
			waitFor(t, "a poll that reports Docker", func() bool { r, _ := a.last(); return strings.Contains(r, code) })
			if r, idle := a.last(); idle || strings.Count(r, `"kind":"docker"`) != 1 {
				t.Errorf("poll while Docker is %s: idle %v, report %s; want no slot and one docker error", down, idle, r)
			}

			n := a.count()
			state.Store(environment.DockerFine)
			waitFor(t, "Docker fine", func() bool { return dockerOf(t, c) == localapi.Docker{State: environment.DockerFine} })
			waitFor(t, "a poll with a slot once Docker is fine", func() bool { return a.idleSince(n) })

			// Fine is not the end of it, though while Docker is fine only
			// whether it answers is checked, not its engine or disk.
			state.Store(down)
			if down == environment.DockerTooOld || down == environment.DockerLowDisk {
				time.Sleep(50 * time.Millisecond) // several checks
				if got := dockerOf(t, c).State; got != environment.DockerFine {
					t.Errorf("Docker %s while it answers, want fine until it stops", got)
				}
				return
			}
			waitFor(t, "Docker's state after it was fine", func() bool { return dockerOf(t, c).State == down })
			waitFor(t, "a poll that reports Docker again", func() bool { r, idle := a.last(); return !idle && strings.Contains(r, code) })
		})
	}
}

// starts counts the starts of Docker the daemon runs through x, on a Linux
// with rootless Docker when rootless, else with system Docker; each start
// fails, unless started.
func starts(x workspace.Exec, rootless bool, started ...bool) (workspace.Exec, *atomic.Int32) {
	n := &atomic.Int32{}
	return func(ctx context.Context, env []string, argv ...string) (string, error) {
		switch strings.Join(argv, " ") {
		case "systemctl --user cat docker.service":
			if rootless {
				return "", nil
			}
		case "systemctl --user start docker":
			n.Add(1)
			if len(started) > 0 && started[0] {
				return "", nil
			}
			return "", errors.New("Job for docker.service failed")
		}
		return x(ctx, env, argv...)
	}, n
}

// CLR-541: the images an update left behind are removed once per start, as
// soon as Docker is fine and not again after an outage; a failure is a warning.
func TestOldImagesRemovedOnceAtStart(t *testing.T) {
	quickDocker(t)
	keyring.MockInit()
	var state atomic.Value
	state.Store(environment.DockerNotRunning)
	docker := dockerAs(&state)
	var lists, removals atomic.Int32
	p := paths(t)
	c, _ := startWith(t, Options{Paths: p, Version: "1.2.3", Exec: func(ctx context.Context, env []string, argv ...string) (string, error) {
		switch cmd := strings.Join(argv, " "); {
		case strings.HasPrefix(cmd, "docker image ls "):
			lists.Add(1)
			return "cinderline-proxy:000000000001\n", nil
		case cmd == "docker image rm cinderline-proxy:000000000001":
			removals.Add(1)
			return "", errors.New("image is in use")
		}
		return docker(ctx, env, argv...)
	}})
	waitFor(t, "Docker down", func() bool { return dockerOf(t, c).State == environment.DockerNotRunning })
	if n := lists.Load(); n != 0 {
		t.Errorf("%d image lists while Docker is down, want none", n)
	}
	for range 2 {
		state.Store(environment.DockerFine)
		waitFor(t, "Docker fine", func() bool { return dockerOf(t, c).State == environment.DockerFine })
		waitFor(t, "the warning", func() bool {
			b, _ := os.ReadFile(p.Log)
			return strings.Contains(string(b), `"level":"WARN","msg":"old images not all removed"`)
		})
		state.Store(environment.DockerNotRunning)
		waitFor(t, "Docker down again", func() bool { return dockerOf(t, c).State == environment.DockerNotRunning })
	}
	time.Sleep(50 * time.Millisecond) // a second removal would have started
	if l, r := lists.Load(), removals.Load(); l != 1 || r != 1 {
		t.Errorf("%d lists and %d removals, want one of each per start", l, r)
	}
}

// Decision 2026-12-04-docker-watched: a Docker that does not run is started
// once per outage, and only one the runner can start without sudo; after
// dockerStartWait the sentence says the start did not help, with what it
// said. Docker in another state is not started.
func TestDockerIsStartedOncePerOutage(t *testing.T) {
	quickDocker(t)
	keyring.MockInit()
	var state atomic.Value
	state.Store(environment.DockerFine)
	x, n := starts(dockerAs(&state), true)
	c, _ := startWith(t, Options{Paths: paths(t), Version: "1.2.3", Exec: x})
	waitFor(t, "Docker fine", func() bool { return dockerOf(t, c).State == environment.DockerFine })
	for outage := int32(1); outage <= 2; outage++ {
		state.Store(environment.DockerNotRunning)
		waitFor(t, "the start's failure", func() bool {
			return dockerOf(t, c).Sentence == "The runner tried to start Docker, and it is still not running: Job for docker.service failed"
		})
		time.Sleep(50 * time.Millisecond) // several checks
		if got := n.Load(); got != outage {
			t.Fatalf("%d starts in outage %d, want one per outage", got, outage)
		}
		state.Store(environment.DockerFine)
		waitFor(t, "Docker fine", func() bool { return dockerOf(t, c).State == environment.DockerFine })
	}

	// A start that went well but did not help: the sentence has what the check says.
	state.Store(environment.DockerNotRunning)
	x, _ = starts(dockerAs(&state), true, true)
	c, _ = startWith(t, Options{Paths: paths(t), Version: "1.2.3", Exec: x})
	waitFor(t, "the start's failure", func() bool {
		return dockerOf(t, c).Sentence == "The runner tried to start Docker, and it is still not running: exit status 1"
	})

	for _, tc := range []struct {
		state    string
		rootless bool
	}{
		{environment.DockerNotRunning, false}, // system Docker needs sudo
		{environment.DockerNotInstalled, true},
		{environment.DockerTooOld, true},
		{environment.DockerLowDisk, true},
	} {
		var state atomic.Value
		state.Store(tc.state)
		x, n := starts(dockerAs(&state), tc.rootless)
		c, _ := startWith(t, Options{Paths: paths(t), Version: "1.2.3", Exec: x})
		waitFor(t, "Docker's state", func() bool { return dockerOf(t, c).State == tc.state })
		time.Sleep(100 * time.Millisecond) // past dockerStartWait
		_, why := environment.CheckDocker(t.Context(), dockerAs(&state))
		if got := dockerOf(t, c); n.Load() != 0 || got.Sentence != why.Error() {
			t.Errorf("%s, rootless %v: %d starts, sentence %q; want none and %q", tc.state, tc.rootless, n.Load(), got.Sentence, why)
		}
	}
}

// Once Docker is fine, a loop whose project has unbuilt clients, as one
// built while Docker was down has, drains so fill builds it again; the
// others go on.
func TestRebuildDrainsOnlyLoopsWithUnbuiltClients(t *testing.T) {
	blind, ok := &run.Project{Unbuilt: []string{"claude"}}, &run.Project{}
	sb := &slot{id: "A", proj: blind, drain: make(chan struct{}), blind: true}
	so := &slot{id: "B", proj: ok, drain: make(chan struct{})}
	d := &daemon{ids: []string{"A", "B"}, live: []*run.Project{blind, ok}, slots: map[string]*slot{"A": sb, "B": so}}
	d.rebuild()
	d.rebuild() // a second turn to fine closes nothing twice
	select {
	case <-sb.drain:
	default:
		t.Error("the loop with unbuilt clients does not drain")
	}
	if !sb.stale || d.live[0] != nil || so.stale || d.live[1] != ok {
		t.Errorf("A stale %v, live %v; B stale %v, live %v; want A drained and no longer live, B as it was", sb.stale, d.live[0], so.stale, d.live[1])
	}
}

// When no running project could ask a Claude Code for its models, that is an
// error and not "no new model", which the updater would remember.
func TestNewModelsNotAsked(t *testing.T) {
	keyring.MockInit()
	state := paths(t).State
	noDocker := func(context.Context, []string, ...string) (string, error) { return "", errors.New("no docker") }
	// Never detected, so its Claude Code is not ready.
	proj, err := run.NewProject(t.Context(), config.Project{URL: "http://cinderline.invalid", Key: "A", NoRepository: true}, nil, secrets.New(state), state,
		&environment.Docker{Exec: noDocker}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []*daemon{{live: []*run.Project{proj}}, {}} { // none runs in the second
		if m, err := d.newModels(t.Context(), tools.Pinned()); m != nil || !errors.Is(err, tools.ErrNotAsked) {
			t.Fatalf("new %v, %v; want ErrNotAsked", m, err)
		}
	}
}

// A reload makes a new updater and a new version of each project: all of them
// share the process's one count of failed updates, so none is lost.
func TestFailedUpdatesOutliveAReload(t *testing.T) {
	keyring.MockInit()
	old := projectExec
	t.Cleanup(func() { projectExec = old })
	projectExec = func(context.Context, []string, ...string) (string, error) { return "", errors.New("no docker") }
	d := &daemon{ctx: t.Context(), o: Options{Paths: paths(t)}, log: slog.New(slog.DiscardHandler), cfg: &config.Config{}, failures: &tools.Failures{},
		releases: newReleases("1.2.3", slog.New(slog.DiscardHandler))}
	p := config.Project{URL: "http://cinderline.invalid", Key: "A", NoRepository: true}
	proj, _, err := d.build(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]tools.Failure{"codex": {Version: "0.172.0"}}
	d.updater().Failures.Record(tools.Pinned(), failed)
	d.cfg = &config.Config{}
	if _, _, err := d.build(p, proj); err != nil {
		t.Fatal(err)
	}
	d.updater().Failures.Record(tools.Pinned(), failed)
	if fl, ok := proj.Current().Failures.Repeated("codex"); !ok || fl.Live != tools.CodexVersion {
		t.Errorf("repeated %+v, %v after a reload between two failures; want codex", fl, ok)
	}
}
