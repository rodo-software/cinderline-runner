package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/web"
)

// CLR-269: web turns the page on or off and sets its port, runner-wide,
// keeps the projects, and without an argument says whether it is on and where.
func TestWeb(t *testing.T) {
	p := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	c, _, errb := newCLI(t, "")
	saveConfig(t, c, p)
	load := func() *config.Config {
		t.Helper()
		cfg, err := config.Load(c.Paths.File)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, bad := range [][]string{{"yes"}, {"on", "off"}, {"port"}, {"port", "1", "2"}, {"--project", "WEB", "on"}} {
		if code := c.Run(append([]string{"web"}, bad...)); code != 2 {
			t.Errorf("web %q: code %d, want 2", bad, code)
		}
	}
	for _, bad := range []string{"x", "80", "65536"} {
		if code := c.Run([]string{"web", "port", bad}); code != 1 || load().WebPort != 0 {
			t.Errorf("web port %s: code %d, web_port %d; want 1 and unchanged", bad, code, load().WebPort)
		}
	}
	if code := c.Run([]string{"web", "on"}); code != 0 || load().Web != "on" {
		t.Fatalf("on: code %d, web %q, stderr %q", code, load().Web, errb.String())
	}
	if code := c.Run([]string{"web", "port", "8080"}); code != 0 || load().WebPort != 8080 || load().Web != "on" {
		t.Fatalf("port: code %d, config %+v, stderr %q", code, load(), errb.String())
	}
	if len(projects(t, c)) != 1 {
		t.Error("the project was lost")
	}
	if code := c.Run([]string{"web", "off"}); code != 0 || load().Web != "off" {
		t.Errorf("off: code %d, web %q", code, load().Web)
	}
}

// CLR-269: a change by web reloads a running runner.
func TestWebReloads(t *testing.T) {
	c, _, _ := reloadCLI(t, "")
	f := serveFakeRunner(t, c, "", false)
	if code := c.Run([]string{"web", "port", "8080"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, c.Stderr)
	}
	if _, _, reloaded := f.state(); !reloaded {
		t.Error("the runner was not reloaded")
	}
}

// webCLI is a CLI whose opener stands in for the browser and the page: it
// records what the file it was given holds and removes it, as the page does
// once it is reached.
func webCLI(t *testing.T, on bool) (c *CLI, out, errb *bytes.Buffer, opened func() []string) {
	t.Helper()
	c, out, errb = daemonCLI(t, "")
	cfg := &config.Config{WebPort: 8080}
	if !on {
		cfg.Web = "off"
	}
	if err := cfg.Save(c.Paths.File); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pages []string
	opened = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return pages
	}
	c.open = func(file string) error {
		b, err := os.ReadFile(file)
		mu.Lock()
		pages = append(pages, string(b))
		mu.Unlock()
		return errors.Join(err, os.Remove(file))
	}
	return c, out, errb, opened
}

// CLR-272: web says how to fix a page that is off or a daemon that does not
// run, and exits non-zero without opening anything.
func TestWebOpenRefused(t *testing.T) {
	for _, tc := range []struct {
		name, fix string
		on, serve bool
	}{{"page off", "web on", false, true}, {"not running", " run", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, errb, opened := webCLI(t, tc.on)
			if tc.serve {
				serveFakeRunner(t, c, "", false)
			}
			if code := c.Run([]string{"web"}); code != 1 || !strings.Contains(errb.String(), tc.fix) || out.Len() != 0 || len(opened()) != 0 {
				t.Errorf("code %d, stdout %q, stderr %q, opened %q; want 1, a hint with %q, nothing opened", code, out, errb, opened(), tc.fix)
			}
		})
	}
}

// serveWebAt is a daemon that says it serves its page at addr: "" for not at
// all, nil for not known yet or an older daemon.
func serveWebAt(t *testing.T, c *CLI, addr func() *string) {
	t.Helper()
	serve(t, c, localapi.Handlers{Status: func() []localapi.ProjectStatus { return nil }, WebAddr: addr})
}

