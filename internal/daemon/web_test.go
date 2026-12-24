package daemon

import (
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
)

// freePort is a port on 127.0.0.1 nothing listens on just now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeWeb(t *testing.T, p config.Paths, web string, port int) {
	t.Helper()
	if err := (&config.Config{Web: web, WebPort: port}).Save(p.File); err != nil {
		t.Fatal(err)
	}
}

// serves says whether the page answers / on port: 401, as the request has no cookie.
func serves(port int) bool {
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusUnauthorized
}

// webAddr is where the daemon's status says it serves the page.
func webAddr(t *testing.T, c localapi.Client) string {
	t.Helper()
	s, err := c.Status(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.WebAddr == nil {
		return "not known"
	}
	return *s.WebAddr
}

// CLR-313: web unset serves the page too, as on is the default.
func TestWebOnServesThePage(t *testing.T) {
	for _, web := range []string{"on", ""} {
		t.Run("web="+web, func(t *testing.T) {
			keyring.MockInit()
			p, port := paths(t), freePort(t)
			writeWeb(t, p, web, port)
			start(t, p)
			waitFor(t, "the page", func() bool { return serves(port) })
		})
	}
}

// CLR-340: a new install starts before any config.json exists, its folder
// too, and serves its page on the default port with no project.
func TestStartsWithoutConfig(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	if err := os.RemoveAll(p.Dir); err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	if m := status(t, c); len(m) != 0 {
		t.Errorf("status = %+v, want no projects", m)
	}
	var raw string
	waitFor(t, "the page to be served or refused", func() bool {
		b, _ := os.ReadFile(p.Log)
		raw = string(b)
		return strings.Contains(raw, `"msg":"web page served"`) || strings.Contains(raw, `"msg":"web page not served"`)
	})
	if !strings.Contains(raw, `"msg":"web page served","url":"http://127.0.0.1:`+strconv.Itoa(config.DefaultWebPort)+`/"`) {
		// Another runner on this machine may hold the port; its page would answer too.
		t.Skipf("the default port is taken on this machine:\n%s", raw)
	}
	if !serves(config.DefaultWebPort) {
		t.Error("the page does not answer on the default port")
	}
}

// CLR-340: a reload while config.json is still missing keeps the runner
// going with no project.
func TestReloadWithoutConfig(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	c, _ := start(t, p)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatalf("reload without config.json: %v", err)
	}
	if m := status(t, c); len(m) != 0 {
		t.Errorf("status = %+v, want no projects", m)
	}
}

func TestWebOffDoesNotListen(t *testing.T) {
	keyring.MockInit()
	p, port := paths(t), freePort(t)
	writeWeb(t, p, "off", port)
	c, _ := start(t, p)
	if err := c.Reload(ctxT(t)); err != nil { // returns once the config was applied twice
		t.Fatal(err)
	}
	if conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
		conn.Close()
		t.Fatal("web off, but the port listens")
	}
}

func TestWebPortTakenDoesNotStopTheDaemon(t *testing.T) {
	keyring.MockInit()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	p, port := paths(t), taken.Addr().(*net.TCPAddr).Port
	writeWeb(t, p, "", port) // the default, on (CLR-313)
	c, _ := start(t, p)
	// A reload tries the port again, but its failure is logged once.
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if got := webAddr(t, c); got != "" { // CLR-605
		t.Errorf("status says the page is at %q, but the port is another program's", got)
	}
	raw, _ := os.ReadFile(p.Log)
	addr := `"addr":"127.0.0.1:` + strconv.Itoa(port) + `"`
	if n := strings.Count(string(raw), `"level":"ERROR","msg":"web page not served",`+addr); n != 1 {
		t.Errorf("got %d errors about the taken port, want 1:\n%s", n, raw)
	}
}

func TestWebReloadMovesThePort(t *testing.T) {
	keyring.MockInit()
	p, first, second := paths(t), freePort(t), freePort(t)
	writeWeb(t, p, "on", first)
	c, _ := start(t, p)
	at := func(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }
	waitFor(t, "the page on the first port", func() bool { return serves(first) && webAddr(t, c) == at(first) })

	writeWeb(t, p, "on", second)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if !serves(second) {
		t.Error("the page does not answer on the new port")
	}
	if serves(first) {
		t.Error("the page still answers on the old port")
	}
	if got := webAddr(t, c); got != at(second) {
		t.Errorf("status says the page is at %q, want %q", got, at(second))
	}

	writeWeb(t, p, "off", second)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if serves(second) {
		t.Error("web off, but the page still answers")
	}
	if got := webAddr(t, c); got != "" {
		t.Errorf("web off, but status says the page is at %q", got)
	}
}

// takePort listens on a free port of 127.0.0.1, as another program would.
func takePort(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, ln.Addr().(*net.TCPAddr).Port
}

