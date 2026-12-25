package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

const port = 7420

// do sends method path to a guarded handler on dir, with Host
// 127.0.0.1:port and the given headers and cookie value ("" for none).
func do(t *testing.T, dir, method, path, cookie string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return doTo(t, Handler(dir, port, Handlers{}), method, path, cookie, header)
}

// doTo is do on h.
func doTo(t *testing.T, h http.Handler, method, path, cookie string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Host = "127.0.0.1:7420"
	for k, v := range header {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: name.Name, Value: cookie})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// token is dir's token, made if missing.
func token(t *testing.T, dir string) string {
	t.Helper()
	tok, err := Token(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestHandlerServesTheStaticFiles(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{"/": "<title>", "/app.css": "", "/run.html": "<title>"} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Body.Len() == 0 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s = %d, %d bytes, want 200 containing %q", path, w.Code, w.Body.Len(), want)
		}
	}
	if w := do(t, dir, "GET", "/static/app.css", tok, nil); w.Code != http.StatusNotFound {
		t.Errorf("GET /static/app.css = %d, want 404: files are served from the root", w.Code)
	}
}

func TestHandlerServesTheOverview(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/":            "text/html; charset=utf-8",
		"/app.js":      "text/javascript; charset=utf-8",
		"/overview.js": "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/", tok, nil); !strings.Contains(w.Body.String(), `src="overview.js"`) {
		t.Error("GET / does not load overview.js")
	}
}

func TestHandlerServesTheLogPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/log.html": "text/html; charset=utf-8",
		"/log.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/log.html", tok, nil); !strings.Contains(w.Body.String(), `src="log.js"`) {
		t.Error("GET /log.html does not load log.js")
	}
}

func TestHandlerServesTheRunsPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/runs.html": "text/html; charset=utf-8",
		"/runs.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/runs.html", tok, nil); !strings.Contains(w.Body.String(), `src="runs.js"`) {
		t.Error("GET /runs.html does not load runs.js")
	}
}

func TestHandlerServesTheRunPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/run.html": "text/html; charset=utf-8",
		"/run.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/run.html?project=CLR&issue=CLR-1&run=x", tok, nil); !strings.Contains(w.Body.String(), `src="run.js"`) {
		t.Error("GET /run.html does not load run.js")
	}
}

// CLR-304: the Projects page, a project's page, and the command's name they
// show in the commands to type.
func TestHandlerServesTheProjectPages(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/projects.html": "text/html; charset=utf-8",
		"/projects.js":   "text/javascript; charset=utf-8",
		"/project.html":  "text/html; charset=utf-8",
		"/project.js":    "text/javascript; charset=utf-8",
		// CLR-307: the page that adds a project.
		"/project-add.html": "text/html; charset=utf-8",
		"/project-add.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	for page, script := range map[string]string{"/projects.html": "projects.js", "/project.html?key=CLR": "project.js", "/project-add.html": "project-add.js"} {
		if w := do(t, dir, "GET", page, tok, nil); !strings.Contains(w.Body.String(), `src="`+script+`"`) {
			t.Errorf("GET %s does not load %s", page, script)
		}
	}
	w := do(t, dir, "GET", "/api/name", tok, nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"name":"`+name.Name+`","service":""}` {
		t.Errorf("GET /api/name = %d %s", w.Code, w.Body)
	}
}

// CLR-310: /api/name names the command that starts the installed service,
// for the page's stopped panel; a service in a failed state is installed.
func TestNameService(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for _, c := range []struct {
		installed bool
		err       error
		want      string
	}{
		{false, nil, ""},
		{true, nil, manage.ServiceStart(runtime.GOOS)},
		{true, errors.New("service in failed state"), manage.ServiceStart(runtime.GOOS)},
		{false, errors.New("no service system"), ""},
	} {
		h := Handler(dir, port, Handlers{ServiceInstalled: func() (bool, error) { return c.installed, c.err }})
		var got struct{ Name, Service string }
		w := doTo(t, h, "GET", "/api/name", tok, nil)
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Name != name.Name || got.Service != c.want {
			t.Errorf("installed %v, %v: GET /api/name = %d %s, want service %q", c.installed, c.err, w.Code, w.Body, c.want)
		}
	}
}

// CLR-309: the Settings page, the runner-wide settings.
func TestHandlerServesTheSettingsPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/settings.html": "text/html; charset=utf-8",
		"/settings.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/settings.html", tok, nil); !strings.Contains(w.Body.String(), `src="settings.js"`) {
		t.Error("GET /settings.html does not load settings.js")
	}
}

// CLR-321: each link of the Settings menu opens a section of the page, and
// no element has a section's name as its id, else the browser would scroll to
// it on opening the section.
func TestSettingsMenuNamesItsSections(t *testing.T) {
	b, err := fs.ReadFile(static, "settings.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	links := regexp.MustCompile(`<a href="#([\w-]+)"`).FindAllStringSubmatch(page, -1)
	panes := regexp.MustCompile(`data-pane="([\w-]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) == 0 || len(links) != len(panes) {
		t.Fatalf("%d links in the menu, %d sections", len(links), len(panes))
	}
	for i, l := range links {
		if l[1] != panes[i][1] {
			t.Errorf("link %d opens #%s, section %d is %q", i, l[1], i, panes[i][1])
		}
		if strings.Contains(page, `id="`+l[1]+`"`) {
			t.Errorf("an element has the id %q of a section", l[1])
		}
	}
}

