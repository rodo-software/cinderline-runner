package web

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/ca"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

func TestAPIStatusAnswersTheStatus(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	st := localapi.Status{Version: "1.2.3", PID: 42, Projects: []localapi.ProjectStatus{{Project: "CLR", Connected: true}}, Memory: &localapi.Memory{Budget: 8, Reserved: 2},
		Docker: &localapi.Docker{State: "not_running", Sentence: "Docker Desktop is not running: start it and wait until it says it is running"}}
	w := doTo(t, Handler(dir, port, Handlers{Status: func() localapi.Status { return st }}), "GET", "/api/status", tok, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET /api/status = %d, %q, want 200 application/json", w.Code, w.Header().Get("Content-Type"))
	}
	want, _ := json.Marshal(st)
	if got := strings.TrimSpace(w.Body.String()); got != string(want) || !strings.Contains(got, `"docker":{"state":"not_running","sentence":"Docker Desktop is not running`) {
		t.Errorf("body %s, want %s with Docker's state and sentence", got, want)
	}
}

// Settings' Runner section says from the status whether a newer release
// is out or this is the latest, and nothing before the first check.
func TestAPIStatusCarriesTheLatestRelease(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		release *localapi.Release
		want    string
	}{
		{&localapi.Release{Latest: "1.3.0", Published: at, Behind: true}, `"release":{"latest":"1.3.0","published":"2026-12-01T10:00:00Z","behind":true}`},
		{&localapi.Release{Latest: "1.2.3", Published: at}, `"release":{"latest":"1.2.3","published":"2026-12-01T10:00:00Z","behind":false}`},
		{nil, ""},
	} {
		st := localapi.Status{Version: "1.2.3", Release: c.release}
		w := doTo(t, Handler(dir, port, Handlers{Status: func() localapi.Status { return st }}), "GET", "/api/status", tok, nil)
		got := w.Body.String()
		if c.want == "" && strings.Contains(got, `"release"`) || !strings.Contains(got, c.want) {
			t.Errorf("body %s, want %s", got, cmp.Or(c.want, "no release"))
		}
	}
	b, err := fs.ReadFile(static, "settings.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, sentence := range []string{"A newer release is available: ", "This is the latest release."} {
		if !strings.Contains(string(b), sentence) {
			t.Errorf("settings.js does not say %q", sentence)
		}
	}
}

// CLR-373: /api/status carries the update's sentence when the runner is
// behind with auto-update off or an update failed, and none otherwise; the
// Overview shows it under "Needs you" and counts it in its headline, and
// Settings in its Runner section (decision 2026-12-05-auto-update).
func TestAPIStatusCarriesTheUpdateSentence(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	behind := &localapi.Release{Latest: "1.3.0", Behind: true}
	for _, c := range []struct {
		name    string
		version string
		release *localapi.Release
		auto    bool
		update  string
		want    string // "": no sentence
	}{
		{"behind and off", "1.2.3", behind, false, "", "auto-update is off"},
		{"failed", "1.2.3", behind, true, "failed: exit status 22", "failed: exit status 22"},
		{"behind and on, waiting", "1.2.3", behind, true, "", ""},
		{"at the latest", "1.3.0", &localapi.Release{Latest: "1.3.0"}, false, "", ""},
		{"dev", "dev", nil, false, "", ""},
	} {
		st := localapi.Handlers{Version: c.version, Status: func() []localapi.ProjectStatus { return nil },
			Release: func() *localapi.Release { return c.release }, AutoUpdate: func() bool { return c.auto }, Update: func() string { return c.update }}.Snapshot()
		got := doTo(t, Handler(dir, port, Handlers{Status: func() localapi.Status { return st }}), "GET", "/api/status", tok, nil).Body.String()
		has := strings.Contains(got, `"update_sentence":`)
		if c.want == "" && has || c.want != "" && (!has || !strings.Contains(got, c.want)) {
			t.Errorf("%s: body %s, want %s", c.name, got, cmp.Or(c.want, "no update_sentence"))
		}
	}
	for page, s := range map[string]string{"overview.js": "st.update_sentence", "settings.js": "st.update_sentence"} {
		b, err := fs.ReadFile(static, page)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), s) {
			t.Errorf("%s does not show %s", page, s)
		}
	}
}

// Decision 2026-12-05-one-active-runner: /api/status carries why a project
// stands by, and the pages show it: its state, the Overview's "Needs you"
// and the project's facts.
func TestAPIStatusCarriesStandingBy(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	st := localapi.Status{Version: "1.2.3", Projects: []localapi.ProjectStatus{{Project: "CSR", StandingBy: "another runner uses your runner token for this project."}}}
	got := doTo(t, Handler(dir, port, Handlers{Status: func() localapi.Status { return st }}), "GET", "/api/status", tok, nil).Body.String()
	if !strings.Contains(got, `"standing_by":"another runner uses your runner token for this project."`) {
		t.Errorf("body %s", got)
	}
	for _, page := range []string{"app.js", "overview.js", "project.js", "setup.js", "projects.js"} {
		b, err := fs.ReadFile(static, page)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), ".standing_by") {
			t.Errorf("%s does not show standing_by", page)
		}
	}
}

// stream opens /api/status/stream on a server of h and returns its data
// lines (and event lines, whole) and its comment lines as they come; the stream ends with the test.
func stream(t *testing.T, h Handlers) (data, comments <-chan string) {
	t.Helper()
	return streamPath(t, h, "/api/status/stream")
}

// streamPath is stream of path.
func streamPath(t *testing.T, h Handlers, path string) (data, comments <-chan string) {
	t.Helper()
	dir := t.TempDir()
	tok := token(t, dir)
	srv := httptest.NewServer(Handler(dir, port, h))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+path, nil)
	req.Host = "127.0.0.1:7420"
	req.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d, %q, want 200 text/event-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	d, c := make(chan string, 100), make(chan string, 100)
	go func() {
		s := bufio.NewScanner(resp.Body)
		for s.Scan() {
			switch line := s.Text(); {
			case strings.HasPrefix(line, "data: "):
				d <- strings.TrimPrefix(line, "data: ")
			case strings.HasPrefix(line, "event: "): // as is, so a test tells it from data
				d <- line
			case strings.HasPrefix(line, ":"):
				c <- line
			}
		}
	}()
	return d, c
}

// changing is a status whose version a test sets.
type changing struct {
	mu      sync.Mutex
	version string
}

func (c *changing) status() localapi.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return localapi.Status{Version: c.version}
}

func (c *changing) set(v string) {
	c.mu.Lock()
	c.version = v
	c.mu.Unlock()
}

func next(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", what)
		return ""
	}
}

func TestStreamSendsTheStatusAtOnce(t *testing.T) {
	c := &changing{version: "1"}
	data, _ := stream(t, Handlers{Status: c.status, Tick: time.Hour}) // no tick comes: the first event must not wait for one
	if got := next(t, data, "first event"); got != `{"version":"1","pid":0,"projects":null,"auto_update":false}` {
		t.Errorf("first event %s", got)
	}
}

func TestStreamSendsAChangeOnly(t *testing.T) {
	c := &changing{version: "1"}
	data, _ := stream(t, Handlers{Status: c.status, Tick: time.Millisecond})
	next(t, data, "first event")
	select {
	case got := <-data:
		t.Fatalf("event %s without a change", got)
	case <-time.After(50 * time.Millisecond): // fifty ticks
	}
	c.set("2")
	if got := next(t, data, "event after a change"); !strings.Contains(got, `"version":"2"`) {
		t.Errorf("event after a change %s, want version 2", got)
	}
}

func TestStreamPings(t *testing.T) {
	c := &changing{version: "1"}
	_, comments := stream(t, Handlers{Status: c.status, Tick: time.Millisecond})
	if got := next(t, comments, "ping"); got != ": ping" {
		t.Errorf("comment %q, want \": ping\"", got)
	}
}

// following is a log of tail whose new lines a test sends; n is the tail
// length the route asked for.
type following struct {
	tail  string
	lines chan []byte
	n     chan int
}

func newFollowing(tail string) *following {
	return &following{tail: tail, lines: make(chan []byte, 10), n: make(chan int, 1)}
}

func (f *following) follow(n int) ([]byte, <-chan []byte, func(), error) {
	f.n <- n
	return []byte(f.tail), f.lines, func() {}, nil
}

func TestLogSendsTheTailThenNewLines(t *testing.T) {
	f := newFollowing(`{"msg":"one"}` + "\n" + `{"msg":"two"}` + "\n")
	data, _ := streamPath(t, Handlers{Follow: f.follow}, "/api/log?tail=2")
	if n := <-f.n; n != 2 {
		t.Errorf("followed %d lines, want 2", n)
	}
	for _, want := range []string{`{"msg":"one"}`, `{"msg":"two"}`} {
		if got := next(t, data, "tail line"); got != want {
			t.Errorf("tail event %s, want %s", got, want)
		}
	}
	f.lines <- []byte(`{"msg":"three"}` + "\n")
	if got := next(t, data, "new line"); got != `{"msg":"three"}` {
		t.Errorf("new event %s, want {\"msg\":\"three\"}", got)
	}
}

func TestLogTailDefaultsTo200(t *testing.T) {
	f := newFollowing("")
	streamPath(t, Handlers{Follow: f.follow}, "/api/log")
	if n := <-f.n; n != 200 {
		t.Errorf("followed %d lines, want 200", n)
	}
}

func TestLogRefusesABadTail(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	f := newFollowing("")
	for _, tail := range []string{"x", "-1", "5001", "1.5"} {
		w := doTo(t, Handler(dir, port, Handlers{Follow: f.follow}), "GET", "/api/log?tail="+tail, tok, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("tail=%q: %d, want 400", tail, w.Code)
		}
	}
	streamPath(t, Handlers{Follow: f.follow}, "/api/log?tail=5000") // fails the test unless 200
	if n := <-f.n; n != 5000 {
		t.Errorf("followed %d lines, want 5000", n)
	}
}

// configHandler serves the config API on a config.json with one project,
// counting the reloads, which answer reloadErr.
func configHandler(t *testing.T, reloadErr error) (h http.Handler, tok string, paths config.Paths, reloads *int) {
	t.Helper()
	dir := t.TempDir()
	paths = config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: dir}
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	if err := (&config.Config{Projects: []config.Project{web}, MaxParallelRuns: 3}).Save(paths.File); err != nil {
		t.Fatal(err)
	}
	reloads = new(int)
	keyring.MockInit() // no test of this package may use t.Parallel
	h = Handler(dir, port, Handlers{Paths: paths, Reload: func() error { *reloads++; return reloadErr },
		Secrets: secrets.New(dir), Exec: lsRemote, Log: slog.New(slog.NewTextHandler(&logged, nil))})
	return h, token(t, dir), paths, reloads
}

// repoToken is the one token lsRemote accepts.
const repoToken = "the-good-git-token"

// logged is what the config API logged, for the tests that look for a token in it.
var logged bytes.Buffer

// lsRemote is a git check that accepts only repoToken; its refusal echoes
// the token it got, as a careless git could.
func lsRemote(_ context.Context, env []string, _ ...string) (string, error) {
	if !slices.Equal(env, []string{"GIT_TOKEN=" + repoToken}) {
		return "", errors.New("authentication failed for " + strings.Join(env, " "))
	}
	return "", nil
}

// put sends body to path of h as the page does: same origin, with the token.
func put(t *testing.T, h http.Handler, tok, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, "PUT", tok, path, body)
}

