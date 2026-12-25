package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// tokenFile is the page's token's file in the state folder, debugTokenFile
// the debug MCP server's (decision 2026-12-04-debug-mcp).
const (
	tokenFile      = "web-token"
	debugTokenFile = "debug-token"
)

// Token is the page's token from stateDir's web-token, made there (32 bytes
// from crypto/rand as hex, mode 0600) when missing.
func Token(stateDir string) (string, error) { return readToken(stateDir, tokenFile, true) }

// DebugToken is the debug MCP server's token from stateDir's debug-token,
// made there as the page's when missing: asking for it turns the server on.
func DebugToken(stateDir string) (string, error) { return readToken(stateDir, debugTokenFile, true) }

// NewDebugToken replaces stateDir's debug-token with a new one.
func NewDebugToken(stateDir string) error { return makeToken(stateDir, debugTokenFile, true) }

// readToken is the token in stateDir's file, made there when missing if
// create; else a missing file is fs.ErrNotExist.
func readToken(stateDir, file string, create bool) (string, error) {
	path := filepath.Join(stateDir, file)
	b, err := os.ReadFile(path)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err := makeToken(stateDir, file, false); err != nil {
			return "", fmt.Errorf("make the token %s: %w", file, err)
		}
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	// An empty or cut-off file must never let anyone in.
	if _, err := hex.DecodeString(tok); err != nil || len(tok) != 64 {
		return "", fmt.Errorf("%s is not a token of 64 hex characters", path)
	}
	return tok, nil
}

// NewToken replaces stateDir's web-token with a new one; pages opened with
// the old token are let in no more.
func NewToken(stateDir string) error {
	return makeToken(stateDir, tokenFile, true)
}

// makeToken writes a new token to stateDir's file: renamed over it when
// replace, else linked, not renamed, so two at once never replace each
// other's and one that is there is kept.
func makeToken(stateDir, file string, replace bool) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(stateDir, file+".tmp-*") // made 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	b := make([]byte, 32)
	rand.Read(b) // never fails (Go 1.24)
	_, err = f.WriteString(hex.EncodeToString(b))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	path := filepath.Join(stateDir, file)
	if replace {
		return os.Rename(f.Name(), path)
	}
	if err := os.Link(f.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// openFiles matches the names NewOpenFile makes in the state folder.
const openFiles = "web-open-*.html"

// NewOpenFile writes a file to stateDir that sends the browser on to url, the
// page's address with its token, so that no program gets the token as an
// argument, which other users of the machine can read (decision
// 2026-12-25-web-opens-a-file). It removes any older one. guard removes the
// file once the page was reached; the caller does when it never is.
func NewOpenFile(stateDir, url string) (string, error) {
	removeOpenFiles(stateDir)
	f, err := os.CreateTemp(stateDir, openFiles) // made 0600
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(goOn(url))
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func removeOpenFiles(stateDir string) {
	names, _ := fs.Glob(os.DirFS(stateDir), openFiles) // not filepath.Glob: stateDir may hold a [
	for _, n := range names {
		os.Remove(filepath.Join(stateDir, n))
	}
}

// goOn is an HTML page that goes on to url at once, with a link for a browser
// set to block that. url is the runner's own and needs no escaping.
func goOn(url string) string {
	return `<!doctype html><html lang="en"><meta charset="utf-8"><title>` + name.Name + `</title>` +
		`<meta http-equiv="refresh" content="0;url=` + url + `"><a href="` + url + `">Open the page</a></html>` + "\n"
}

// guard lets only the user's own browser through to h (decision
// 2026-11-26-local-web-page, section Access). It reads the token on every
// request, so a replaced token file takes effect without a restart.
func guard(stateDir string, port int, h http.Handler) http.Handler {
	p := ":" + strconv.Itoa(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if !ownHost(r, p) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		tok, err := Token(stateDir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		right := func(s string) bool { return subtle.ConstantTimeCompare([]byte(s), []byte(tok)) == 1 }
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.Query().Has("token") {
			if !right(r.URL.Query().Get("token")) {
				unauthorized(w)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: name.Name, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			removeOpenFiles(stateDir)
			// A page that goes on to / itself, not a redirect: when a local file
			// started the navigation, browsers count a redirect as coming from
			// another site too and keep the Strict cookie back, a 401 (decision
			// 2026-12-25-web-opens-a-file). No referrer: it would show the token
			// to the page's scripts.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			io.WriteString(w, goOn("/"))
			return
		}
		if c, err := r.Cookie(name.Name); err != nil || !right(c.Value) {
			unauthorized(w)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			r.Header.Get("Origin") != "http://"+r.Host && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ownHost reports whether r names this machine at port p (":7420"). Any
// other Host is DNS rebinding: a foreign name that resolves to 127.0.0.1.
func ownHost(r *http.Request, p string) bool {
	return r.Host == "127.0.0.1"+p || r.Host == "localhost"+p
}

// debugGuard lets only a client that sends the debug token as a bearer
// through to h (decision 2026-12-04-debug-mcp). There is no cookie and no
// sign-in: until `debug-mcp` has made the token, every request is refused.
// It reads the token on every request, as guard does.
func debugGuard(stateDir string, port int, h http.Handler) http.Handler {
	p := ":" + strconv.Itoa(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		// A browser names the page a request comes from: another site's is
		// refused, as the MCP transport asks. An MCP client sends none.
		if o := r.Header.Get("Origin"); !ownHost(r, p) || o != "" && o != "http://"+r.Host {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		tok, err := readToken(stateDir, debugTokenFile, false)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		got, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if err != nil || !bearer || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Get the debug MCP server's token with the command: "+name.Name+" debug-mcp", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func unauthorized(w http.ResponseWriter) {
	http.Error(w, "Open this page with the command: "+name.Name+" web", http.StatusUnauthorized)
}