// CLR-308: the Providers page, the runner's model providers.
func TestHandlerServesTheProvidersPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/providers.html": "text/html; charset=utf-8",
		"/providers.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/providers.html", tok, nil); !strings.Contains(w.Body.String(), `src="providers.js"`) {
		t.Error("GET /providers.html does not load providers.js")
	}
}

// CLR-322: the Add form is in a dialog, and every element providers.js looks
// up by id is on the page.
func TestProvidersPageHasItsElements(t *testing.T) {
	page, err := fs.ReadFile(static, "providers.html")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?s)<dialog[^>]*id="add-dialog".*<form[^>]*id="add".*</dialog>`).Match(page) {
		t.Error("the Add form is not in the dialog add-dialog")
	}
	hasItsElements(t, "providers.html", "providers.js")
}

// hasItsElements checks that every element script looks up by id is on page.
func hasItsElements(t *testing.T, page, script string) {
	t.Helper()
	p, err := fs.ReadFile(static, page)
	if err != nil {
		t.Fatal(err)
	}
	js, err := fs.ReadFile(static, script)
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile(`\$\("([\w-]+)"\)`).FindAllStringSubmatch(string(js), -1)
	if len(ids) == 0 {
		t.Fatalf("%s looks up no element", script)
	}
	for _, id := range ids {
		if !strings.Contains(string(p), `id="`+id[1]+`"`) {
			t.Errorf("%s looks up %q, which %s does not have", script, id[1], page)
		}
	}
}

// CLR-357: Settings shows the command that signs the runner in also while it
// is signed in, since an expired sign-in still shows "Signed in".
func TestSettingsShowsSignInAgain(t *testing.T) {
	js, err := fs.ReadFile(static, "settings.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`t("Signed in")), " " + t("To sign in again`, `copyable(name + " login " + s.client)`} {
		if !strings.Contains(string(js), s) {
			t.Errorf("settings.js has no %s", s)
		}
	}
}

// CLR-358, CLR-361: the timeline of an agent turn hides its system messages,
// the raw lines in it, and its tool calls until their switches are turned
// off, and only for the clients with a parser: every line of another client
// is a raw line.
func TestRunPageHidesSystemMessages(t *testing.T) {
	js, err := fs.ReadFile(static, "run.js")
	if err != nil {
		t.Fatal(err)
	}
	clients := `const parsed = ["` + strings.Join(slices.Sorted(maps.Keys(parsers)), `", "`) + `"];`
	for _, s := range []string{clients, `t("Hide system messages")`, `localStorage.getItem("hide-system") !== "0"`,
		`t("Hide tool calls")`, `localStorage.getItem("hide-tools") !== "0"`} {
		if !strings.Contains(string(js), s) {
			t.Errorf("run.js has no %s", s)
		}
	}
}