// send is put with another method.
func send(t *testing.T, h http.Handler, method, tok, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:7420"
	r.Header.Set("Origin", "http://127.0.0.1:7420")
	r.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// CLR-294: GET /api/config answers config.json, whether the page is on and
// where, and the defaults of what the config leaves unset.
func TestAPIConfig(t *testing.T) {
	h, tok, _, _ := configHandler(t, nil)
	var got struct {
		Config   config.Config `json:"config"`
		WebOn    *bool         `json:"web_on"`
		WebAddr  string        `json:"web_addr"`
		Defaults struct {
			Memory            string `json:"memory"`
			MaxParallelRuns   int    `json:"max_parallel_runs"`
			TranscriptDays    int    `json:"transcript_days"`
			TranscriptMaxSize string `json:"transcript_max_size"`
			KeepSessionsFor   string `json:"keep_sessions_for"`
			MinFreeDisk       string `json:"min_free_disk"`
		} `json:"defaults"`
	}
	getJSON(t, h, tok, "/api/config", &got)
	if len(got.Config.Projects) != 1 || got.Config.Projects[0].Key != "WEB" || got.Config.MaxParallelRuns != 3 {
		t.Errorf("config %+v, want config.json's", got.Config)
	}
	if got.WebOn == nil || !*got.WebOn || got.WebAddr != "127.0.0.1:7420" {
		t.Errorf("web_on %v, web_addr %q; want true, 127.0.0.1:7420", got.WebOn, got.WebAddr)
	}
	var ids struct {
		Config struct {
			Projects []struct{ ID, Label string } `json:"projects"`
		} `json:"config"`
	}
	getJSON(t, h, tok, "/api/config", &ids)
	if p := ids.Config.Projects; len(p) != 1 || p[0].ID != "WEB" || p[0].Label != "WEB" {
		t.Errorf("projects %+v, want the ID and label WEB, which config.json leaves out", p)
	}
	d := got.Defaults
	if d.Memory != "4g" || d.MaxParallelRuns != 1 || d.TranscriptDays != 14 || d.TranscriptMaxSize != "1g" ||
		d.KeepSessionsFor != "7d" || d.MinFreeDisk != "10GB" {
		t.Errorf("defaults %+v", d)
	}
}

// CLR-362, decision 2026-12-08-codex-usage-limits: GET /api/config says
// what was last seen of each client's sign-ins, null for nothing.
func TestAPIConfigSeen(t *testing.T) {
	dir := t.TempDir()
	paths := config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: dir}
	if err := (&config.Config{}).Save(paths.File); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]run.Seen{"runner": {Label: "runner"}})
	if err := config.WriteFile(filepath.Join(dir, run.WindowsFile("codex")), b); err != nil {
		t.Fatal(err)
	}
	keyring.MockInit()
	log := slog.New(slog.DiscardHandler)
	subs := map[string]*run.Subscription{"claude": run.NewSubscription(dir, "claude", log), "codex": run.NewSubscription(dir, "codex", log)}
	h := Handler(dir, port, Handlers{Paths: paths, Secrets: secrets.New(dir), Log: log, Subscriptions: subs})
	var got struct {
		Claude []run.Seen `json:"claude_seen"`
		Codex  []run.Seen `json:"codex_seen"`
	}
	getJSON(t, h, token(t, dir), "/api/config", &got)
	if got.Claude != nil || len(got.Codex) != 1 || got.Codex[0].Label != "runner" {
		t.Errorf("claude_seen %+v, codex_seen %+v", got.Claude, got.Codex)
	}
}

// The PUT writes config.json, then reloads the daemon.
// CLR-341: one of the three host policies, none other. CLR-471: a
// runner-wide consent is stored as consent, not cleared to nothing.
func TestAPIHostPolicy(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	for _, p := range []string{config.HostsLog, config.HostsStrict, config.HostsConsent} {
		w := put(t, h, tok, "/api/settings/host-policy", fmt.Sprintf(`{"policy": %q}`, p))
		if w.Code != http.StatusNoContent {
			t.Fatalf("PUT %s = %d %s, want 204", p, w.Code, w.Body)
		}
		cfg, err := config.Load(paths.File)
		if err != nil || cfg.HostPolicy != p || len(cfg.Projects) != 1 {
			t.Errorf("%s: config %+v, %v", p, cfg, err)
		}
	}
	if *reloads != 3 {
		t.Errorf("%d reloads, want 3", *reloads)
	}
	for _, body := range []string{`{"policy": "open"}`, `{"policy": ""}`, `{}`} {
		if w := put(t, h, tok, "/api/settings/host-policy", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", body, w.Code, w.Body)
		}
	}
	if *reloads != 3 {
		t.Errorf("%d reloads, want 3 after refusals", *reloads)
	}
}