// CLR-605: whoever holds the page's port must not get the token, so web
// neither prints nor opens the URL unless the daemon says it serves the page.
func TestWebOpenRefusedWhenNotServed(t *testing.T) {
	old := webWait
	webWait = 50 * time.Millisecond
	t.Cleanup(func() { webWait = old })
	for _, tc := range []struct {
		name string
		addr *string
		want []string
	}{
		{"port taken", new(""), []string{"127.0.0.1:8080", "taken", "web port N"}},
		{"an older daemon", nil, []string{"does not say", "logs"}},
	} {
		for _, args := range [][]string{{"web"}, {"web", "--no-open"}} {
			t.Run(tc.name+" "+strings.Join(args, " "), func(t *testing.T) {
				c, out, errb, opened := webCLI(t, true)
				serveWebAt(t, c, func() *string { return tc.addr })
				tok, err := web.Token(c.Paths.State)
				if err != nil {
					t.Fatal(err)
				}
				if code := c.Run(args); code != 1 || out.Len() != 0 || len(opened()) != 0 || strings.Contains(errb.String(), tok) {
					t.Errorf("code %d, stdout %q, stderr %q, opened %q; want 1 and the token nowhere", code, out, errb, opened())
				}
				for _, w := range tc.want {
					if !strings.Contains(errb.String(), w) {
						t.Errorf("stderr %q lacks %q", errb, w)
					}
				}
			})
		}
	}
}

// CLR-605: the daemon answers status before it has tried the port, and the
// macOS install line runs web right after status; web waits for the answer,
// and opens the address the daemon serves, not the config's.
func TestWebOpenWaitsForAStartingDaemon(t *testing.T) {
	c, _, errb, opened := webCLI(t, true)
	var asked atomic.Int32
	serveWebAt(t, c, func() *string {
		if asked.Add(1) < 3 {
			return nil
		}
		return new("127.0.0.1:9090")
	})
	if code := c.Run([]string{"web"}); code != 0 || len(opened()) != 1 || !strings.Contains(opened()[0], "http://127.0.0.1:9090/?token=") {
		t.Errorf("code %d, stderr %q, opened %q; want the page on 9090 opened", code, errb, opened())
	}
}

// CLR-272: web prints the URL with the token and opens it; --no-open only
// prints it; a failing opener still exits 0.
func TestWebOpen(t *testing.T) {
	c, out, errb, opened := webCLI(t, true)
	serveWebAt(t, c, func() *string { return new("127.0.0.1:8080") })
	tok, err := web.Token(c.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	url := "http://127.0.0.1:8080/?token=" + tok
	if code := c.Run([]string{"web"}); code != 0 || !strings.Contains(out.String(), url) || len(opened()) != 1 || !strings.Contains(opened()[0], url) || errb.Len() != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q, opened %q; want %s printed and opened", code, out, errb, opened(), url)
	}
	out.Reset()
	if code := c.Run([]string{"web", "--no-open"}); code != 0 || !strings.Contains(out.String(), url) || len(opened()) != 1 {
		t.Errorf("--no-open: code %d, stdout %q, opened %q; want the URL printed, nothing opened", code, out, opened())
	}
	c.open = func(string) error { return errors.New("no browser") }
	out.Reset()
	if code := c.Run([]string{"web"}); code != 0 || !strings.Contains(out.String(), url) || !strings.Contains(errb.String(), "no browser") {
		t.Errorf("failing opener: code %d, stdout %q, stderr %q; want 0, the URL and the reason", code, out, errb)
	}
	noOpenFile(t, c)
	for _, bad := range [][]string{{"--no-open", "on"}, {"--new-token", "off"}, {"--new-token", "--no-open"}} {
		if code := c.Run(append([]string{"web"}, bad...)); code != 2 {
			t.Errorf("web %q: code %d, want 2", bad, code)
		}
	}
}