// CLR-331: every element settings.js looks up by id is on the page, among
// them the runner's model keys in their own section, which the project
// page links to.
func TestSettingsPageHasItsElements(t *testing.T) {
	hasItsElements(t, "settings.html", "settings.js")
	page, err := fs.ReadFile(static, "settings.html")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?s)data-pane="keys".*?</section>`).Find(page); !strings.Contains(string(m), `id="runner-keys"`) {
		t.Error("the runner's keys are not in the section keys")
	}
	project, err := fs.ReadFile(static, "project.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(project), `"/settings.html#keys"`) {
		t.Error("project.js does not link to the runner's keys")
	}
}

func TestTokenIsMadeOnceAndPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	tok := token(t, dir)
	if len(tok) != 64 {
		t.Errorf("token %q, want 64 hex characters", tok)
	}
	fi, err := os.Stat(filepath.Join(dir, "web-token"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("web-token mode %o, want 600", perm)
	}
	if again := token(t, dir); again != tok {
		t.Errorf("second Token = %q, want the first %q", again, tok)
	}
}

func TestTokenRefusesAnEmptyFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "web-token"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Token(dir); err == nil {
		t.Error("Token of an empty file: no error")
	}
	// An empty token must never match an empty ?token=.
	if w := do(t, dir, "GET", "/?token=", "", nil); w.Code == http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Error("an empty token file let an empty ?token= in")
	}
}

func TestWrongHostIsForbidden(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for _, host := range []string{"evil.example:7420", "127.0.0.1:7421", "127.0.0.1", "localhost", "[::1]:7420"} {
		if w := do(t, dir, "GET", "/", tok, map[string]string{"Host": host}); w.Code != http.StatusForbidden {
			t.Errorf("Host %s: %d, want 403", host, w.Code)
		}
	}
	if w := do(t, dir, "GET", "/", tok, map[string]string{"Host": "localhost:7420"}); w.Code != http.StatusOK {
		t.Errorf("Host localhost:7420: %d, want 200", w.Code)
	}
}

func TestNoCookieIsUnauthorized(t *testing.T) {
	dir := t.TempDir()
	token(t, dir)
	w := do(t, dir, "GET", "/", "", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: %d, want 401", w.Code)
	}
	if want := "Open this page with the command: " + name.Name + " web"; strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("body %q, want %q", w.Body, want)
	}
}

func TestWrongCookieIsUnauthorized(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	if w := do(t, dir, "GET", "/", tok[1:]+"0", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong cookie: %d, want 401", w.Code)
	}
}

func TestRightTokenSetsTheCookie(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	w := do(t, dir, "GET", "/?token="+tok, "", nil)
	// Not a redirect: after one that a local file started, browsers keep the
	// Strict cookie back (decision 2026-12-25-web-opens-a-file).
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<meta http-equiv="refresh" content="0;url=/">`) {
		t.Fatalf("right token: %d, body %q, want 200 and a page that goes on to /", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), tok) || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("body %q, header %v; want the token kept from the next page and the cache", w.Body, w.Header())
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("cookies %v, want one", cs)
	}
	c := cs[0]
	if c.Name != name.Name || c.Value != tok || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie %+v, want %s=<token>, HttpOnly, SameSite=Strict, Path=/", c, name.Name)
	}
}

// CLR-616: the file that opens the page is private and holds the address, and
// is gone once the page was reached with the right token, or at the next one.
func TestOpenFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with [brackets]")
	tok := token(t, dir)
	url := "http://127.0.0.1:7420/?token=" + tok
	first, err := NewOpenFile(dir, url)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(first); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v, %v; want mode 0600", fi, err)
	}
	if b, err := os.ReadFile(first); err != nil || !strings.Contains(string(b), `content="0;url=`+url+`"`) {
		t.Errorf("file %q, %v; want it to go on to %s", b, err, url)
	}
	second, err := NewOpenFile(dir, url)
	if err != nil || second == first {
		t.Fatalf("second file %q, %v; want a new name", second, err)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("the first file is still there: %v", err)
	}
	do(t, dir, "GET", "/?token=nope", "", nil)
	if _, err := os.Stat(second); err != nil {
		t.Errorf("a wrong token removed the file: %v", err)
	}
	do(t, dir, "GET", "/?token="+tok, "", nil)
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Errorf("the file is still there after the page opened: %v", err)
	}
	if again := token(t, dir); again != tok {
		t.Error("the token itself was lost")
	}
}