// CLR-454: the same PUT sets or, with "", clears a project's or a
// provider's own policy, which GET /api/config shows; each write reloads.
func TestAPIHostPolicyOfAProjectAndAProvider(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	if w := send(t, h, "POST", tok, "/api/providers", `{"name": "lan", "base_url": "http://provider.example:8080/v1"}`); w.Code != http.StatusNoContent {
		t.Fatalf("add provider = %d %s", w.Code, w.Body)
	}
	*reloads = 0
	project := `"project": "WEB", "url": "https://a.example.com", "workspace": "default"`
	shown := func() (project, provider string) {
		var got struct {
			Config struct {
				Projects []struct {
					HostPolicy string `json:"host_policy"`
				}
				Providers []struct {
					HostPolicy string `json:"host_policy"`
				}
			}
		}
		getJSON(t, h, tok, "/api/config", &got)
		return got.Config.Projects[0].HostPolicy, got.Config.Providers[0].HostPolicy
	}
	for _, c := range []struct{ body, project, provider string }{
		{`{` + project + `, "policy": "strict"}`, "strict", ""},
		{`{"provider": "lan", "policy": "log"}`, "strict", "log"},
		{`{` + project + `, "policy": ""}`, "", "log"},
		{`{"provider": "lan", "policy": ""}`, "", ""},
	} {
		if w := put(t, h, tok, "/api/settings/host-policy", c.body); w.Code != http.StatusNoContent {
			t.Fatalf("PUT %s = %d %s, want 204", c.body, w.Code, w.Body)
		}
		if pr, pv := shown(); pr != c.project || pv != c.provider {
			t.Errorf("after %s: project %q, provider %q; want %q, %q", c.body, pr, pv, c.project, c.provider)
		}
	}
	if *reloads != 4 {
		t.Errorf("%d reloads, want 4", *reloads)
	}
	for _, body := range []string{
		`{"policy": ""}`, // the runner-wide level is never cleared
		`{` + project + `, "provider": "lan", "policy": "strict"}`,
		`{"provider": "nope", "policy": "strict"}`,
		`{"provider": "lan", "policy": "open"}`,
	} {
		if w := put(t, h, tok, "/api/settings/host-policy", body); w.Code < 400 || w.Code > 404 {
			t.Errorf("%s = %d %s, want a refusal", body, w.Code, w.Body)
		}
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.HostPolicy != "" || cfg.Projects[0].HostPolicy != "" || cfg.Providers[0].HostPolicy != "" || *reloads != 4 {
		t.Errorf("after refusals: config %+v, %v, %d reloads", cfg, err, *reloads)
	}
}

// CLR-370: GET /api/config says whether auto-update is on, on while unset;
// the PUT writes it through manage and reloads the daemon; Settings' Runner
// section has the switch and says what it does.
func TestAPIAutoUpdate(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	onNow := func() *bool {
		var got struct {
			AutoUpdate *bool `json:"auto_update"`
		}
		getJSON(t, h, tok, "/api/config", &got)
		return got.AutoUpdate
	}
	if v := onNow(); v == nil || !*v {
		t.Errorf("auto_update %v, want true while unset", v)
	}
	for _, on := range []bool{false, true} {
		if w := put(t, h, tok, "/api/settings/auto-update", fmt.Sprintf(`{"on": %v}`, on)); w.Code != http.StatusNoContent {
			t.Fatalf("PUT on %v = %d %s, want 204", on, w.Code, w.Body)
		}
		cfg, err := config.Load(paths.File)
		if err != nil || cfg.AutoUpdateOn() != on || len(cfg.Projects) != 1 {
			t.Errorf("on %v: config %+v, %v", on, cfg, err)
		}
		if v := onNow(); v == nil || *v != on {
			t.Errorf("on %v: /api/config says %v", on, v)
		}
	}
	if w := put(t, h, tok, "/api/settings/auto-update", `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("PUT {} = %d, want 400", w.Code)
	}
	if *reloads != 2 {
		t.Errorf("%d reloads, want 2", *reloads)
	}
	html, err := fs.ReadFile(static, "settings.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), `id="auto-update"`) || !strings.Contains(string(html), "installs a new release by itself when nothing runs") {
		t.Error("settings.html has no auto-update switch with its sentence")
	}
}

// CLR-416: the Web page section of Settings has the language picker
// (decision 2026-12-10-page-language).
func TestSettingsHasTheLanguagePicker(t *testing.T) {
	html, err := fs.ReadFile(static, "settings.html")
	if err != nil {
		t.Fatal(err)
	}
	_, web, _ := strings.Cut(string(html), `data-pane="web"`)
	web, _, _ = strings.Cut(web, "</section>")
	for _, s := range []string{`id="language"`, `<option value="">Automatic: your app language in Cinderline</option>`, `value="fr"`} {
		if !strings.Contains(web, s) {
			t.Errorf("the Web page section of settings.html has no %s", s)
		}
	}
}

// A body the route cannot take is a 400 that changes and reloads nothing.
func TestAPIWriteRefusesABadBody(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	for what, body := range map[string]string{
		"unknown field":    `{"on": true, "off": false}`,
		"too large":        `{"on":` + strings.Repeat(" ", 64<<10) + `true}`, // valid but for its size
		"missing on":       `{}`,
		"empty":            ``, // decodes as {}
		"not JSON":         `on`,
		"two values":       `{"on": true} {"on": true}`,
		"wrong type of on": `{"on": "yes"}`,
	} {
		w := put(t, h, tok, "/api/settings/auto-update", body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || e.Error == "" || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s, want 400 with an error", what, w.Code, w.Body)
		}
	}
	if cfg, err := config.Load(paths.File); err != nil || !cfg.AutoUpdateOn() || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
}

// CLR-528: anything but a whole number where one is expected is a 400 at its
// field, in the page's language, and changes nothing: a limit that was set
// stays. A wrong type of anything else keeps the decoder's words.
func TestAPIWriteRefusesWhatIsNoWholeNumber(t *testing.T) {
	_, tok, paths, _ := configHandler(t, nil)
	five := 80
	if err := manage.SetLimits(paths, "claude", &five, nil); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(paths.File)
	if err != nil {
		t.Fatal(err)
	}
	lang := "en"
	h := Handler(paths.State, port, Handlers{Paths: paths, Reload: func() error { t.Error("reloaded"); return nil },
		Config: func() *config.Config { return &config.Config{WebLanguage: lang} }})
	for _, c := range []struct{ lang, method, path, body, field, want string }{
		{"en", "PUT", "/api/settings/claude-limits", `{"five_hour": "80%", "week": null}`, "five_hour", "five_hour must be a whole number"},
		{"nl", "PUT", "/api/settings/codex-limits", `{"five_hour": null, "week": "8e"}`, "week", "week moet een heel getal zijn"},
		{"de", "PUT", "/api/settings/parallel", `{"value": ""}`, "value", "value muss eine ganze Zahl sein"},
		{"es", "PUT", "/api/settings/transcript-days", `{"value": 1.5}`, "value", "value debe ser un número entero"},
		{"fr", "PUT", "/api/settings/web", `{"port": "x"}`, "port", "port doit être un nombre entier"},
		{"en", "POST", "/api/providers", `{"name": "x", "max_agents": "x"}`, "max_agents", "max_agents must be a whole number"}, // in an embedded struct
	} {
		lang = c.lang
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error, Field string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || e.Error != c.want || e.Field != c.field {
			t.Errorf("%s %s = %d %s, want 400 %q at %s", c.path, c.body, w.Code, w.Body, c.want, c.field)
		}
	}
	lang = "en"
	if w := put(t, h, tok, "/api/settings/auto-update", `{"on": "yes"}`); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "whole number") {
		t.Errorf("a string for a bool = %d %s", w.Code, w.Body)
	}
	if after, err := os.ReadFile(paths.File); err != nil || string(after) != string(before) {
		t.Errorf("config changed, %v:\n%s", err, after)
	}
}

// CLR-528: no field is a number input: for a typo a browser gives such a
// field's value as "", which a limit field sends as "no limit".
func TestNoPageHasANumberInput(t *testing.T) {
	files, err := fs.Glob(static, "*.html")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		if b, err := fs.ReadFile(static, f); err != nil || strings.Contains(string(b), `type="number"`) {
			t.Errorf("%s has a number input; use type=\"text\" inputmode=\"numeric\" (%v)", f, err)
		}
	}
}

// A failed reload is answered as an error, after the write.
func TestAPIWriteReloadFails(t *testing.T) {
	h, tok, paths, _ := configHandler(t, errors.New("the daemon is stopping"))
	w := put(t, h, tok, "/api/settings/host-policy", `{"policy": "strict"}`)
	var e struct{ Error string }
	if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusInternalServerError || !strings.Contains(e.Error, "stopping") {
		t.Errorf("PUT = %d %s, want 500 with the reload's error", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.HostPolicy != config.HostsStrict {
		t.Errorf("config %+v, %v; want it written", cfg, err)
	}
}

// writeError tells a refused value from any other failure.
func TestWriteError(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("save: %w", manage.Refused{Err: errors.New("max_parallel_runs must be 1 to 10")}): http.StatusBadRequest,
		errors.New("disk full"): http.StatusInternalServerError,
	} {
		w := httptest.NewRecorder()
		(&Handlers{}).writeError(w, err)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != want || e.Error == "" {
			t.Errorf("%v: %d %s, want %d", err, w.Code, w.Body, want)
		}
	}
}

// CLR-298: POST adds an extra repository with its token, GET /api/config
// says it has one, and DELETE removes both; each write reloads.
func TestAPIRepos(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	w := send(t, h, "POST", tok, "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/lib", "ref": "v1.0", "token": "`+repoToken+`"}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s, want 204", w.Code, w.Body)
	}
	var got struct {
		Config struct {
			Projects []struct {
				Key               string `json:"key"`
				ExtraRepositories []struct {
					URL      string `json:"url"`
					Ref      string `json:"ref"`
					HasToken *bool  `json:"has_token"`
				} `json:"extra_repositories"`
			} `json:"projects"`
		} `json:"config"`
	}
	getJSON(t, h, tok, "/api/config", &got)
	ps := got.Config.Projects
	if len(ps) != 1 || ps[0].Key != "WEB" || len(ps[0].ExtraRepositories) != 1 {
		t.Fatalf("config projects %+v", ps)
	}
	if r := ps[0].ExtraRepositories[0]; r.URL != "https://git.example.com/o/lib" || r.Ref != "v1.0" || r.HasToken == nil || !*r.HasToken {
		t.Errorf("extra repository %+v, want lib at v1.0 with has_token true", r)
	}

	// Without its token the page sees has_token false.
	cfg, _ := config.Load(paths.File)
	secrets.New(paths.State).Delete(cfg.Projects[0], secrets.ExtraGitToken("https://git.example.com/o/lib"))
	getJSON(t, h, tok, "/api/config", &got)
	if r := got.Config.Projects[0].ExtraRepositories[0]; r.HasToken == nil || *r.HasToken {
		t.Errorf("has_token %v after the token was deleted, want false", r.HasToken)
	}

	if w := send(t, h, "DELETE", tok, "/api/projects/WEB/repos", `{"repo": "lib"}`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s, want 204", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Projects[0].ExtraRepositories) != 0 {
		t.Errorf("config %+v, %v after DELETE", cfg, err)
	}
	if *reloads != 2 {
		t.Errorf("%d reloads, want 2", *reloads)
	}
}

// A refused add or remove is a 400 that changes and reloads nothing, and
// no answer nor log line holds the token.
func TestAPIReposRefuses(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	logged.Reset()
	const wrong = "wrong-token-x"
	for what, c := range map[string]struct{ method, path, body, want string }{
		"no such project":    {"POST", "/api/projects/NOPE/repos", `{"url": "https://git.example.com/o/lib", "token": "` + repoToken + `"}`, "no project NOPE"},
		"own repository":     {"POST", "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/web", "token": "` + repoToken + `"}`, "own repository"},
		"bad ref":            {"POST", "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/lib", "ref": "a..b", "token": "` + repoToken + `"}`, "not a plain branch or tag"},
		"no token":           {"POST", "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/lib"}`, "a git token is needed"},
		"token cannot read":  {"POST", "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/lib", "token": "` + wrong + `"}`, "cannot read"},
		"unknown field":      {"POST", "/api/projects/WEB/repos", `{"url": "https://git.example.com/o/lib", "token": "` + repoToken + `", "x": 1}`, "unknown field"},
		"no such repository": {"DELETE", "/api/projects/WEB/repos", `{"repo": "lib"}`, "no extra repository lib"},
	} {
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
		for _, secret := range []string{repoToken, wrong} {
			if strings.Contains(w.Body.String(), secret) || strings.Contains(logged.String(), secret) {
				t.Errorf("%s: the answer or log holds a token: %s / %s", what, w.Body, &logged)
			}
		}
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Projects[0].ExtraRepositories) != 0 || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
}

// providerKey is the key the provider tests send, which no answer or log may hold.
const providerKey = "sk-the-provider-key"

// configText is GET /api/config as text, which must never hold providerKey.
func configText(t *testing.T, h http.Handler, tok string) string {
	t.Helper()
	w := doTo(t, h, "GET", "/api/config", tok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), providerKey) {
		t.Fatalf("GET /api/config holds the key: %s", w.Body)
	}
	return w.Body.String()
}

// CLR-299: POST adds a provider with its key, GET /api/config says it has
// one, PUT changes it, a PUT that changes nothing does not reload, and
// DELETE, without a body, removes it and its key.
func TestAPIProviders(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	logged.Reset()
	for _, body := range []string{
		`{"name": "lan", "base_url": "http://provider.example:8080/v1", "free": true, "max_agents": 2, "lookahead": 1, "key": "` + providerKey + `"}`,
		`{"name": "nokey", "base_url": "http://other.example/v1", "key": ""}`,
	} {
		if w := send(t, h, "POST", tok, "/api/providers", body); w.Code != http.StatusNoContent || strings.Contains(w.Body.String(), providerKey) {
			t.Fatalf("POST = %d %s, want 204", w.Code, w.Body)
		}
	}
	var got struct {
		Config struct {
			Providers []struct {
				config.Provider
				HasKey *bool `json:"has_key"`
			} `json:"providers"`
		} `json:"config"`
	}
	if err := json.Unmarshal([]byte(configText(t, h, tok)), &got); err != nil {
		t.Fatal(err)
	}
	ps := got.Config.Providers
	want := []config.Provider{{Name: "lan", BaseURL: "http://provider.example:8080/v1", Free: true, MaxAgents: 2, Lookahead: 1}, {Name: "nokey", BaseURL: "http://other.example/v1"}}
	if len(ps) != 2 || !reflect.DeepEqual(ps[0].Provider, want[0]) || !reflect.DeepEqual(ps[1].Provider, want[1]) || ps[0].HasKey == nil || !*ps[0].HasKey || ps[1].HasKey == nil || *ps[1].HasKey {
		t.Fatalf("providers %+v, want %v with has_key true, false", ps, want)
	}

	if w := put(t, h, tok, "/api/providers/lan", `{"free": false, "max_agents": 3}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT = %d %s, want 204", w.Code, w.Body)
	}
	cfg, err := config.Load(paths.File)
	if err != nil || cfg.Providers[0].Free || cfg.Providers[0].MaxAgents != 3 || cfg.Providers[0].Lookahead != 1 {
		t.Fatalf("config %+v, %v after PUT", cfg, err)
	}
	if w := put(t, h, tok, "/api/providers/lan", `{"max_agents": 3}`); w.Code != http.StatusNoContent || *reloads != 3 {
		t.Fatalf("unchanged PUT = %d %s after %d reloads, want 204 and still 3", w.Code, w.Body, *reloads)
	}

	if w := send(t, h, "DELETE", tok, "/api/providers/lan", ""); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s, want 204", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Providers) != 1 || cfg.Providers[0].Name != "nokey" {
		t.Errorf("config %+v, %v after DELETE", cfg, err)
	}
	if _, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.ProviderKey("lan")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("key after DELETE: %v, want none", err)
	}
	if *reloads != 4 {
		t.Errorf("%d reloads, want 4", *reloads)
	}
	if strings.Contains(logged.String(), providerKey) {
		t.Errorf("the log holds the key: %s", &logged)
	}
}

