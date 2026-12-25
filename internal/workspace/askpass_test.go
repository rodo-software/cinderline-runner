package workspace

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// The git token goes only to the repository's own host (decision
// 2026-12-25-git-token-own-host). These run the helper's real scripts with
// the machine's sh and git, against local servers.

// hostHelper is an Exec that runs a git container's command on the host:
// its -e flags as the environment, and the mounts, the working folder and
// /tmp/askpass in a folder of the test.
func hostHelper(t *testing.T) Exec {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	inDir := strings.NewReplacer("/tmp/askpass", filepath.Join(dir, "askpass"))
	return func(ctx context.Context, env []string, argv ...string) (string, error) {
		i := slices.Index(argv, GitImage)
		if i < 0 { // docker volume
			return "", nil
		}
		env = append(slices.Clone(env), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "NO_PROXY=*", "no_proxy=*")
		for k, a := range argv[:i] {
			if a == "-e" && strings.Contains(argv[k+1], "=") {
				env = append(env, inDir.Replace(argv[k+1]))
			}
		}
		args := []string{"sh", "-c", `cd "$0" && exec "$@"`, dir, "sh"}
		for _, a := range argv[i+1:] {
			if a == RepoPath {
				a = filepath.Join(dir, "repo")
			}
			args = append(args, inDir.Replace(a))
		}
		return RunCommand(ctx, env, args...)
	}
}

// tokenForge serves a repository at /new/r.git to the token only, and
// redirects /old/ to /new/ on itself. asked counts the requests that came
// with any credential.
func tokenForge(t *testing.T) (srv *httptest.Server, asked *atomic.Int32) {
	t.Helper()
	root := t.TempDir()
	sh(t, root, `git init --quiet -b main src && cd src && git commit --quiet --allow-empty -m c && cd .. &&
git clone --quiet --bare src r.git && git -C r.git update-server-info`)
	asked = new(atomic.Int32)
	files := http.StripPrefix("/new", http.FileServer(http.Dir(root)))
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			asked.Add(1)
		}
		if rest, ok := strings.CutPrefix(r.URL.RequestURI(), "/old/"); ok {
			http.Redirect(w, r, "http://"+r.Host+"/new/"+rest, http.StatusMovedPermanently)
			return
		}
		if user, password, _ := r.BasicAuth(); user != "x-token-auth" || password != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, asked
}

// tokenUses are the ways the token reaches git, for the repository at url.
var tokenUses = map[string]func(x Exec, url string) error{
	"project": func(x Exec, url string) error {
		return (&Docker{Project: "CSR", Repository: url, Token: token, Exec: x, Logger: slog.New(slog.DiscardHandler)}).Fetch(context.Background())
	},
	"extra": func(x Exec, url string) error {
		return FetchExtras(context.Background(), x, slog.New(slog.DiscardHandler), "CSR", "CSR-1", ExtraPath, []Extra{{Name: "lib", URL: url, Token: token}})["lib"]
	},
	"extra check": func(x Exec, url string) error {
		return LsRemote(context.Background(), x, slog.New(slog.DiscardHandler), "CSR", url, "", token)
	},
}

func TestTokenNeverFollowsARedirectToAnotherHost(t *testing.T) {
	for use, run := range tokenUses {
		t.Run(use, func(t *testing.T) {
			x := hostHelper(t)
			other, asked := tokenForge(t)
			old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusMovedPermanently)
			}))
			defer old.Close()
			err := run(x, old.URL+"/new/r.git")
			if err == nil {
				t.Fatal("no error")
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("the other host got a credential %d times", n)
			}
			ce, ok := err.(*CommandError)
			if !ok {
				t.Fatalf("error %T: %v", err, err)
			}
			for _, want := range []string{old.URL + " sent git to " + other.URL, "change the repository's address"} {
				if !strings.Contains(ce.Output, want) {
					t.Errorf("output lacks %q:\n%s", want, ce.Output)
				}
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("the error holds the token: %v", err)
			}
		})
	}
}

func TestTokenFollowsARedirectOnTheSameHost(t *testing.T) {
	for use, run := range tokenUses {
		if use == "extra" {
			continue // its shallow fetch needs more than a file server; "extra check" signs in the same way
		}
		t.Run(use, func(t *testing.T) {
			x := hostHelper(t)
			forge, asked := tokenForge(t)
			if err := run(x, forge.URL+"/old/r.git"); err != nil {
				t.Fatal(err)
			}
			if asked.Load() == 0 {
				t.Error("the forge never got the token")
			}
		})
	}
}

// What git asks, in its own words, and whether the askpass answers it.
func TestAskpassAnswersOnlyTheRepositorysHost(t *testing.T) {
	const repo = "https://Forge.example.com/o/r.git"
	for _, tt := range []struct {
		repository, prompt, want string // want "": refused
	}{
		{repo, "Username for 'https://forge.example.com': ", "x-token-auth"},
		{repo, "Password for 'https://x-token-auth@forge.example.com': ", token},
		{repo, "Password for 'https://x-token-auth@FORGE.example.com:443': ", token},
		{"https://forge.example.com:443/o/r", "Password for 'https://x-token-auth@forge.example.com': ", token},
		{"https://forge.example.com:8443/o/r", "Password for 'https://x-token-auth@forge.example.com:8443': ", token},
		{"https://[::1]:8443/o/r", "Password for 'https://x-token-auth@[::1]:8443': ", token},
		{"https://münchen.example/o/r", "Password for 'https://x-token-auth@m%C3%BCnchen.example': ", token}, // as git 2.54 writes it

		{repo, "Username for 'https://evil.net': ", ""},
		{repo, "Password for 'https://x-token-auth@evil.net': ", ""},
		{repo, "Password for 'https://x-token-auth@forge.example.com.evil.net': ", ""},
		{repo, "Password for 'https://x-token-auth@evil-forge.example.com': ", ""},
		{repo, "Password for 'https://x-token-auth@forge.example.com:8443': ", ""},
		{"https://forge.example.com:8443/o/r", "Password for 'https://x-token-auth@forge.example.com': ", ""},
		{repo, "Password for 'http://x-token-auth@forge.example.com': ", ""},
		{repo, "Password for 'http://x-token-auth@forge.example.com:443': ", ""},
		{repo, "Password for 'https://forge.example.com@evil.net': ", ""},
		{repo, "Username for 'https://evil.net@forge.example.com': ", ""},
		{repo, "Password for 'https://x-token-auth@evil.net@forge.example.com': ", ""},
		{repo, "Password for 'https://x-token-auth@evil.net/https://forge.example.com': ", ""},
		{repo, "Password: ", ""},
		{"", "Password for 'https://x-token-auth@forge.example.com': ", ""},
		{"", "Password: ", ""},
	} {
		x := hostHelper(t)
		argv := append([]string{"docker", "run"}, tokenFlags(tt.repository)...)
		argv = append(argv, "--entrypoint", "sh", GitImage, "-c", askpassScript, "sh", "sh", "-c", `"$GIT_ASKPASS" "$1"`, "sh", tt.prompt)
		out, err := x(context.Background(), []string{"GIT_TOKEN=" + token}, argv...)
		if got := strings.TrimSuffix(out, "\n"); got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("repository %q, %q: answered %q, %v; want %q", tt.repository, tt.prompt, got, err, tt.want)
		}
	}
}
