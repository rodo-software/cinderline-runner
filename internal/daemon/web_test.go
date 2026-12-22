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
	// An unchanged config does not try the port again, so it is logged once.
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	status(t, c)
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
	waitFor(t, "the page on the first port", func() bool { return serves(first) })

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

	writeWeb(t, p, "off", second)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if serves(second) {
		t.Error("web off, but the page still answers")
	}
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