// A refused add, set or remove is a 400 that changes and reloads nothing,
// and no answer nor log line holds the key.
func TestAPIProvidersRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	if w := send(t, h, "POST", tok, "/api/providers", `{"name": "lan", "base_url": "http://provider.example:8080/v1", "max_agents": 1, "lookahead": 1}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s", w.Code, w.Body)
	}
	*reloads = 0
	logged.Reset()
	add := func(name, url, extra string) string {
		return `{"name": "` + name + `", "base_url": "` + url + `", "key": "` + providerKey + `"` + extra + `}`
	}
	for what, c := range map[string]struct{ method, path, body, want string }{
		"bad name":        {"POST", "/api/providers", add("Lan", "http://h:1/v1", ""), "provider name"},
		"key in the URL":  {"POST", "/api/providers", add("x", "http://u:"+providerKey+"@h:1/v1", ""), "base URL"},
		"duplicate":       {"POST", "/api/providers", add("lan", "http://other:1/v1", ""), "already has a provider lan"},
		"web page's port": {"POST", "/api/providers", add("x", "http://localhost:7420/v1", ""), "web page's port"},
		"max_agents":      {"POST", "/api/providers", add("x", "http://h:1/v1", `, "max_agents": 101`), "max_agents"},
		"unknown field":   {"POST", "/api/providers", add("x", "http://h:1/v1", `, "x": 1`), "unknown field"},
		"set nothing":     {"PUT", "/api/providers/lan", `{}`, "nothing to set"},
		"set unknown":     {"PUT", "/api/providers/nope", `{"free": true}`, "no provider nope"},
		"lookahead alone": {"PUT", "/api/providers/lan", `{"max_agents": 0}`, "needs max_agents"},
		"set the key":     {"PUT", "/api/providers/lan", `{"key": "` + providerKey + `"}`, "unknown field"},
		"remove unknown":  {"DELETE", "/api/providers/nope", ``, "no provider nope"},
	} {
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
		if strings.Contains(w.Body.String(), providerKey) || strings.Contains(logged.String(), providerKey) {
			t.Errorf("%s: the answer or log holds the key: %s / %s", what, w.Body, &logged)
		}
	}
	configText(t, h, tok)
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.Providers) != 1 || cfg.Providers[0].Lookahead != 1 || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
	if _, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.ProviderKey("x")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("a refused add stored a key: %v", err)
	}
}

// CLR-441: a provider's servers on the page. POST adds one with its optional
// key, GET /api/config lists them with whether each has a key, PUT sets a
// server's limits (an unchanged PUT does not reload) and its key, DELETE
// removes the key and the server, and no answer or log holds a key.
func TestAPIProviderServers(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	logged.Reset()
	const (
		first  = "http://provider.example:8080/v1"
		second = "http://two.example:9090/v1"
		third  = "http://three.example/v1"
	)
	if w := send(t, h, "POST", tok, "/api/providers", `{"name": "lan", "base_url": "`+first+`", "max_agents": 1, "key": "`+providerKey+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "POST", tok, "/api/providers/lan/servers", `{"base_url": "`+second+`", "max_agents": 2, "lookahead": 1, "key": "`+providerKey+`"}`); w.Code != http.StatusNoContent || strings.Contains(w.Body.String(), providerKey) {
		t.Fatalf("POST server = %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "POST", tok, "/api/providers/lan/servers", `{"base_url": "`+third+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST server = %d %s", w.Code, w.Body)
	}
	var got struct {
		Config struct {
			Providers []struct {
				config.Provider
				HasKey  *bool `json:"has_key"`
				Servers []struct {
					config.Server
					HasKey *bool `json:"has_key"`
				} `json:"servers"`
			} `json:"providers"`
		} `json:"config"`
	}
	if err := json.Unmarshal([]byte(configText(t, h, tok)), &got); err != nil {
		t.Fatal(err)
	}
	ps := got.Config.Providers
	if len(ps) != 1 || ps[0].HasKey == nil || !*ps[0].HasKey || len(ps[0].Servers) != 3 {
		t.Fatalf("providers %+v, want lan with has_key and 3 servers", ps)
	}
	wantServers := []config.Server{{BaseURL: first, MaxAgents: 1}, {BaseURL: second, MaxAgents: 2, Lookahead: 1}, {BaseURL: third}}
	wantKeys := []bool{true, true, false}
	for i, s := range ps[0].Servers {
		if s.Server != wantServers[i] || s.HasKey == nil || *s.HasKey != wantKeys[i] {
			t.Errorf("server %d %+v, want %v with has_key %v", i, s.Server, wantServers[i], wantKeys[i])
		}
	}

	// The limits of a server, and a PUT that changes nothing.
	if w := put(t, h, tok, "/api/providers/lan/servers", `{"url": "`+second+`", "max_agents": 5}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT limits = %d %s", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.Providers[0].More[0].MaxAgents != 5 || cfg.Providers[0].More[0].Lookahead != 1 {
		t.Fatalf("config %+v, %v after PUT", cfg, err)
	}
	at := *reloads
	if w := put(t, h, tok, "/api/providers/lan/servers", `{"url": "`+second+`", "max_agents": 5}`); w.Code != http.StatusNoContent || *reloads != at {
		t.Fatalf("unchanged PUT = %d %s after %d reloads, want 204 and still %d", w.Code, w.Body, *reloads, at)
	}

	// A server's key, by its URL: the first server's is the provider's.
	if w := put(t, h, tok, "/api/providers/lan/servers/key", `{"url": "`+third+`", "value": "`+providerKey+`"}`); w.Code != http.StatusNoContent || strings.Contains(w.Body.String(), providerKey) {
		t.Fatalf("PUT key = %d %s", w.Code, w.Body)
	}
	if v, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.Kind("provider-key:lan@"+third)); err != nil || v != providerKey {
		t.Errorf("key of the third server: %q %v, want it stored", v, err)
	}
	if w := send(t, h, "DELETE", tok, "/api/providers/lan/servers/key", `{"url": "`+third+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE key = %d %s", w.Code, w.Body)
	}
	if _, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.Kind("provider-key:lan@"+third)); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("key after DELETE: %v, want none", err)
	}
	if w := put(t, h, tok, "/api/providers/lan/servers/key", `{"url": "`+first+`", "value": "`+providerKey+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT the first server's key = %d %s", w.Code, w.Body)
	}
	if v, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.ProviderKey("lan")); err != nil || v != providerKey {
		t.Errorf("the provider's key: %q %v, want it stored", v, err)
	}

	// Removing a server removes its key.
	if w := send(t, h, "DELETE", tok, "/api/providers/lan/servers", `{"url": "`+second+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE server = %d %s", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Providers[0].More) != 1 || cfg.Providers[0].More[0].BaseURL != third {
		t.Errorf("config %+v, %v after DELETE", cfg, err)
	}
	if _, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.Kind("provider-key:lan@"+second)); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("key after DELETE: %v, want none", err)
	}
	if *reloads != 8 {
		t.Errorf("%d reloads, want 8", *reloads)
	}
	if strings.Contains(logged.String(), providerKey) {
		t.Errorf("the log holds the key: %s", &logged)
	}
}