// CLR-606: a page moved to a taken port stays where it is, and moves at the
// next reload once the port is free, with the config unchanged.
func TestWebStaysWhenTheNewPortIsTaken(t *testing.T) {
	keyring.MockInit()
	p, first := paths(t), freePort(t)
	taken, second := takePort(t)
	writeWeb(t, p, "on", first)
	c, _ := start(t, p)
	waitFor(t, "the page on the first port", func() bool { return serves(first) })

	writeWeb(t, p, "on", second)
	for range 2 {
		if err := c.Reload(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		if !serves(first) {
			t.Fatal("the new port is taken, and the page no longer answers on the old one")
		}
		if got, want := webAddr(t, c), "127.0.0.1:"+strconv.Itoa(first); got != want { // CLR-605: `web` sends the token there
			t.Fatalf("status says the page is at %q, want the old %q", got, want)
		}
	}
	raw, _ := os.ReadFile(p.Log)
	if n := strings.Count(string(raw), `"msg":"web page not served"`); n != 1 {
		t.Errorf("got %d errors about the taken port, want 1:\n%s", n, raw)
	}

	taken.Close()
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if !serves(second) {
		t.Error("the port is free again, and the page is not on it after a reload")
	}
	if serves(first) {
		t.Error("the page still answers on the old port")
	}
}

// CLR-606: a page that found its port taken at the start is served by a
// reload once the port is free.
func TestWebIsServedOnceItsPortIsFree(t *testing.T) {
	keyring.MockInit()
	p := paths(t)
	taken, port := takePort(t)
	writeWeb(t, p, "on", port)
	c, _ := start(t, p)
	status(t, c)
	taken.Close()
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if !serves(port) {
		t.Error("the port is free again, and the page is not on it after a reload")
	}
}

// CLR-606: agents reach a provider on the runner's own machine, so a page
// that cannot move does not stay on the port of one (CLR-273).
func TestWebDoesNotStayOnAProvidersPort(t *testing.T) {
	keyring.MockInit()
	p, first := paths(t), freePort(t)
	_, second := takePort(t)
	writeWeb(t, p, "on", first)
	c, _ := start(t, p)
	waitFor(t, "the page on the first port", func() bool { return serves(first) })

	cfg := &config.Config{Web: "on", WebPort: second, Providers: []config.Provider{{Name: "lan", BaseURL: "http://localhost:" + strconv.Itoa(first) + "/v1"}}}
	if err := cfg.Save(p.File); err != nil {
		t.Fatal(err)
	}
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if serves(first) {
		t.Error("the page still answers on a port that is now a provider's")
	}
}

// CLR-606: Settings refuses a taken port, and moves the page to a free one.
func TestSettingsMovesThePageOnlyToAFreePort(t *testing.T) {
	keyring.MockInit()
	p, first := paths(t), freePort(t)
	taken, second := takePort(t)
	writeWeb(t, p, "on", first)
	start(t, p)
	waitFor(t, "the page on the first port", func() bool { return serves(first) })
	move := func() (int, string) {
		code, body, err := askPage(p, first, "PUT", "/api/settings/web", `{"port": `+strconv.Itoa(second)+`}`)
		if err != nil {
			t.Fatal(err)
		}
		return code, body
	}
	if code, body := move(); code != http.StatusBadRequest || !strings.Contains(body, "nothing was changed") {
		t.Errorf("PUT a taken port = %d %s, want 400", code, body)
	}
	if cfg, err := config.Load(p.File); err != nil || cfg.WebPort != first || !serves(first) {
		t.Errorf("after the refusal: config %+v, %v; want the page still on %d", cfg, err, first)
	}
	taken.Close()
	if code, body := move(); code != http.StatusOK {
		t.Errorf("PUT a free port = %d %s, want 200", code, body)
	}
	waitFor(t, "the page on the new port", func() bool { return serves(second) })
}

// CLR-520: a rename on the page asks the app with the instance id of the
// process's project loops: any other gets 423 while they poll (decision
// 2026-12-05-one-active-runner).
func TestRenameOnThePageSendsTheInstanceID(t *testing.T) {
	keyring.MockInit()
	a, p, port := newApp(t), paths(t), freePort(t)
	pr := project(a.url, "A")
	if err := (&config.Config{Projects: []config.Project{pr}, Web: "on", WebPort: port}).Save(p.File); err != nil {
		t.Fatal(err)
	}
	setToken(t, p, pr)
	start(t, p)
	waitFor(t, "A to poll", func() bool { return a.countOf("A") > 0 })
	if code := postPage(t, p, port, "/api/projects/A/rename", `{"confirm": "A"}`); code != http.StatusNoContent {
		t.Fatalf("rename = %d, want 204", code)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.Index(a.polls, "Bearer tok-A ") // the rename's poll: it carries no report
	if i < 0 || a.instances[i] != a.instances[0] || a.instances[0] == "A " {
		t.Errorf("polls %q from instances %q; want the rename's from the loop's instance", a.polls, a.instances)
	}
}