// noOpenFile fails t when a file that opens the page is left.
func noOpenFile(t *testing.T, c *CLI) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(c.Paths.State, "*.html")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// CLR-616: every user of the machine can read a program's arguments, so the
// command that opens the browser gets a private file, never the token. A
// browser that cannot read it, such as a Snap one, never reaches the page: the
// file is removed all the same, and web says to use the printed URL.
func TestWebOpenKeepsTheTokenOutOfTheArguments(t *testing.T) {
	old := openWait
	openWait = 100 * time.Millisecond
	t.Cleanup(func() { openWait = old })
	c, out, errb, _ := webCLI(t, true)
	serveWebAt(t, c, func() *string { return new("127.0.0.1:8080") })
	tok, err := web.Token(c.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	c.open = func(file string) error {
		args = browser(file).Args
		if fi, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("file %v, %v; want mode 0600", fi, err)
		}
		if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), "http://127.0.0.1:8080/?token="+tok) {
			t.Errorf("file %q, %v; want the page's address in it", b, err)
		}
		return nil
	}
	if code := c.Run([]string{"web"}); code != 0 || !strings.Contains(out.String(), tok) || !strings.Contains(errb.String(), "URL above") {
		t.Errorf("code %d, stdout %q, stderr %q; want 0, the URL and a line that says to open it", code, out, errb)
	}
	if len(args) == 0 || strings.Contains(strings.Join(args, " "), tok) {
		t.Errorf("the browser's command is %q; want one without the token", args)
	}
	noOpenFile(t, c)
}

// CLR-272: --new-token replaces the token file, mode 0600, and says open
// pages must be opened again; it needs neither the page on nor the daemon.
func TestWebNewToken(t *testing.T) {
	c, out, errb, opened := webCLI(t, false)
	old, err := web.Token(c.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"web", "--new-token"}); code != 0 || !strings.Contains(out.String(), "again") || len(opened()) != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q, opened %q", code, out, errb, opened())
	}
	tok, err := web.Token(c.Paths.State)
	if err != nil || tok == old {
		t.Errorf("token %q (%v), old %q; want a new valid one", tok, err, old)
	}
	if fi, err := os.Stat(filepath.Join(c.Paths.State, "web-token")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("token file %v, %v; want mode 0600", fi, err)
	}
}

// CLR-359: debug-mcp prints the command that adds the debug MCP server to
// Claude Code, with the server's token, made when missing and kept after;
// --new-token replaces it; with the page off it says how to turn it on.
func TestDebugMCP(t *testing.T) {
	c, out, errb, _ := webCLI(t, true)
	if code := c.Run([]string{"debug-mcp"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb)
	}
	tok, err := web.DebugToken(c.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	want := `claude mcp add --transport http cinderline-debug http://127.0.0.1:8080/mcp --header "Authorization: Bearer ` + tok + "\"\n"
	if out.String() != want {
		t.Errorf("stdout %q, want %q", out, want)
	}
	if fi, err := os.Stat(filepath.Join(c.Paths.State, "debug-token")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("token file %v, %v; want mode 0600", fi, err)
	}
	if page, _ := web.Token(c.Paths.State); page == tok {
		t.Error("the debug token is the page's")
	}
	out.Reset()
	if code := c.Run([]string{"debug-mcp", "--new-token"}); code != 0 || strings.Contains(out.String(), tok) || !strings.Contains(out.String(), "Bearer ") {
		t.Errorf("--new-token: code %d, stdout %q; want a command with another token", code, out)
	}
	if code := c.Run([]string{"debug-mcp", "extra"}); code != 2 {
		t.Errorf("an argument: code %d, want 2", code)
	}

	c, out, errb, _ = webCLI(t, false)
	if code := c.Run([]string{"debug-mcp"}); code != 1 || !strings.Contains(errb.String(), "web on") || out.Len() != 0 {
		t.Errorf("page off: code %d, stdout %q, stderr %q; want 1 and a hint with web on", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(c.Paths.State, "debug-token")); err == nil {
		t.Error("page off: a token was made")
	}
}