// A refused server change is a 400 that changes and reloads nothing, and no
// answer nor log line holds the key (CLR-441).
func TestAPIProviderServersRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	const first = "http://provider.example:8080/v1"
	if w := send(t, h, "POST", tok, "/api/providers", `{"name": "lan", "base_url": "`+first+`", "max_agents": 1, "key": "`+providerKey+`"}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s", w.Code, w.Body)
	}
	*reloads = 0
	logged.Reset()
	add := func(extra string) string {
		return `{"base_url": "http://h:1/v1", "key": "` + providerKey + `"` + extra + `}`
	}
	for what, c := range map[string]struct{ method, path, body, want string }{
		"duplicate":       {"POST", "/api/providers/lan/servers", `{"base_url": "` + first + `", "key": "` + providerKey + `"}`, "twice"},
		"lookahead alone": {"POST", "/api/providers/lan/servers", `{"base_url": "http://h:1/v1", "lookahead": 1}`, "needs max_agents"},
		"web page's port": {"POST", "/api/providers/lan/servers", `{"base_url": "http://localhost:7420/v1"}`, "web page's port"},
		"unknown field":   {"POST", "/api/providers/lan/servers", add(`, "x": 1`), "unknown field"},
		"no provider":     {"POST", "/api/providers/nope/servers", add(""), "no provider nope"},
		"set nothing":     {"PUT", "/api/providers/lan/servers", `{"url": "` + first + `"}`, "nothing to set"},
		"max_agents high": {"PUT", "/api/providers/lan/servers", `{"url": "` + first + `", "max_agents": 101}`, "max_agents"},
		"no server":       {"PUT", "/api/providers/lan/servers", `{"url": "http://nope:1/v1", "max_agents": 1}`, "has no server"},
		"set key nowhere": {"PUT", "/api/providers/lan/servers/key", `{"url": "http://nope:1/v1", "value": "` + providerKey + `"}`, "has no server"},
		"remove nowhere":  {"DELETE", "/api/providers/lan/servers", `{"url": "http://nope:1/v1"}`, "has no server"},
		"remove the last": {"DELETE", "/api/providers/lan/servers", `{"url": "` + first + `"}`, "only server"},
	} {
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
		if strings.Contains(w.Body.String(), providerKey) || strings.Contains(logged.String(), providerKey) {
			t.Errorf("%s: the answer or log holds the key: %s / %s", what, w.Body, &logged)
		}
	}
	configText(t, h, tok)
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.Providers) != 1 || len(cfg.Providers[0].More) != 0 || cfg.Providers[0].MaxAgents != 1 || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
	if _, _, err := secrets.New(paths.State).Get(secrets.Runner, secrets.Kind("provider-key:lan@http://h:1/v1")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("a refused add stored a key: %v", err)
	}
}

// keysInstance is a Cinderline instance that takes only runnerToken, as
// project WEB's, and the config.json of configHandler moved to it, with
// provider lan; its refusal echoes the token it got, as a careless app could.
func keysInstance(t *testing.T, paths config.Paths) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok != runnerToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"bad token ` + tok + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"poll_after":30,"project":{"key":"WEB","name":"Web","repository_url":"https://git.example.com/o/web","forge":"forgejo","base_branch":"main","environment":"default"}}`))
	}))
	t.Cleanup(srv.Close)
	cfg, err := config.Load(paths.File)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Projects[0].URL = srv.URL
	cfg.Providers = []config.Provider{{Name: "lan", BaseURL: "http://provider.example:8080/v1"}}
	if err := cfg.Save(paths.File); err != nil {
		t.Fatal(err)
	}
}

const runnerToken = "the-good-runner-token"

// keyList is GET /api/projects/WEB/keys as kind: set.
func keyList(t *testing.T, h http.Handler, tok string) map[string]bool {
	t.Helper()
	var ks []struct {
		Kind string `json:"kind"`
		Set  *bool  `json:"set"`
	}
	getJSON(t, h, tok, "/api/projects/WEB/keys", &ks)
	m := map[string]bool{}
	for _, k := range ks {
		if k.Set == nil {
			t.Fatalf("key %s has no set", k.Kind)
		}
		m[k.Kind] = *k.Set
	}
	return m
}

// CLR-300: PUT sets each key of a project and a provider's, GET lists
// which are set, DELETE deletes them; each write reloads. No answer and
// no log line holds a value.
func TestAPIKeys(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	keysInstance(t, paths)
	logged.Reset()
	var answers strings.Builder
	do := func(method, path, body string, want int) {
		t.Helper()
		w := send(t, h, method, tok, path, body)
		answers.WriteString(w.Body.String())
		if w.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, want)
		}
	}
	values := map[string]string{"runner-token": runnerToken}
	for _, n := range []string{"git-token", "claude", "opencode", "codex", "gemini", "vibe"} {
		values[n] = "secret-value-of-" + n
	}
	for n, v := range values {
		do("PUT", "/api/projects/WEB/keys/"+n, `{"value": "`+v+`"}`, http.StatusNoContent)
	}
	do("PUT", "/api/providers/lan/key", `{"value": "`+providerKey+`"}`, http.StatusNoContent)

	p, err := manage.FindProject(paths, "WEB")
	if err != nil {
		t.Fatal(err)
	}
	sec := secrets.New(paths.State)
	for n, v := range values {
		k := secrets.Kind(n)
		if c, ok := secrets.ClientKeys[n]; ok {
			k = c
		}
		if got, _, err := sec.Get(p, k); err != nil || got != v {
			t.Errorf("%s = %q, %v; want it stored", n, got, err)
		}
	}
	if got, _, err := sec.Get(secrets.Runner, secrets.ProviderKey("lan")); err != nil || got != providerKey {
		t.Errorf("lan's key = %q, %v", got, err)
	}
	got := keyList(t, h, tok)
	answers.WriteString(configText(t, h, tok))
	for n := range values {
		if !got[n] {
			t.Errorf("list %v: %s not set", got, n)
		}
	}
	if len(got) != len(values) {
		t.Errorf("list %v, want the %d kinds", got, len(values))
	}

	for n := range values {
		do("DELETE", "/api/projects/WEB/keys/"+n, "", http.StatusNoContent)
	}
	do("DELETE", "/api/providers/lan/key", "", http.StatusNoContent)
	for n, set := range keyList(t, h, tok) {
		if set {
			t.Errorf("%s still set after DELETE", n)
		}
	}
	if _, _, err := sec.Get(secrets.Runner, secrets.ProviderKey("lan")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("lan's key after DELETE: %v", err)
	}
	if want := 2 * (len(values) + 1); *reloads != want {
		t.Errorf("%d reloads, want %d", *reloads, want)
	}
	for _, v := range append(slices.Collect(maps.Values(values)), providerKey) {
		if strings.Contains(answers.String(), v) || strings.Contains(logged.String(), v) {
			t.Errorf("an answer or the log holds %q:\n%s\n%s", v, &answers, &logged)
		}
	}
}

// A refused write is a 400 that stores and reloads nothing, and neither
// its answer nor the log holds the value.
func TestAPIKeysRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	keysInstance(t, paths)
	logged.Reset()
	const v = "a-secret-value"
	body := `{"value": "` + v + `"}`
	for what, c := range map[string]struct{ method, path, body, want string }{
		"empty value":           {"PUT", "/api/projects/WEB/keys/claude", `{"value": ""}`, "empty value"},
		"no value":              {"PUT", "/api/projects/WEB/keys/claude", `{}`, "empty value"},
		"no body":               {"PUT", "/api/projects/WEB/keys/claude", ``, "empty value"},
		"unknown field":         {"PUT", "/api/projects/WEB/keys/claude", `{"value": "` + v + `", "x": 1}`, "unknown field"},
		"unknown kind":          {"PUT", "/api/projects/WEB/keys/aider", body, "unknown key"},
		"extra repo's token":    {"PUT", "/api/projects/WEB/keys/git-token:x", body, "unknown key"},
		"provider via project":  {"PUT", "/api/projects/WEB/keys/provider:lan", body, "belongs to no project"},
		"unknown project":       {"PUT", "/api/projects/NOPE/keys/claude", body, "no project NOPE"},
		"rejected runner token": {"PUT", "/api/projects/WEB/keys/runner-token", body, "rejected this runner token"},
		"unknown provider":      {"PUT", "/api/providers/nope/key", body, "no provider nope"},
		"empty provider key":    {"PUT", "/api/providers/lan/key", `{"value": ""}`, "empty value"},
		"delete unknown kind":   {"DELETE", "/api/projects/WEB/keys/aider", ``, "unknown key"},
		"delete unknown proj":   {"DELETE", "/api/projects/NOPE/keys/claude", ``, "no project NOPE"},
		"delete unknown prov":   {"DELETE", "/api/providers/nope/key", ``, "no provider nope"},
		"list unknown project":  {"GET", "/api/projects/NOPE/keys", ``, "no project NOPE"},
	} {
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
		if strings.Contains(w.Body.String(), v) || strings.Contains(logged.String(), v) {
			t.Errorf("%s: the answer or log holds the value: %s / %s", what, w.Body, &logged)
		}
	}
	for n, set := range keyList(t, h, tok) {
		if set {
			t.Errorf("%s set by a refused write", n)
		}
	}
	if *reloads != 0 {
		t.Errorf("%d reloads, want 0", *reloads)
	}
}

// CLR-331: the runner's model keys: PUT sets a client's, GET lists the
// four, DELETE deletes one; each write reloads. No answer and no log line
// holds a value, and the project's keys stay apart.
func TestAPIRunnerKeys(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	logged.Reset()
	var answers strings.Builder
	do := func(method, path, body string, want int) {
		t.Helper()
		w := send(t, h, method, tok, path, body)
		answers.WriteString(w.Body.String())
		if w.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, want)
		}
	}
	list := func() map[string]bool {
		t.Helper()
		var ks []struct {
			Kind string `json:"kind"`
			Set  *bool  `json:"set"`
		}
		getJSON(t, h, tok, "/api/keys", &ks)
		m := map[string]bool{}
		for _, k := range ks {
			if k.Set == nil {
				t.Fatalf("key %s has no set", k.Kind)
			}
			m[k.Kind] = *k.Set
		}
		return m
	}
	clients := slices.Sorted(maps.Keys(secrets.ClientKeys))
	if got := slices.Sorted(maps.Keys(list())); !slices.Equal(got, clients) {
		t.Fatalf("list %v, want the clients %v", got, clients)
	}
	for _, c := range clients {
		do("PUT", "/api/keys/"+c, `{"value": "runner-secret-of-`+c+`"}`, http.StatusNoContent)
	}
	sec := secrets.New(paths.State)
	p, err := manage.FindProject(paths, "WEB")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if got, _, err := sec.Get(secrets.Runner, secrets.ClientKeys[c]); err != nil || got != "runner-secret-of-"+c {
			t.Errorf("runner's %s = %q, %v; want it stored", c, got, err)
		}
		if _, _, err := sec.Get(p, secrets.ClientKeys[c]); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("project WEB got the runner's %s: %v", c, err)
		}
	}
	for c, set := range list() {
		if !set {
			t.Errorf("%s not set after PUT", c)
		}
	}
	for c, set := range keyList(t, h, tok) {
		if set {
			t.Errorf("project WEB's %s set by the runner's key", c)
		}
	}
	answers.WriteString(configText(t, h, tok))

	do("DELETE", "/api/keys/claude", "", http.StatusNoContent)
	do("DELETE", "/api/keys/claude", "", http.StatusNoContent) // one not stored is no error
	for c, set := range list() {
		if set == (c == "claude") {
			t.Errorf("after DELETE claude: %s set %v", c, set)
		}
	}
	if want := len(clients) + 2; *reloads != want {
		t.Errorf("%d reloads, want %d", *reloads, want)
	}
	for _, c := range clients {
		if v := "runner-secret-of-" + c; strings.Contains(answers.String(), v) || strings.Contains(logged.String(), v) {
			t.Errorf("an answer or the log holds %q:\n%s\n%s", v, &answers, &logged)
		}
	}
}

// A refused write of a runner key is a 400 that stores and reloads
// nothing, and neither its answer nor the log holds the value; a request
// without the page's cookie, or a write without its origin, is refused
// before it.
func TestAPIRunnerKeysRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	keysInstance(t, paths)
	logged.Reset()
	const v = "a-secret-value"
	body := `{"value": "` + v + `"}`
	for what, c := range map[string]struct{ method, path, body, want string }{
		"empty value":    {"PUT", "/api/keys/claude", `{"value": ""}`, "empty value"},
		"no body":        {"PUT", "/api/keys/claude", ``, "empty value"},
		"unknown field":  {"PUT", "/api/keys/claude", `{"value": "` + v + `", "x": 1}`, "unknown field"},
		"unknown client": {"PUT", "/api/keys/aider", body, "unknown client"},
		"runner token":   {"PUT", "/api/keys/runner-token", body, "unknown client"},
		"git token":      {"PUT", "/api/keys/git-token", body, "unknown client"},
		"provider":       {"PUT", "/api/keys/provider:lan", body, "unknown client"},
		"delete unknown": {"DELETE", "/api/keys/aider", ``, "unknown client"},
		"delete prov":    {"DELETE", "/api/keys/provider:lan", ``, "unknown client"},
	} {
		w := send(t, h, c.method, tok, c.path, c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
		if strings.Contains(w.Body.String(), v) || strings.Contains(logged.String(), v) {
			t.Errorf("%s: the answer or log holds the value: %s / %s", what, w.Body, &logged)
		}
	}

	r := httptest.NewRequest("GET", "/api/keys", nil)
	r.Host = "127.0.0.1:7420"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET without the cookie: %d, want 401", w.Code)
	}
	for _, origin := range []string{"", "http://evil.example"} {
		r := httptest.NewRequest("PUT", "/api/keys/claude", strings.NewReader(body))
		r.Host = "127.0.0.1:7420"
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("PUT with Origin %q: %d, want 403", origin, w.Code)
		}
	}

	sec := secrets.New(paths.State)
	for c, k := range secrets.ClientKeys {
		if _, _, err := sec.Get(secrets.Runner, k); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("runner's %s stored by a refused write: %v", c, err)
		}
	}
	if _, _, err := sec.Get(secrets.Runner, secrets.ProviderKey("lan")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("lan's key stored through /api/keys: %v", err)
	}
	if *reloads != 0 {
		t.Errorf("%d reloads, want 0", *reloads)
	}
}

// addInstance is a Cinderline instance that takes only runnerToken, as
// project NEW's; its refusal echoes the token it got, as a careless app could.
func addInstance(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok == "a-runner-token-in-use" {
			w.WriteHeader(http.StatusLocked) // CLR-375: a runner that is online uses it
			return
		} else if tok != runnerToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"bad token ` + tok + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"poll_after":30,"project":{"key":"NEW","name":"New","repository_url":"https://git.example.com/o/new","forge":"forgejo","base_branch":"main","environment":"default"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// CLR-301: POST /api/projects adds a project as `add` does and reloads; a
// refused one is a 400 with add's text that adds and reloads nothing. No
// answer and no log line holds a token.
func TestAPIAddProject(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	u := addInstance(t)
	logged.Reset()
	var answers strings.Builder
	const gitToken = "the-git-token-of-new"
	const repo = "https://code.example.org/team/new"
	body := func(url, runner, repo, git string) string {
		b, _ := json.Marshal(map[string]string{"url": url, "runner_token": runner, "repository": repo, "forge": "gitlab", "git_token": git})
		return string(b)
	}
	notAnInstance := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(notAnInstance.Close)
	// CLR-337: each refusal names the field it belongs to, for the page to
	// show it there; "" is one of the whole form.
	for what, c := range map[string]struct{ body, want, field string }{
		"plain http":      {body("http://cinderline.example.com", runnerToken, repo, gitToken), "must be an absolute https URL", "url"},
		"not an instance": {body(notAnInstance.URL, runnerToken, repo, gitToken), "could not be reached as a", "url"},
		"no runner token": {body(u, "", repo, gitToken), "a runner token is needed", "runner_token"},
		"wrong token":     {body(u, "a-wrong-runner-token", repo, gitToken), "the instance rejected this runner token", "runner_token"},
		"token in use":    {body(u, "a-runner-token-in-use", repo, gitToken), manage.ErrTokenInUse.Error(), "runner_token"},
		// CLR-392: no repository is taken from the instance.
		"no repository": {body(u, runnerToken, "", gitToken), "a repository is needed", "repository"},
		"bad forge":     {strings.Replace(body(u, runnerToken, repo, gitToken), `"gitlab"`, `"gitea"`, 1), `forge "gitea" must be`, "forge"},
		"no git token":  {body(u, runnerToken, repo, ""), "a git token is needed", "git_token"},
		"unknown field": {`{"url": "` + u + `", "runner_token": "` + runnerToken + `", "key": "NEW"}`, "unknown field", ""},
	} {
		w := send(t, h, "POST", tok, "/api/projects", c.body)
		answers.WriteString(w.Body.String())
		var e struct{ Error, Field string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) || e.Field != c.field {
			t.Errorf("%s: %d %s, want 400 containing %q at field %q", what, w.Code, w.Body, c.want, c.field)
		}
	}
	load := func() []config.Project {
		t.Helper()
		cfg, err := config.Load(paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Projects
	}
	if *reloads != 0 || len(load()) != 1 {
		t.Fatalf("a refused add reloaded %d times or changed the config", *reloads)
	}

	w := send(t, h, "POST", tok, "/api/projects", body(u, runnerToken, repo, gitToken))
	answers.WriteString(w.Body.String())
	if w.Code != http.StatusNoContent || *reloads != 1 {
		t.Fatalf("add = %d %s, %d reloads; want 204 and 1", w.Code, w.Body, *reloads)
	}
	ps := load()
	if len(ps) != 2 || ps[1].Key != "NEW" || ps[1].URL != u || ps[1].Repository != repo || ps[1].Forge != "gitlab" {
		t.Fatalf("projects %+v", ps)
	}
	sec := secrets.New(paths.State)
	for k, want := range map[secrets.Kind]string{secrets.RunnerToken: runnerToken, secrets.GitToken: gitToken} {
		if got, _, err := sec.Get(ps[1], k); err != nil || got != want {
			t.Errorf("%s = %q, %v; want it stored", k, got, err)
		}
	}

	w = send(t, h, "POST", tok, "/api/projects", body(u, runnerToken, repo, gitToken))
	answers.WriteString(w.Body.String())
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "NEW at "+u+" is already added") || *reloads != 1 {
		t.Errorf("duplicate = %d %s, %d reloads; want 400 already added", w.Code, w.Body, *reloads)
	}
	answers.WriteString(configText(t, h, tok))
	for _, v := range []string{runnerToken, gitToken, "a-wrong-runner-token"} {
		if strings.Contains(answers.String(), v) || strings.Contains(logged.String(), v) {
			t.Errorf("an answer or the log holds %q:\n%s\n%s", v, &answers, &logged)
		}
	}
}

// CLR-478: POST /api/projects adds a project without a repository, with
// only its runner token, and GET /api/config shows it as having none; with
// a repository field as well, it is refused at that field.
func TestAPIAddProjectWithoutRepository(t *testing.T) {
	h, tok, paths, _ := configHandler(t, nil)
	u := addInstance(t)
	w := send(t, h, "POST", tok, "/api/projects", `{"url":"`+u+`","runner_token":"`+runnerToken+`","no_repository":true,"git_token":"x"}`)
	var e struct{ Error, Field string }
	if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || e.Field != "git_token" {
		t.Errorf("with a git token: %d %s, want 400 at git_token", w.Code, w.Body)
	}
	if w := send(t, h, "POST", tok, "/api/projects", `{"url":"`+u+`","runner_token":"`+runnerToken+`","no_repository":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.Projects) != 2 || !cfg.Projects[1].NoRepository || cfg.Projects[1].Repository != "" {
		t.Fatalf("projects %+v, %v", cfg.Projects, err)
	}
	var got struct {
		Config struct{ Projects []map[string]any }
	}
	if err := json.Unmarshal([]byte(configText(t, h, tok)), &got); err != nil || got.Config.Projects[1]["no_repository"] != true {
		t.Errorf("GET /api/config: %+v, %v; want no_repository true", got, err)
	}
}

// CLR-295: POST /api/hosts adds an allow_hosts entry, runner-wide for an
// empty project, and DELETE removes it; each reloads.
func TestAPIHosts(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	for _, c := range []struct{ method, body string }{
		{"POST", `{"project": "", "host": "PyPI.org:443"}`},
		{"POST", `{"project": "WEB", "host": "files.example.com:443"}`},
		{"POST", `{"project": "WEB", "host": "mirror.example.com:443"}`},
		{"DELETE", `{"project": "WEB", "host": "files.example.com:443"}`},
	} {
		if w := send(t, h, c.method, tok, "/api/hosts", c.body); w.Code != http.StatusNoContent {
			t.Fatalf("%s %s = %d %s, want 204", c.method, c.body, w.Code, w.Body)
		}
	}
	cfg, err := config.Load(paths.File)
	if err != nil || !slices.Equal(cfg.AllowHosts, []string{"pypi.org:443"}) || !slices.Equal(cfg.Projects[0].AllowHosts, []string{"mirror.example.com:443"}) {
		t.Errorf("config %+v, %v", cfg, err)
	}
	if *reloads != 4 {
		t.Errorf("%d reloads, want 4", *reloads)
	}
}

// A refused host or project is a 400 with the command's text that changes
// and reloads nothing.
func TestAPIHostsRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	if w := send(t, h, "POST", tok, "/api/hosts", `{"project": "WEB", "host": "pypi.org:443"}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s", w.Code, w.Body)
	}
	*reloads = 0
	for what, c := range map[string]struct{ method, body, want string }{
		"wildcard":        {"POST", `{"project": "WEB", "host": "*.example.com:443"}`, "must be host:port, without wildcards"},
		"runner's own":    {"POST", `{"project": "", "host": "localhost:11434"}`, "is the runner's own machine"},
		"duplicate":       {"POST", `{"project": "WEB", "host": "PyPI.org:443"}`, "project WEB already allows pypi.org:443"},
		"unknown project": {"POST", `{"project": "NOPE", "host": "x.example.com:443"}`, "no project NOPE"},
		"remove missing":  {"DELETE", `{"project": "WEB", "host": "x.example.com:443"}`, "project WEB has no allow_hosts entry x.example.com:443; its entries: pypi.org:443"},
		"remove unknown":  {"DELETE", `{"project": "NOPE", "host": "pypi.org:443"}`, "no project NOPE"},
		"unknown field":   {"POST", `{"project": "WEB", "host": "x.example.com:443", "url": "https://a.example.com"}`, "unknown field"},
	} {
		w := send(t, h, c.method, tok, "/api/hosts", c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
	}
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.AllowHosts) != 0 || !slices.Equal(cfg.Projects[0].AllowHosts, []string{"pypi.org:443"}) || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
}

// CLR-296: POST /api/skills adds an allow_skills entry, runner-wide for an
// empty project, and DELETE removes it; each reloads.
func TestAPISkills(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	for _, c := range []struct{ method, body string }{
		{"POST", `{"project": "", "name": "pony", "url": "https://github.com/o/pony"}`},
		{"POST", `{"project": "WEB", "name": "imp", "url": "https://github.com/o/imp"}`},
		{"POST", `{"project": "WEB", "name": "pony", "url": "https://github.com/o/pony"}`},
		{"POST", `{"project": "WEB", "name": "imp", "url": "https://github.com/fork/imp"}`},
		{"DELETE", `{"project": "WEB", "name": "pony"}`},
	} {
		if w := send(t, h, c.method, tok, "/api/skills", c.body); w.Code != http.StatusNoContent {
			t.Fatalf("%s %s = %d %s, want 204", c.method, c.body, w.Code, w.Body)
		}
	}
	cfg, err := config.Load(paths.File)
	if err != nil || !slices.Equal(cfg.AllowSkills, []config.AllowedSkill{{Name: "pony", URL: "https://github.com/o/pony"}}) ||
		!slices.Equal(cfg.Projects[0].AllowSkills, []config.AllowedSkill{{Name: "imp", URL: "https://github.com/fork/imp"}}) {
		t.Errorf("config %+v, %v", cfg, err)
	}
	if *reloads != 5 {
		t.Errorf("%d reloads, want 5", *reloads)
	}
}

// A refused skill package or project is a 400 with the command's text that
// changes and reloads nothing.
func TestAPISkillsRefuse(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	if w := send(t, h, "POST", tok, "/api/skills", `{"project": "WEB", "name": "pony", "url": "https://github.com/o/pony"}`); w.Code != http.StatusNoContent {
		t.Fatalf("POST = %d %s", w.Code, w.Body)
	}
	*reloads = 0
	for what, c := range map[string]struct{ method, body, want string }{
		"bad name":        {"POST", `{"project": "WEB", "name": "Pony", "url": "https://github.com/o/p"}`, `"Pony" is not a skill package's name`},
		"bad URL":         {"POST", `{"project": "", "name": "p", "url": "http://github.com/o/p"}`, "skill package p: a skill package's URL must be https://host/path"},
		"duplicate":       {"POST", `{"project": "WEB", "name": "pony", "url": "https://github.com/o/pony"}`, "the allow_skills of WEB already allows pony from https://github.com/o/pony"},
		"unknown project": {"POST", `{"project": "NOPE", "name": "p", "url": "https://github.com/o/p"}`, "no project NOPE"},
		"remove missing":  {"DELETE", `{"project": "WEB", "name": "nope"}`, "the allow_skills of WEB has no entry nope; its entries: pony"},
		"remove unknown":  {"DELETE", `{"project": "NOPE", "name": "pony"}`, "no project NOPE"},
		"url on remove":   {"DELETE", `{"project": "WEB", "name": "pony", "url": "https://github.com/o/pony"}`, "unknown field"},
	} {
		w := send(t, h, c.method, tok, "/api/skills", c.body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %s, want 400 containing %q", what, w.Code, w.Body, c.want)
		}
	}
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.AllowSkills) != 0 || len(cfg.Projects[0].AllowSkills) != 1 || *reloads != 0 {
		t.Errorf("config %+v, %v, %d reloads; want it unchanged", cfg, err, *reloads)
	}
}

