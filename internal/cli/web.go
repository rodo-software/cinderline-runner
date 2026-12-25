package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/web"
)

const webUsage = "[--no-open | --new-token | on | off | port N]"

// web opens the daemon's local web page in the browser, signed in with its
// token, or replaces the token, or turns the page on or off or sets its port,
// for the whole runner (decision 2026-11-26-local-web-page).
func (c *CLI) web(args []string) int {
	f := c.flags("web", webUsage)
	noOpen := f.Bool("no-open", false, "only print the page's URL")
	newToken := f.Bool("new-token", false, "replace the page's token")
	if err := f.Parse(args); err != nil {
		return 2
	}
	verb := f.Arg(0)
	if (*noOpen || *newToken) && f.NArg() > 0 || *noOpen && *newToken ||
		f.NArg() > 1 && verb != "port" || verb == "port" && f.NArg() != 2 || f.NArg() == 1 && verb != "on" && verb != "off" {
		f.Usage()
		return 2
	}
	if *newToken {
		if c.pathsErr != nil {
			return c.fail(c.pathsErr)
		}
		if err := web.NewToken(c.Paths.State); err != nil {
			return c.fail(fmt.Errorf("replace the web token: %w", err))
		}
		fmt.Fprintf(c.Stdout, "The web page has a new token: open pages must be opened again, with `%s web`\n", name.Name)
		return 0
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	if f.NArg() == 0 {
		return c.openWeb(cfg.WebOn(), cfg.WebAddr(), !*noOpen)
	}
	var on *bool
	var port *int
	if verb == "port" {
		n, err := strconv.Atoi(f.Arg(1))
		if err != nil {
			return c.fail(fmt.Errorf("web_port %q must be 1024 to 65535", f.Arg(1)))
		}
		port, cfg.WebPort = &n, n
	} else {
		on = new(verb == "on")
	}
	if err := manage.SetWeb(c.Paths, on, port); err != nil {
		return c.fail(err)
	}
	if verb == "port" {
		fmt.Fprintf(c.Stdout, "The web page of this %s is at http://%s\n", name.Name, cfg.WebAddr())
	} else {
		fmt.Fprintf(c.Stdout, "The web page of this %s is %s\n", name.Name, verb)
	}
	c.reload()
	return 0
}

// webLine is the line add and status end with: where the page is, or that it is off.
func webLine(cfg *config.Config) string {
	if !cfg.WebOn() {
		return "Web page: off, turn it on with: " + name.Name + " web on"
	}
	return "Web page: http://" + cfg.WebAddr() + ", open it with: " + name.Name + " web"
}

// webWait is how long openWeb waits for a starting daemon to say where it
// serves the page; a variable so tests are quick.
var webWait = 5 * time.Second

// openWeb prints the page's URL with its token, and opens it in the browser
// when open, if the page is on and the daemon says it serves it. addr, the
// config's, may be another program's, which must not get the token (CLR-605).
func (c *CLI) openWeb(on bool, addr string, open bool) int {
	if !on {
		return c.fail(fmt.Errorf("the web page is off; turn it on with `%s web on`", name.Name))
	}
	st, err := c.daemon().Status(context.Background())
	for end := time.Now().Add(webWait); err == nil && st.WebAddr == nil && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		st, err = c.daemon().Status(context.Background())
	}
	if errors.Is(err, localapi.ErrNotRunning) {
		return c.fail(fmt.Errorf("%s is not running, so there is no web page; start it with `%s run` or `%s service install`", name.Name, name.Name, name.Name))
	} else if err != nil {
		return c.fail(err)
	}
	if st.WebAddr == nil {
		return c.fail(fmt.Errorf("the running %s does not say whether it serves the web page: it is still starting or older than this command; see `%s logs`, or restart it", name.Name, name.Name))
	}
	if *st.WebAddr == "" {
		return c.fail(fmt.Errorf("%s does not serve its web page: %s is taken by another program; free that port and run `%s web on`, or move the page with `%s web port N`", name.Name, addr, name.Name, name.Name))
	}
	tok, err := web.Token(c.Paths.State)
	if err != nil {
		return c.fail(err)
	}
	url := "http://" + *st.WebAddr + "/?token=" + tok
	fmt.Fprintln(c.Stdout, url)
	if !open {
		return 0
	}
	if err := c.openPage(url); err != nil {
		fmt.Fprintf(c.Stderr, "Could not open the page in the browser (%v); open the URL above yourself\n", err)
	}
	return 0 // the printed URL is enough
}

// openWait is how long openPage gives the browser to reach the page, a cold
// start included; a variable so tests are quick.
var openWait = 15 * time.Second

// openPage opens url, which holds the token, in the browser through a file
// only the user can read (web.NewOpenFile), and returns once the page removed
// that file, so was reached, or removes it itself.
func (c *CLI) openPage(url string) error {
	file, err := web.NewOpenFile(c.Paths.State, url)
	if err != nil {
		return err
	}
	defer os.Remove(file)
	opener := c.open
	if opener == nil {
		opener = openBrowser
	}
	done := make(chan error, 1)
	go func() { done <- opener(file) }()
	for end := time.Now().Add(openWait); time.Now().Before(end); {
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		select {
		case err := <-done:
			if err != nil {
				return err
			}
			done = nil // the browser has the file, but may still be starting
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("it did not get there in %v; a Snap or Flatpak browser may not read %s", openWait, c.Paths.State)
}

// openBrowser opens file in the default browser. It may last as long as the
// browser runs.
func openBrowser(file string) error {
	return browser(file).Run()
}