func TestWrongTokenIsUnauthorized(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	w := do(t, dir, "GET", "/?token=nope", tok, nil) // even with a right cookie
	if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
		t.Errorf("wrong token: %d, cookies %v, want 401 and none", w.Code, w.Result().Cookies())
	}
}

func TestReplacedTokenFileTakesEffect(t *testing.T) {
	dir := t.TempDir()
	old := token(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "web-token"), []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := do(t, dir, "GET", "/", old, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("old cookie after a new token: %d, want 401", w.Code)
	}
}

func TestPostWithoutOriginIsForbidden(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	if w := do(t, dir, "POST", "/api/x", tok, nil); w.Code != http.StatusForbidden {
		t.Errorf("POST without Origin: %d, want 403", w.Code)
	}
}

func TestPostWithForeignOriginIsForbidden(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for _, h := range []map[string]string{
		{"Origin": "http://evil.example"},
		{"Origin": "http://localhost:7420"}, // not the request's own Host
		{"Origin": "null"},
		{"Sec-Fetch-Site": "same-site"},
		{"Sec-Fetch-Site": "cross-site"},
	} {
		if w := do(t, dir, "POST", "/api/x", tok, h); w.Code != http.StatusForbidden {
			t.Errorf("POST with %v: %d, want 403", h, w.Code)
		}
	}
}

func TestPostWithRightOriginPasses(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for _, h := range []map[string]string{
		{"Origin": "http://127.0.0.1:7420"},
		{"Sec-Fetch-Site": "same-origin"},
	} {
		// The file server answers POST like GET; what counts is that the guard let it through.
		if w := do(t, dir, "POST", "/", tok, h); w.Code != http.StatusOK {
			t.Errorf("POST with %v: %d, want 200", h, w.Code)
		}
	}
}

func TestHeaders(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	// A stand-in for the API's handlers: the file server drops Cache-Control on its errors.
	h := guard(dir, port, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, c := range []struct {
		path, cookie string
		noStore      bool
	}{
		{"/", tok, false},
		{"/", "", false}, // a refusal too
		{"/api/x", tok, true},
		{"/api/x", "", true},
	} {
		w := doTo(t, h, "GET", c.path, c.cookie, nil)
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s: X-Content-Type-Options %q, want nosniff", c.path, got)
		}
		if got := w.Header().Get("Cache-Control") == "no-store"; got != c.noStore {
			t.Errorf("GET %s: Cache-Control %q, want no-store %v", c.path, w.Header().Get("Cache-Control"), c.noStore)
		}
	}
}