// CLR-297: the transcript_max_size route sets the value, clears it with "",
// and refuses one under the minimum without a reload.
func TestAPITranscriptMaxSize(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	if w := put(t, h, tok, "/api/settings/transcript-max-size", `{"value": "2g"}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT 2g = %d %s, want 204", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.TranscriptMaxSize != "2g" {
		t.Errorf("config %+v, %v; want 2g", cfg, err)
	}
	if w := put(t, h, tok, "/api/settings/transcript-max-size", `{"value": "50m"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "100m") {
		t.Errorf("PUT 50m = %d %s, want 400 naming the minimum", w.Code, w.Body)
	}
	if w := put(t, h, tok, "/api/settings/transcript-max-size", `{"value": ""}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT \"\" = %d %s, want 204", w.Code, w.Body)
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.TranscriptMaxSize != "" || *reloads != 2 {
		t.Errorf("config %+v, %v, %d reloads; want it cleared after 2", cfg, err, *reloads)
	}
}

// CLR-297: the web route answers the page's new place in full even when
// the reload closes the connection it came on, as moving the page does.
func TestAPIWebMovesThePage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // a free port: the route refuses a taken one
	if err != nil {
		t.Fatal(err)
	}
	addr, free := ln.Addr().String(), ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	dir := t.TempDir()
	paths := config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: dir}
	var srv *httptest.Server
	reloads := 0
	// The handler reloads after its answer is out, and CloseClientConnections
	// closes every connection: the next PUT waits for it, or its own
	// connection may be the one closed (EOF, CLR-320).
	reloaded := make(chan struct{}, 2)
	srv = httptest.NewServer(Handler(dir, port, Handlers{Paths: paths, Reload: func() error {
		reloads++
		srv.CloseClientConnections() // what serveWeb's Close does to the page's connections
		reloaded <- struct{}{}
		return nil
	}}))
	t.Cleanup(srv.Close)
	tok := token(t, dir)
	putWeb := func(body string) (int, string) {
		req, _ := http.NewRequest("PUT", srv.URL+"/api/settings/web", strings.NewReader(body))
		req.Host = "127.0.0.1:7420"
		req.Header.Set("Origin", "http://127.0.0.1:7420")
		req.AddCookie(&http.Cookie{Name: name.Name, Value: tok})
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("PUT %s: %v", body, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("PUT %s: body %q, %v", body, b, err)
		}
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if code, body := putWeb(fmt.Sprintf(`{"on": true, "port": %d}`, free)); code != http.StatusOK || body != `{"web_addr":"`+addr+`","web_on":true}` {
		t.Errorf("PUT on a free port = %d %s", code, body)
	}
	<-reloaded
	if code, body := putWeb(`{"on": false}`); code != http.StatusOK || body != `{"web_addr":"`+addr+`","web_on":false}` {
		t.Errorf("PUT off = %d %s", code, body)
	}
	<-reloaded
	if code, body := putWeb(`{"port": 80}`); code != http.StatusBadRequest || !strings.Contains(body, "1024 to 65535") {
		t.Errorf("PUT port 80 = %d %s, want 400 with the range", code, body)
	}
	if cfg, err := config.Load(paths.File); err != nil || cfg.Web != "off" || cfg.WebPort != free || reloads != 2 {
		t.Errorf("config %+v, %v, %d reloads; want off at %d after 2", cfg, err, reloads, free)
	}
}

// CLR-297: the project settings' routes set a good value, a project's own
// or runner-wide, and refuse a bad one, or an unknown project, without a
// reload.
func TestAPIProjectSettings(t *testing.T) {
	h, tok, paths, reloads := configHandler(t, nil)
	for _, tc := range []struct {
		path, good, bad, refusal string
		check                    func(*config.Config) bool
	}{
		// CLR-392: one of config.ForgeKinds, "" clears.
		{"/api/settings/forge", `{"project": "WEB", "value": "gitlab"}`, `{"project": "WEB", "value": "gitea"}`, "must be github, gitlab",
			func(c *config.Config) bool { return c.Projects[0].Forge == "gitlab" }},
		{"/api/settings/forge", `{"project": "WEB", "value": ""}`, `{"project": "", "value": "github"}`, "project",
			func(c *config.Config) bool { return c.Projects[0].Forge == "" }},
		{"/api/settings/memory", `{"project": "WEB", "url": "https://a.example.com", "value": "8G"}`, `{"project": "WEB", "value": "100m"}`, "256m",
			func(c *config.Config) bool { return c.Projects[0].Memory == "8g" }},
		{"/api/settings/memory", `{"project": "WEB", "value": ""}`, `{"project": "", "value": "8g"}`, "project",
			func(c *config.Config) bool { return c.Projects[0].Memory == "" }},
		{"/api/settings/parallel", `{"project": "WEB", "workspace": "default", "value": 5}`, `{"project": "WEB", "value": 11}`, "1 to 10",
			func(c *config.Config) bool { return c.Projects[0].MaxParallelRuns == 5 && c.MaxParallelRuns == 3 }},
		{"/api/settings/parallel", `{"project": "", "value": 0}`, `{"project": "NOPE", "value": 2}`, "no project NOPE",
			func(c *config.Config) bool { return c.MaxParallelRuns == 0 && c.Projects[0].MaxParallelRuns == 5 }},
		{"/api/settings/transcript-days", `{"project": "WEB", "value": 0}`, `{"project": "WEB", "value": 366}`, "0 to 365",
			func(c *config.Config) bool { return c.TranscriptDaysFor(c.Projects[0]) == 0 && c.TranscriptDays == nil }},
		{"/api/settings/transcript-days", `{"project": "", "value": 30}`, `{"project": "", "url": "https://a.example.com", "value": 30}`, "need a project",
			func(c *config.Config) bool { return *c.TranscriptDays == 30 }},
		{"/api/settings/transcript-days", `{"project": "WEB", "value": null}`, `{"project": "WEB", "value": "7"}`, "",
			func(c *config.Config) bool {
				return c.Projects[0].TranscriptDays == nil && c.TranscriptDaysFor(c.Projects[0]) == 30
			}},
		// CLR-362: 1 to 100 each, null clears; the refusal names its field.
		{"/api/settings/claude-limits", `{"five_hour": 80, "week": 100}`, `{"five_hour": 80, "week": 0}`, `"field":"week"`,
			func(c *config.Config) bool { return c.ClaudeFiveHourLimit == 80 && c.ClaudeWeekLimit == 100 }},
		{"/api/settings/claude-limits", `{"five_hour": null, "week": 1}`, `{"five_hour": 101, "week": null}`, "1 to 100",
			func(c *config.Config) bool { return c.ClaudeFiveHourLimit == 0 && c.ClaudeWeekLimit == 1 }},
		// Decision 2026-12-08-codex-usage-limits: Codex's own pair.
		{"/api/settings/codex-limits", `{"five_hour": 70, "week": null}`, `{"five_hour": null, "week": 101}`, "codex_week_limit",
			func(c *config.Config) bool {
				return c.CodexFiveHourLimit == 70 && c.CodexWeekLimit == 0 && c.ClaudeWeekLimit == 1
			}},
	} {
		if w := put(t, h, tok, tc.path, tc.good); w.Code != http.StatusNoContent {
			t.Fatalf("PUT %s %s = %d %s, want 204", tc.path, tc.good, w.Code, w.Body)
		}
		before := *reloads
		if w := put(t, h, tok, tc.path, tc.bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.refusal) || *reloads != before {
			t.Errorf("PUT %s %s = %d %s, want 400 with %q and no reload", tc.path, tc.bad, w.Code, w.Body, tc.refusal)
		}
		if cfg, err := config.Load(paths.File); err != nil || !tc.check(cfg) {
			t.Errorf("after PUT %s %s: config %+v, %v", tc.path, tc.good, cfg, err)
		}
	}
	if *reloads != 12 {
		t.Errorf("%d reloads, want 12", *reloads)
	}
}

// projectHandler is configHandler for remove and rename: project WEB at
// instance u has both tokens and a session note, the daemon's status says
// WEB's loop drains while draining is set, and docker records its calls.
// Each of more changes the handlers.
func projectHandler(t *testing.T, u string, draining *atomic.Bool, more ...func(*Handlers)) (h http.Handler, tok string, paths config.Paths, reloads *int, d *recorder) {
	t.Helper()
	dir := t.TempDir()
	paths = config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: dir}
	web := config.Project{LocalID: "WEB", Workspace: "default", URL: u, Key: "WEB", Repository: "https://git.example.com/o/web"}
	if err := (&config.Config{Projects: []config.Project{web}}).Save(paths.File); err != nil {
		t.Fatal(err)
	}
	keyring.MockInit() // no test of this package may use t.Parallel
	sec := secrets.New(dir)
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, err := sec.Set(web, k, runnerToken); err != nil {
			t.Fatal(err)
		}
	}
	note := filepath.Join(run.PausedDir(dir, web), "WEB-1.json")
	if err := os.MkdirAll(filepath.Dir(note), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte(`{"origin":"kept"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reloads, d = new(int), &recorder{}
	status := func() localapi.Status {
		if draining.Load() {
			return localapi.Status{Projects: []localapi.ProjectStatus{{Project: "WEB", Draining: true}}}
		}
		return localapi.Status{}
	}
	whenEnded := func(id string, do func()) {
		if id != "WEB" {
			t.Errorf("waits for the loop of %q, want WEB", id)
		}
		go func() {
			for draining.Load() {
				time.Sleep(time.Millisecond)
			}
			do()
		}()
	}
	hs := Handlers{Paths: paths, Reload: func() error { *reloads++; return nil }, Status: status, WhenEnded: whenEnded,
		Secrets: sec, Exec: d.exec, Log: slog.New(slog.NewTextHandler(d, nil)), Version: "test", Instance: instanceID}
	for _, f := range more {
		f(&hs)
	}
	h = Handler(dir, port, hs)
	return h, token(t, dir), paths, reloads, d
}

// instanceID is the runner instance id of projectHandler's daemon.
const instanceID = "k3J9x0Qa2LmZ"

// recorder is a docker that records its calls and lists one volume, and the
// daemon's log.
type recorder struct {
	mu    sync.Mutex
	calls []string
	log   bytes.Buffer
}

func (d *recorder) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.log.Write(b)
}

func (d *recorder) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, strings.Join(argv, " "))
	if slices.Contains(argv, "volume") && slices.Contains(argv, "ls") {
		return "cinderline-WEB-repo\n", nil
	}
	return "", nil
}

// dropped waits for the last log line of dropWhenEnded's goroutine, so nothing
// deletes WEB's secrets at u any more, checks that its session notes are gone,
// and answers docker's calls.
func dropped(t *testing.T, paths config.Paths, u string, d *recorder) []string {
	t.Helper()
	ended := func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return strings.Contains(d.log.String(), "removed the project's stored secrets")
	}
	for deadline := time.Now().Add(5 * time.Second); !ended(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the removal of WEB's secrets, volumes and notes did not end")
		}
	}
	notes := run.PausedDir(paths.State, config.Project{LocalID: "WEB", URL: u, Workspace: "default", Key: "WEB"})
	if _, err := os.Stat(notes); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("WEB's session notes: %v, want them removed", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// confirmRefused checks that each body without the key typed is a 400
// that changes and reloads nothing.
func confirmRefused(t *testing.T, h http.Handler, tok, method, path string, paths config.Paths, reloads *int, bodies ...string) {
	t.Helper()
	for _, body := range bodies {
		w := send(t, h, method, tok, path, body)
		var e struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusBadRequest || e.Error != "type the project's key to confirm" {
			t.Errorf("%s %s %s = %d %s, want 400 type the project's key", method, path, body, w.Code, w.Body)
		}
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Projects) != 1 || cfg.Projects[0].Key != "WEB" || *reloads != 0 {
		t.Fatalf("a refused confirmation changed the config or reloaded: %+v, %v, %d reloads", cfg, err, *reloads)
	}
}

// CLR-302: DELETE /api/projects/{key} removes the project only with its key
// typed, and reloads; its secrets (CLR-522), session notes and Docker volumes
// go once its loop has ended (Willem: the request does not wait).
func TestAPIRemoveProject(t *testing.T) {
	var draining atomic.Bool
	h, tok, paths, reloads, d := projectHandler(t, "https://a.example.com", &draining)
	confirmRefused(t, h, tok, "DELETE", "/api/projects/WEB", paths, reloads, `{"confirm": "web"}`, `{"confirm": "WEB "}`, `{}`, ``)
	if w := send(t, h, "DELETE", tok, "/api/projects/NOPE", `{"confirm": "NOPE"}`); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no project NOPE") {
		t.Errorf("unknown project = %d %s, want 404", w.Code, w.Body)
	}
	if w := send(t, h, "DELETE", tok, "/api/projects/WEB", `{"confirm": "WEB", "url": "https://b.example.com"}`); w.Code != http.StatusNotFound {
		t.Errorf("unknown URL = %d %s, want 404", w.Code, w.Body)
	}

	draining.Store(true)
	w := send(t, h, "DELETE", tok, "/api/projects/WEB", `{"confirm": "WEB", "url": "https://a.example.com", "workspace": "default"}`)
	if w.Code != http.StatusNoContent || *reloads != 1 {
		t.Fatalf("DELETE = %d %s, %d reloads; want 204 and 1", w.Code, w.Body, *reloads)
	}
	if cfg, err := config.Load(paths.File); err != nil || len(cfg.Projects) != 0 {
		t.Errorf("config %+v, %v; want no project", cfg, err)
	}
	web := config.Project{LocalID: "WEB", Workspace: "default", URL: "https://a.example.com", Key: "WEB"}
	time.Sleep(20 * time.Millisecond) // many ticks of a draining loop
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, _, err := secrets.New(paths.State).Get(web, k); err != nil {
			t.Errorf("%s while the loop still drains: %v, want it kept", k, err)
		}
	}
	d.mu.Lock()
	early := len(d.calls)
	d.mu.Unlock()
	if _, err := os.Stat(run.PausedDir(paths.State, web)); err != nil || early != 0 {
		t.Fatalf("removed while the loop still drains: notes %v, %d docker calls", err, early)
	}
	// CLR-494: nor during another write in the daemon, which may add WEB again.
	manage.Writes.Lock()
	draining.Store(false)
	time.Sleep(20 * time.Millisecond)
	d.mu.Lock()
	early = len(d.calls)
	d.mu.Unlock()
	_, err := os.Stat(run.PausedDir(paths.State, web))
	manage.Writes.Unlock()
	if err != nil || early != 0 {
		t.Fatalf("removed during another write: notes %v, %d docker calls", err, early)
	}
	if calls := dropped(t, paths, web.URL, d); !slices.Contains(calls, "docker volume rm --force cinderline-WEB-repo") {
		t.Errorf("docker calls %q, want the volume removed", calls)
	}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, _, err := secrets.New(paths.State).Get(web, k); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s: %v, want deleted", k, err)
		}
	}
}

// CLR-604: when config.json cannot be read once the loop has ended, the log
// says the project's data stays, and not that it was removed.
func TestAPIRemoveProjectUnreadableConfig(t *testing.T) {
	var draining atomic.Bool
	draining.Store(true)
	ended := make(chan struct{})
	h, tok, paths, _, d := projectHandler(t, "https://a.example.com", &draining, func(hs *Handlers) {
		whenEnded := hs.WhenEnded
		hs.WhenEnded = func(id string, do func()) { whenEnded(id, func() { do(); close(ended) }) }
	})
	if w := send(t, h, "DELETE", tok, "/api/projects/WEB", `{"confirm": "WEB"}`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s, want 204", w.Code, w.Body)
	}
	if err := os.WriteFile(paths.File, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	draining.Store(false)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean-up did not end")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if log := d.log.String(); !strings.Contains(log, "not all removed") || strings.Contains(log, "removed the project's stored secrets") {
		t.Errorf("log %s\nwant the warning, and no line that says all was removed", log)
	}
}