// CLR-332: the setup page, its steps, and the links to it.
func TestHandlerServesTheSetupPage(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for path, want := range map[string]string{
		"/setup.html": "text/html; charset=utf-8",
		"/setup.js":   "text/javascript; charset=utf-8",
	} {
		w := do(t, dir, "GET", path, tok, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
			t.Errorf("GET %s = %d, %q, want 200 %q", path, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	if w := do(t, dir, "GET", "/setup.html", tok, nil); !strings.Contains(w.Body.String(), `src="setup.js"`) {
		t.Error("GET /setup.html does not load setup.js")
	}
}

// CLR-332: the setup has one section and one mark per step, in order, and a
// heading setup.js can focus; it shows Docker's every state, and keeps no
// progress of its own: no storage and no write to the daemon.
func TestSetupPageHasItsSteps(t *testing.T) {
	hasItsElements(t, "setup.html", "setup.js")
	b, err := fs.ReadFile(static, "setup.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	names := []string{"Docker", "Models", "Done"} // CLR-395: no Project step
	marks := regexp.MustCompile(`(?s)<ol class="wizard"[^>]*>(.*?)</ol>`).FindStringSubmatch(page)
	if marks == nil {
		t.Fatal("no list of steps")
	}
	heads := regexp.MustCompile(`(?s)<section data-step[^>]*>\s*<h2 id="[\w-]+" tabindex="-1">([^<]*)</h2>`).FindAllStringSubmatch(page, -1)
	if len(heads) != len(names) || strings.Count(marks[1], "<li>") != len(names) {
		t.Fatalf("%d steps with a focusable heading, %d marks, want %d of each", len(heads), strings.Count(marks[1], "<li>"), len(names))
	}
	for i, n := range names {
		if !strings.Contains(marks[1], "<li>"+n+"</li>") || !strings.HasSuffix(heads[i][1], ": "+n) {
			t.Errorf("step %d is %q, marked in %q, want %s", i+1, heads[i][1], marks[1], n)
		}
	}
	js, err := fs.ReadFile(static, "setup.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{environment.DockerFine, environment.DockerNotInstalled, environment.DockerNotRunning, environment.DockerTooOld, environment.DockerLowDisk, environment.DockerUnchecked, "checking"} {
		if !regexp.MustCompile(`\b` + s + `: \["`).Match(js) {
			t.Errorf("setup.js has no sentence for Docker's state %q", s)
		}
	}
	for _, s := range []string{"localStorage", "sessionStorage", "document.cookie"} {
		if strings.Contains(string(js), s) {
			t.Errorf("setup.js uses %s: the setup stores no progress", s)
		}
	}
	// CLR-336, CLR-395: its one write is a key, the runner's real state;
	// Done's setup code is app.js's setupOffer's (CLR-488).
	if sends := regexp.MustCompile(`send\([^)]*`).FindAllString(string(js), -1); len(sends) != 1 || !strings.Contains(sends[0], `"PUT", "/api/keys/" + c`) {
		t.Errorf("setup.js sends %q, want only the PUT of a runner's key", sends)
	}
	for _, f := range []string{"index.html", "settings.html"} {
		b, err := fs.ReadFile(static, f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `href="/setup.html"`) {
			t.Errorf("%s does not link to the setup", f)
		}
	}
}

// CLR-336: step 2 has a card per client with a key field, the sign-in
// command of each client that can sign in for the runner, asks the sign-ins
// again while shown, and links to the Providers page.
func TestSetupModelsStep(t *testing.T) {
	js, err := fs.ReadFile(static, "setup.js")
	if err != nil {
		t.Fatal(err)
	}
	for c := range secrets.ClientKeys {
		if !regexp.MustCompile(`\["` + c + `", "[^"]+", t\("[^"]+\.`).Match(js) {
			t.Errorf("setup.js has no card for %s with the key it takes", c)
		}
	}
	for _, c := range client.RunnerLogins {
		// A client without a key, as Antigravity CLI, takes none (null); the
		// last is the name of the subscription, as "Claude".
		if !regexp.MustCompile(`\["` + c + `", "[^"]+", (?:t\("[^"]+"\)|null), "[^"]+"\]`).Match(js) {
			t.Errorf("setup.js does not say what signing %s in uses", c)
		}
		if !regexp.MustCompile(`\b` + c + `: \[t\("`).Match(js) {
			t.Errorf("setup.js has no sign-in steps for %s", c)
		}
	}
	for _, s := range []string{`copyable(name + " login " + c)`, `getJSON("/api/signins")`, `getJSON("/api/keys")`, `setInterval(`,
		// CLR-585: a failed read of the keys is shown and asked again.
		`(e) => { keysFailed = true; failed(e); }`, `if (keysFailed) loadKeys();`} {
		if !strings.Contains(string(js), s) {
			t.Errorf("setup.js has no %s", s)
		}
	}
	page, err := fs.ReadFile(static, "setup.html")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)aria-labelledby="h-models".*?</section>`).Find(page)
	for _, s := range []string{`id="clients"`, `id="models-none"`, `href="/providers.html"`} {
		if !strings.Contains(string(m), s) {
			t.Errorf("step 2 has no %s", s)
		}
	}
}

// CLR-337, CLR-395: Add project has the fields of `add`, sent by
// addProject, with secret tokens that a submit before the scripts ran never
// puts in a URL, the new-user hint on the git token and `add`'s CI-secrets
// reminder. The setup adds no project: Done draws the real state into its
// lists, links to the Overview, and setup.js points to Add project while
// there is none (decision 2026-12-08-setup-without-project). The README
// sections both pages link to exist.
func TestSetupDoneStepAndAddProject(t *testing.T) {
	section := func(page, re string) string {
		t.Helper()
		b, err := fs.ReadFile(static, page)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?s)` + re).Find(b)
		if m == nil {
			t.Fatalf("%s has no %s", page, re)
		}
		return string(m)
	}
	field := regexp.MustCompile(`<input type="(\w+)" name="(\w+)"`)
	got := map[string]string{}
	add := section("project-add.html", `<form [^>]*id="add".*?</form>`)
	for _, m := range field.FindAllStringSubmatch(add, -1) {
		got[m[2]] = m[1]
	}
	// CLR-478: and the choice of no repository.
	if want := map[string]string{"url": "text", "runner_token": "password", "no_repository": "checkbox", "repository": "text", "git_token": "password"}; !maps.Equal(got, want) {
		t.Errorf("Add project has the fields %v, want %v", got, want)
	}
	// CLR-392: the forge, from the host or one of config.ForgeKinds.
	if !strings.Contains(add, `<select name="forge"`) || !strings.Contains(add, `<option value="">From the repository's host</option>`) {
		t.Error("Add project has no forge select")
	}
	for _, k := range config.ForgeKinds {
		if !strings.Contains(add, `<option value="`+k+`">`) {
			t.Errorf("Add project's forge select lacks %s", k)
		}
	}
	for _, s := range []string{`method="post"`, `#the-git-token"`} {
		if !strings.Contains(add, s) {
			t.Errorf("Add project's form has no %s", s)
		}
	}
	if !strings.Contains(section("project-add.html", `</form>.*`), `#ci-secrets"`) {
		t.Error("Add project does not remind of CI secrets")
	}
	if js, err := fs.ReadFile(static, "project-add.js"); err != nil || !strings.Contains(string(js), "addProject(e.submitter)") {
		t.Errorf("project-add.js does not add with addProject: %v", err)
	}
	js, err := fs.ReadFile(static, "app.js")
	if err != nil || !strings.Contains(string(js), `send(button, "POST", "/api/projects", {`) {
		t.Errorf("app.js's addProject does not send to POST /api/projects: %v", err)
	}

	page := section("setup.html", `.*`)
	if strings.Contains(page, "<form") || strings.Contains(page, `name="runner_token"`) {
		t.Error("setup.html has a form for a project: the setup adds none")
	}
	done := section("setup.html", `aria-labelledby="h-done".*?</section>`)
	for _, s := range []string{`id="done-set"`, `id="done-missing"`, `To do`, `href="/"`} {
		if !strings.Contains(done, s) {
			t.Errorf("Done has no %s", s)
		}
	}
	setup, err := fs.ReadFile(static, "setup.js")
	if err != nil {
		t.Fatal(err)
	}
	// CLR-488: the finish link is the Overview's, shown once there is a
	// project; until then Done's two ways stand in for it.
	if !strings.Contains(page, `id="finish" href="/" hidden>Go to the Overview<`) {
		t.Error("setup.html's finish link is not to the Overview")
	}
	if strings.Contains(string(setup), "addProject") || !strings.Contains(string(setup), `$("finish").hidden = !last || !projects?.length;`) {
		t.Error("setup.js adds a project, or shows the finish link without a project")
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"### The git token", "## CI secrets"} {
		if !regexp.MustCompile(`(?m)^` + h + `$`).Match(readme) {
			t.Errorf("README.md has no heading %q, which Add project links to", h)
		}
	}
}

// CLR-488: while the runner has no project, Done offers its two ways side
// by side, Add project and a 24-hour setup code, and Add project offers the
// code above its form, with 1 or 24 hours. Both are app.js's setupOffer,
// which makes a code only from its form's submit, through the handler
// Settings uses (CLR-487); no other script sends it.
func TestSetupCodeOffers(t *testing.T) {
	read := func(f string) string {
		t.Helper()
		b, err := fs.ReadFile(static, f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ways := regexp.MustCompile(`(?s)<div id="done-ways" hidden>.*?</ul>`).FindString(read("setup.html"))
	if strings.Count(ways, `<li class="card">`) != 2 || !strings.Contains(ways, `href="/project-add.html">Add your first project<`) ||
		!strings.Contains(ways, `id="done-offer"`) || !strings.Contains(ways, "For 24 hours") || !strings.Contains(ways, `href="/settings.html#setup-code"`) {
		t.Errorf("Done's two ways are not both there:\n%s", ways)
	}
	setup := read("setup.js")
	for _, s := range []string{`setupOffer($("done-offer"), false)`, `$("done-ways").hidden = !!projects.length;`, "offer(st);"} {
		if !strings.Contains(setup, s) {
			t.Errorf("setup.js has no %s", s)
		}
	}
	add := read("project-add.html")
	if o, f := strings.Index(add, `id="offer"`), strings.Index(add, `id="add"`); o < 0 || o > f {
		t.Error("Add project has no setup code offer above its form")
	}
	if !strings.Contains(read("project-add.js"), `listen("/api/status/stream", setupOffer(document.getElementById("offer"), true));`) {
		t.Error("project-add.js does not offer a setup code with the choice of hours")
	}
	app := read("app.js")
	for _, s := range []string{
		`hours.value = (st.projects || []).length ? "1" : "24";`,
		`hours: choose ? Number(hours.value) : 24`,
		// An open window is shown, with Close now, instead of the form.
		`if (!w) return body.replaceChildren(form, hint);`,
		`closeSetup(close, w.until)`,
	} {
		if !strings.Contains(app, s) {
			t.Errorf("app.js's setupOffer has no %s", s)
		}
	}
	makes := regexp.MustCompile(`"POST", "/api/setup-code"`)
	for f, before := range map[string]string{"app.js": `form.addEventListener("submit", async (e) => {`, "settings.js": `onSubmit("setup-make", async (b, f) => {`} {
		js := read(f)
		at := makes.FindAllStringIndex(js, -1)
		if len(at) != 1 || !strings.Contains(js[max(0, at[0][0]-400):at[0][0]], before) {
			t.Errorf("%s makes a setup code %d times, or not from its form's submit", f, len(at))
		}
	}
	for _, f := range []string{"setup.js", "project-add.js", "overview.js", "index.html"} {
		if strings.Contains(read(f), "/api/setup-code") {
			t.Errorf("%s sends a setup code request itself", f)
		}
	}
}

// CLR-532, CLR-617: /api/runs names a project by its ID, so the Overview finds
// a run in flight by the status's ID, not by its label.
func TestOverviewFindsRunsByID(t *testing.T) {
	js, err := fs.ReadFile(static, "overview.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `live.get(p.id + "\n" + ref)`) {
		t.Error("overview.js does not look a run in flight up by its project's ID")
	}
}

// CLR-535: once the page's port moved or the page went off, Settings stops
// watching its address, so it does not say that the runner is not running.
func TestSettingsLeavesItsAddress(t *testing.T) {
	js, err := fs.ReadFile(static, "settings.js")
	if err != nil {
		t.Fatal(err)
	}
	for what, re := range map[string]string{
		"moved": `leave\(\);\s+unlisten\(\);[^}]+\$\("moved"\)`,
		"off":   `leave\(\);\s+unlisten\(\);[^}]+\$\("is-off"\)`,
	} {
		if !regexp.MustCompile(re).Match(js) {
			t.Errorf("settings.js does not leave its address when the page is %s", what)
		}
	}
}

// CLR-606: a page that could not move is not where the config says, so
// Settings takes its address from the browser's.
func TestSettingsShowsTheAddressItIsServedOn(t *testing.T) {
	js, err := fs.ReadFile(static, "settings.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`el("a", "", location.origin + "/")`, `if (p === location.port) return load();`} {
		if !strings.Contains(string(js), s) {
			t.Errorf("settings.js has no %s", s)
		}
	}
}

// CLR-535: the daemon filters the runs by project, so a project whose runs
// are older than the newest 500 of all still shows them, and the select has
// every project of the config.
func TestRunsPageAsksForTheChosenProject(t *testing.T) {
	js, err := fs.ReadFile(static, "runs.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`{ limit: 500, project: asked }`, `getJSON("/api/config")`} {
		if !strings.Contains(string(js), s) {
			t.Errorf("runs.js has no %s", s)
		}
	}
}

// CLR-332: the welcome is on the Overview, and overview.js shows it only
// while there is no project.
func TestOverviewHasTheWelcome(t *testing.T) {
	hasItsElements(t, "index.html", "overview.js")
	js, err := fs.ReadFile(static, "overview.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `$("welcome").hidden = !!projects.length;`) {
		t.Error("overview.js does not show the welcome only while there is no project")
	}
}