// CLR-589: while the daemon stops, every change is refused with a 503 in the
// page's language before anything is saved, and reading works; the same
// requests work once it runs again.
func TestAPIRefusesChangesWhileStopping(t *testing.T) {
	var stopping atomic.Bool
	stopping.Store(true)
	h, tok, paths, reloads, d := projectHandler(t, addInstance(t), new(atomic.Bool), func(hs *Handlers) {
		hs.Stopping = stopping.Load
		hs.Config = func() *config.Config { return &config.Config{WebLanguage: "nl"} }
	})
	cfg, err := config.Load(paths.File)
	if err != nil {
		t.Fatal(err)
	}
	web := cfg.Projects[0]
	// saved is everything the requests below would change.
	saved := func() string {
		c, err := os.ReadFile(paths.File)
		if err != nil {
			t.Fatal(err)
		}
		authority, err := ca.Ensure(ca.Dir(paths.State), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		out := string(c) + authority.Cert.SerialNumber.String()
		for _, k := range secrets.Kinds(web) {
			v, _, _ := secrets.New(paths.State).Get(web, k)
			out += v + "\n"
		}
		sc, ok, err := manage.StoredSetupCode(secrets.New(paths.State), time.Now())
		return out + fmt.Sprint(sc, ok, err)
	}
	before := saved()
	changes := []struct {
		method, path, body string
		code               int // once it runs again
	}{
		{"PUT", "/api/settings/host-policy", `{"policy": "strict"}`, http.StatusNoContent},
		{"PUT", "/api/settings/web", `{"port": 8080}`, http.StatusOK},
		{"PUT", "/api/projects/WEB/keys/claude", `{"value": "sk-ant-api03-0123456789"}`, http.StatusNoContent},
		{"POST", "/api/daemon/rotate-ca", ``, http.StatusNoContent},
		{"POST", "/api/setup-code", `{"url": "` + web.URL + `", "hours": 1}`, http.StatusOK},
		{"DELETE", "/api/setup-code", ``, http.StatusOK},
		{"POST", "/api/projects/WEB/rename", `{"confirm": "WEB", "new_key": "NEW"}`, http.StatusNoContent},
		{"DELETE", "/api/projects/WEB", `{"confirm": "WEB"}`, http.StatusNoContent},
	}
	for _, c := range changes {
		if w := send(t, h, c.method, tok, c.path, c.body); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "er is niets gewijzigd") {
			t.Errorf("%s %s while stopping = %d %s, want 503 in Dutch", c.method, c.path, w.Code, w.Body)
		}
	}
	if after := saved(); after != before || *reloads != 0 {
		t.Errorf("%d reloads, and the refused changes left\n%s\nwant\n%s", *reloads, after, before)
	}
	for _, path := range []string{"/", "/api/config", "/api/status", "/api/projects/WEB/keys"} {
		if w := send(t, h, "GET", tok, path, ""); w.Code != http.StatusOK {
			t.Errorf("GET %s while stopping = %d %s, want 200", path, w.Code, w.Body)
		}
	}
	d.mu.Lock()
	if len(d.calls) != 0 {
		t.Errorf("docker calls %q, want none", d.calls)
	}
	d.mu.Unlock()

	stopping.Store(false)
	for _, c := range changes[:len(changes)-1] { // the rename leaves no WEB to remove
		if w := send(t, h, c.method, tok, c.path, c.body); w.Code != c.code {
			t.Errorf("%s %s once it runs again = %d %s, want %d", c.method, c.path, w.Code, w.Body, c.code)
		}
	}
	dropped(t, paths, web.URL, d)
}

// CLR-302: POST /api/projects/{key}/rename gives the project the key its
// instance gives it only with its key typed, moves its secrets and
// reloads; a new_key other than the instance's is a 400, one that is the
// key already a 204 without a reload.
func TestAPIRenameProject(t *testing.T) {
	u, err := url.Parse(addInstance(t)) // the instance says NEW
	if err != nil {
		t.Fatal(err)
	}
	// CLR-520: the daemon that serves the page is the token's active instance,
	// so the app answers its id only (decision 2026-12-05-one-active-runner).
	app := httputil.NewSingleHostReverseProxy(u)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cinderline-Runner-Instance") != instanceID {
			w.WriteHeader(http.StatusLocked)
			return
		}
		app.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h, tok, paths, reloads, d := projectHandler(t, srv.URL, new(atomic.Bool))
	confirmRefused(t, h, tok, "POST", "/api/projects/WEB/rename", paths, reloads, `{"confirm": "NEW"}`, `{"new_key": "NEW"}`, ``)
	if w := send(t, h, "POST", tok, "/api/projects/NOPE/rename", `{"confirm": "NOPE"}`); w.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d %s, want 404", w.Code, w.Body)
	}
	if w := send(t, h, "POST", tok, "/api/projects/WEB/rename", `{"confirm": "WEB", "new_key": "OTHER"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "the key NEW, not OTHER") || *reloads != 0 {
		t.Errorf("other new_key = %d %s, %d reloads; want 400", w.Code, w.Body, *reloads)
	}

	if w := send(t, h, "POST", tok, "/api/projects/WEB/rename", `{"confirm": "WEB", "new_key": "NEW"}`); w.Code != http.StatusNoContent || *reloads != 1 {
		t.Fatalf("rename = %d %s, %d reloads; want 204 and 1", w.Code, w.Body, *reloads)
	}
	cfg, err := config.Load(paths.File)
	if err != nil || len(cfg.Projects) != 1 || cfg.Projects[0].Key != "NEW" || cfg.Projects[0].ID() != "NEW" {
		t.Fatalf("config %+v, %v; want NEW with ID NEW", cfg, err)
	}
	if calls := dropped(t, paths, cfg.Projects[0].URL, d); !slices.Contains(calls, "docker volume rm --force cinderline-WEB-repo") {
		t.Errorf("docker calls %q, want WEB's volume removed", calls)
	}
	sec := secrets.New(paths.State)
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if v, _, err := sec.Get(cfg.Projects[0], k); v != runnerToken {
			t.Errorf("%s of NEW: %q, %v; want it moved", k, v, err)
		}
		if _, _, err := sec.Get(config.Project{LocalID: "WEB", URL: cfg.Projects[0].URL, Workspace: "default"}, k); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s of WEB: %v, want moved away", k, err)
		}
	}

	if w := send(t, h, "POST", tok, "/api/projects/NEW/rename", `{"confirm": "NEW"}`); w.Code != http.StatusNoContent || *reloads != 1 {
		t.Errorf("rename again = %d %s, %d reloads; want 204 without a reload", w.Code, w.Body, *reloads)
	}
}

// Decision 2026-11-30-runner-wide-credentials: GET /api/signins says per
// client whether the runner is signed in, by the sign-in file on the
// runner's sign-in volume, and null when Docker did not answer.
func TestRunnerSignIns(t *testing.T) {
	dir := t.TempDir()
	var answer error
	var argv []string
	x := func(_ context.Context, _ []string, a ...string) (string, error) { argv = a; return "", answer }
	h := Handler(dir, port, Handlers{Exec: x, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	tok := token(t, dir)
	for _, tc := range []struct {
		answer error
		want   string
	}{
		{nil, `[{"client":"claude","signed_in":true},{"client":"codex","signed_in":true},{"client":"agy","signed_in":true}]`},
		{exitStatus(1), `[{"client":"claude","signed_in":false},{"client":"codex","signed_in":false},{"client":"agy","signed_in":false}]`},
		{errors.New("no docker"), `[{"client":"claude","signed_in":null},{"client":"codex","signed_in":null},{"client":"agy","signed_in":null}]`},
	} {
		answer = tc.answer
		var got json.RawMessage
		getJSON(t, h, tok, "/api/signins", &got)
		if string(got) != tc.want {
			t.Errorf("answer %v: %s, want %s", tc.answer, got, tc.want)
		}
		if !slices.Contains(argv, client.LoginVolume("", "agy")+":/state") {
			t.Errorf("checked with %q, not on the runner's sign-in volume", argv)
		}
	}
}

type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// CLR-392: GET /api/config gives each project the forge told from its
// repository's host next to its own, which the page shows while it has none.
func TestAPIConfigHostForge(t *testing.T) {
	h, tok, _, _ := configHandler(t, nil)
	if w := put(t, h, tok, "/api/settings/forge", `{"project": "WEB", "value": "gitlab"}`); w.Code != http.StatusNoContent {
		t.Fatalf("PUT = %d %s", w.Code, w.Body)
	}
	var got struct {
		Config struct {
			Projects []struct {
				Forge     string `json:"forge"`
				HostForge string `json:"host_forge"`
			} `json:"projects"`
		} `json:"config"`
	}
	getJSON(t, h, tok, "/api/config", &got)
	if ps := got.Config.Projects; len(ps) != 1 || ps[0].Forge != "gitlab" || ps[0].HostForge != "forgejo" {
		t.Errorf("projects %+v, want forge gitlab and host_forge forgejo", ps)
	}
}

// Decision 2026-12-20-connection-credentials: the page sets a connection's
// credential, bound to the address the app listed last, lists only whether
// it is set, deletes it, and refuses one the app lists no connection for;
// no answer holds the value.
func TestAPIConnectionKey(t *testing.T) {
	h, tok, paths, _ := configHandler(t, nil)
	cms := config.Connection{Name: "cms", URL: "https://cms.example/mcp", Credential: true}
	if err := manage.SetConnections(paths, manage.Project{Key: "WEB"}, []config.Connection{cms}); err != nil {
		t.Fatal(err)
	}
	const v = "cms-credential-0123456789"
	var answers strings.Builder
	do := func(method, path, body string, want int) {
		t.Helper()
		w := send(t, h, method, tok, path, body)
		answers.WriteString(w.Body.String())
		if w.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, want)
		}
	}
	do("PUT", "/api/projects/WEB/keys/connection:crm", `{"value": "`+v+`"}`, http.StatusBadRequest)
	do("PUT", "/api/projects/WEB/keys/connection:cms", `{"value": "`+v+`"}`, http.StatusNoContent)
	p, err := manage.FindProject(paths, "WEB")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := secrets.New(paths.State).ConnectionCredential(p, cms); got != v || err != nil {
		t.Errorf("stored %q, %v", got, err)
	}
	if got := keyList(t, h, tok); !got["connection:cms"] {
		t.Errorf("list %v, want connection:cms set", got)
	}
	answers.WriteString(configText(t, h, tok))
	do("DELETE", "/api/projects/WEB/keys/connection:cms", "", http.StatusNoContent)
	if got := keyList(t, h, tok); got["connection:cms"] {
		t.Errorf("list %v after DELETE", got)
	}
	if strings.Contains(answers.String(), v) || strings.Contains(logged.String(), v) {
		t.Errorf("an answer or the log holds the credential:\n%s", &answers)
	}
}

// Decision 2026-12-22-connection-sign-in: the page's list says whether a
// connection's sign-in is held, PUT refuses it and DELETE removes it; no
// answer holds a token.
func TestAPIConnectionSignIn(t *testing.T) {
	h, tok, paths, _ := configHandler(t, nil)
	crm := config.Connection{Name: "crm", URL: "https://crm.example/mcp", SignIn: true}
	if err := manage.SetConnections(paths, manage.Project{Key: "WEB"}, []config.Connection{crm}); err != nil {
		t.Fatal(err)
	}
	p, err := manage.FindProject(paths, "WEB")
	if err != nil {
		t.Fatal(err)
	}
	const v = "crm-access-0123456789"
	sec := secrets.New(paths.State)
	if err := sec.SetSignIn(p, crm, secrets.SignIn{AccessToken: v}); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string, code int, want string) {
		t.Helper()
		w := send(t, h, method, tok, path, body)
		if s := w.Body.String(); w.Code != code || !strings.Contains(s, want) || strings.Contains(s, v) {
			t.Errorf("%s %s = %d %s, want %d with %s", method, path, w.Code, s, code, want)
		}
	}
	const keys = "/api/projects/WEB/keys"
	do("GET", keys, "", http.StatusOK, `{"kind":"connection:crm","set":true,"sign_in":true}`)
	do("PUT", keys+"/connection:crm", `{"value": "typed-0123456789"}`, http.StatusBadRequest, "uses a sign-in")
	do("DELETE", keys+"/connection:crm", "", http.StatusNoContent, "")
	do("GET", keys, "", http.StatusOK, `{"kind":"connection:crm","set":false,"sign_in":true}`)
}
