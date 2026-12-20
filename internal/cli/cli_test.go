package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// No test here may use t.Parallel: keyring.MockInit replaces a global provider.

const (
	goodToken  = "runner-good"
	inUseToken = "runner-in-use" // answered 423: a runner that is online uses it
	repoURL    = "https://git.example.com/owner/Repo"
)

// instance answers a poll with goodToken's project and 401 to any other
// token, with no workspace.
func instance(t *testing.T, key, repo string) string {
	t.Helper()
	return instanceIn(t, key, repo, "")
}

// instanceIn is instance with the project in workspace; "" sends none.
func instanceIn(t *testing.T, key, repo, workspace string) string {
	t.Helper()
	ws := ""
	if workspace != "" {
		ws = `,"workspace":"` + workspace + `"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/runner/v2/poll" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") == "Bearer "+inUseToken {
			w.WriteHeader(http.StatusLocked)
			w.Write([]byte(`{"message":"In use."}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"message":"Unauthenticated."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"poll_after":30,"project":{"key":"` + key + `","name":"Web shop","repository_url":"` + repo + `","forge":"forgejo","base_branch":"main","environment":"default"` + ws + `}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// closedURL is an http URL on a port nothing listens on.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "http://" + addr
}

func newCLI(t *testing.T, stdin string) (*CLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	paths := config.Paths{Dir: dir, File: filepath.Join(dir, "config.json"), State: filepath.Join(dir, "state")}
	var out, errb bytes.Buffer
	return &CLI{
		Version: "1.2.3",
		Paths:   paths,
		Secrets: secrets.New(paths.State),
		Stdin:   strings.NewReader(stdin),
		Stdout:  &out,
		Stderr:  &errb,
		exec:    healthyDocker,
	}, &out, &errb
}

func lines(s ...string) string { return strings.Join(s, "\n") + "\n" }

func saveConfig(t *testing.T, c *CLI, ps ...config.Project) {
	t.Helper()
	cfg := &config.Config{Projects: ps}
	if err := cfg.Save(c.Paths.File); err != nil {
		t.Fatal(err)
	}
}

func projects(t *testing.T, c *CLI) []config.Project {
	t.Helper()
	cfg, err := config.Load(c.Paths.File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Projects
}

func secret(t *testing.T, c *CLI, p config.Project, k secrets.Kind) string {
	t.Helper()
	v, _, err := c.Secrets.Get(p, k)
	if errors.Is(err, secrets.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDispatch(t *testing.T) {
	tests := []struct {
		args    []string
		code    int
		stdout  string
		usageOn bool
	}{
		{[]string{"version"}, 0, name.Name + " 1.2.3\n", false},
		{[]string{}, 2, "", true},
		{[]string{"nope"}, 2, "", true},
		{[]string{"version", "x"}, 2, "", true},
		{[]string{"add", "x"}, 2, "", true},
		{[]string{"remove"}, 2, "", true},
		{[]string{"remove", "-bogus", "WEB"}, 2, "", true},
		{[]string{"run", "x"}, 2, "", true},
		{[]string{"status", "x"}, 2, "", true},
		{[]string{"logs", "x"}, 2, "", true},
		{[]string{"logs", "-n", "x"}, 2, "", true},
		{[]string{"stop", "x"}, 2, "", true},
	}
	for _, tt := range tests {
		c, out, errb := newCLI(t, "")
		if code := c.Run(tt.args); code != tt.code {
			t.Errorf("%v: code %d, want %d", tt.args, code, tt.code)
		}
		if out.String() != tt.stdout {
			t.Errorf("%v: stdout %q, want %q", tt.args, out.String(), tt.stdout)
		}
		if tt.usageOn && !strings.Contains(errb.String(), "usage:") {
			t.Errorf("%v: stderr %q lacks usage:", tt.args, errb.String())
		}
	}
	c, _, errb := newCLI(t, "")
	c.Run(nil)
	for _, cmd := range []string{"add", "remove", "run", "status", "logs", "stop", "update", "version"} {
		if !strings.Contains(errb.String(), "  "+cmd) {
			t.Errorf("usage %q does not list %s", errb.String(), cmd)
		}
	}
}

func TestMainVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main("9.9.9", []string{"version"}, strings.NewReader(""), &out, &errb); code != 0 || out.String() != name.Name+" 9.9.9\n" {
		t.Fatalf("Main = %d, %q, %q", code, out.String(), errb.String())
	}
}

func TestAddHappyPath(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	want := config.Project{LocalID: "WEB", URL: u, Key: "WEB", Repository: repoURL, Workspace: "default"}
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{want}) {
		t.Fatalf("config projects %+v, want %+v", got, want)
	}
	if v := secret(t, c, want, secrets.RunnerToken); v != goodToken {
		t.Errorf("runner token %q", v)
	}
	if v := secret(t, c, want, secrets.GitToken); v != "git-tok" {
		t.Errorf("git token %q", v)
	}
	for _, s := range []string{"WEB", "Web shop", "Stored runner token in the keychain", "Stored git token in the keychain", `see "CI secrets" in the README`, "Added WEB at " + u + "\n",
		"Web page: http://127.0.0.1:7420, open it with: " + name.Name + " web\n"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String(), "Copy model credentials") {
		t.Error("offered to copy model credentials with no other project")
	}
}

func TestAddReasksBadURL(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, errb := newCLI(t, lines("ftp://x.example.com", "not a url", "http://cinderline.example.com", u, goodToken, repoURL, "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if n := strings.Count(out.String(), "URL of the "); n != 4 {
		t.Errorf("asked the URL %d times, want 4:\n%s", n, out.String())
	}
	// Refused before the runner token is asked, so it never crosses in clear (CLR-208).
	if !strings.Contains(out.String(), `"http://cinderline.example.com" must be an absolute https URL; plain http only on localhost`) || strings.Contains(out.String(), "could not be reached") {
		t.Errorf("plain http URL not refused before it was contacted:\n%s", out.String())
	}
}

func TestAddReasksRejectedToken(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, errb := newCLI(t, lines(u, "", "bad-token", goodToken, repoURL, "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "rejected") {
		t.Errorf("stdout does not say the token was rejected:\n%s", out.String())
	}
	if n := strings.Count(out.String(), "Runner token"); n != 3 {
		t.Errorf("asked the token %d times, want 3", n)
	}
	p := config.Project{Workspace: "default", URL: u, Key: "WEB"}
	if v := secret(t, c, p, secrets.RunnerToken); v != goodToken {
		t.Errorf("runner token %q, want the good one", v)
	}
}

// CLR-375: a token in use is explained and asked again, not the URL, and
// nothing is stored.
func TestAddReasksTokenInUse(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, _ := newCLI(t, lines(u, inUseToken))
	if code := c.Run([]string{"add"}); code == 0 {
		t.Fatal("add ended well with only a token in use")
	}
	if !strings.Contains(out.String(), manage.ErrTokenInUse.Error()+".") {
		t.Errorf("stdout does not explain the token in use:\n%s", out.String())
	}
	if t1, u1 := strings.Count(out.String(), "Runner token"), strings.Count(out.String(), "URL of the "); t1 != 2 || u1 != 1 {
		t.Errorf("asked the token %d and the URL %d times, want 2 and 1:\n%s", t1, u1, out.String())
	}
	if got := projects(t, c); len(got) != 0 {
		t.Errorf("projects %+v, want none", got)
	}
	if v := secret(t, c, config.Project{Workspace: "default", URL: u, Key: "WEB"}, secrets.RunnerToken); v != "" {
		t.Errorf("stored runner token %q", v)
	}
}

func TestAddUnreachableURLGoesBackToURL(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	// The token typed with the unreachable URL is kept and retried with the next URL.
	c, out, errb := newCLI(t, lines(closedURL(t), goodToken, u, repoURL, "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q\n%s", code, errb.String(), out.String())
	}
	if !strings.Contains(out.String(), "could not be reached") {
		t.Errorf("stdout does not say unreachable:\n%s", out.String())
	}
	if n := strings.Count(out.String(), "Runner token"); n != 1 {
		t.Errorf("asked the token %d times, want 1", n)
	}
	if got := projects(t, c); len(got) != 1 || got[0].URL != u {
		t.Errorf("projects %+v", got)
	}
}

// CLR-392: the repository is typed, never offered or compared with the
// instance's, and the forge is asked after it, Enter telling it from the host.
func TestAddRepository(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, errb := newCLI(t, lines(u, goodToken,
		"", "not a url", "ssh://git@GIT.example.com:2222/owner/repo.git/", "https://code.example.org/owner/other.git/", "gitea", "bitbucket", "gitlab", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if strings.Contains(out.String(), repoURL) {
		t.Errorf("offered the instance's repository:\n%s", out.String())
	}
	for s, n := range map[string]int{"a repository is needed": 1, "must be an https URL": 2, `forge "gitea" must be`: 1, "Bitbucket Cloud": 1,
		"Forge (github, gitlab, forgejo, bitbucket) [Enter for forgejo, from the host]: ": 3} {
		if got := strings.Count(out.String(), s); got != n {
			t.Errorf("%q %d times, want %d:\n%s", s, got, n, out.String())
		}
	}
	if got := projects(t, c); len(got) != 1 || got[0].Repository != "https://code.example.org/owner/other.git/" || got[0].Forge != "gitlab" {
		t.Errorf("projects %+v", got)
	}
}

// CLR-478: "none" at the repository prompt, or -no-repository, adds the
// project without a repository, asking no forge and no git token, and the
// config loads again.
func TestAddWithoutRepository(t *testing.T) {
	for _, tt := range []struct {
		args  []string
		input []string
	}{
		{[]string{"add"}, []string{"None"}},
		{[]string{"add", "-no-repository"}, nil},
	} {
		u := instance(t, "WEB", repoURL)
		c, out, errb := newCLI(t, lines(append([]string{u, goodToken}, tt.input...)...))
		if code := c.Run(tt.args); code != 0 {
			t.Fatalf("%v: code %d, stderr %q", tt.args, code, errb.String())
		}
		want := config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", NoRepository: true}
		if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{want}) {
			t.Errorf("%v: config projects %+v, want %+v", tt.args, got, want)
		}
		if v := secret(t, c, want, secrets.GitToken); v != "" {
			t.Errorf("%v: git token %q", tt.args, v)
		}
		for _, s := range []string{"Forge (", "Git token", "git token", "CI secrets"} {
			if strings.Contains(out.String(), s) {
				t.Errorf("%v: stdout has %q:\n%s", tt.args, s, out.String())
			}
		}
		if asked := strings.Contains(out.String(), "Repository ["); asked != (tt.input != nil) {
			t.Errorf("%v: repository asked %v:\n%s", tt.args, asked, out.String())
		}
		if !strings.Contains(out.String(), "WEB has no repository") || !strings.Contains(out.String(), "Added WEB at "+u+"\n") {
			t.Errorf("%v: stdout:\n%s", tt.args, out.String())
		}
	}
}

func TestAddRepositoryWithoutProjectRepository(t *testing.T) {
	u := instance(t, "WEB", "")
	c, out, errb := newCLI(t, lines(u, goodToken, "https://github.com/x/y", "", "git-tok"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "[Enter for github, from the host]") {
		t.Errorf("stdout:\n%s", out.String())
	}
	if got := projects(t, c); len(got) != 1 || got[0].Repository != "https://github.com/x/y" || got[0].Forge != "" {
		t.Errorf("projects %+v", got)
	}
}

func TestAddEOFStoresNothing(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	for _, in := range []string{"", lines(u), lines(u, goodToken), lines(u, goodToken, ""), lines(u, goodToken, repoURL), lines(u, goodToken, repoURL, "")} {
		c, _, errb := newCLI(t, in)
		if code := c.Run([]string{"add"}); code != 1 {
			t.Errorf("%q: code %d, want 1", in, code)
		}
		if errb.Len() == 0 {
			t.Errorf("%q: no error on stderr", in)
		}
		if got := projects(t, c); got != nil {
			t.Errorf("%q: config written: %+v", in, got)
		}
		if v := secret(t, c, config.Project{Workspace: "default", URL: u, Key: "WEB"}, secrets.RunnerToken); v != "" {
			t.Errorf("%q: runner token stored", in)
		}
	}
}

// CSR-97: one key in two workspaces on one URL are two projects, with their own Docker names and secrets.
func TestAddSameKeyInAnotherWorkspace(t *testing.T) {
	u := instanceIn(t, "WEB", repoURL, "beta")
	c, out, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
	acme := config.Project{URL: u, Key: "WEB", Repository: repoURL, Workspace: "acme"}
	saveConfig(t, c, acme)
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q\n%s", code, errb.String(), out.String())
	}
	beta := config.Project{LocalID: "beta-WEB", URL: u, Key: "WEB", Repository: repoURL, Workspace: "beta"}
	acme.LocalID = "acme-WEB" // Load pins it
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{acme, beta}) {
		t.Fatalf("projects %+v", got)
	}
	if secret(t, c, beta, secrets.RunnerToken) != goodToken || secret(t, c, acme, secrets.RunnerToken) != "" {
		t.Error("the token went to the wrong workspace's entry")
	}
	if !strings.Contains(out.String(), "Added WEB in workspace beta at "+u) {
		t.Errorf("stdout %q", out.String())
	}
}

// CSR-97: the same URL, workspace and key is refused, pointing at the entry.
func TestAddRefusesSameTriple(t *testing.T) {
	for _, existing := range []string{"acme"} {
		u := instanceIn(t, "WEB", repoURL, "acme")
		c, _, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
		saveConfig(t, c, config.Project{URL: u, Key: "WEB", Repository: repoURL, Workspace: existing})
		if code := c.Run([]string{"add"}); code != 1 {
			t.Fatalf("existing workspace %q: code %d, want 1", existing, code)
		}
		if !strings.Contains(errb.String(), "WEB at "+u+" is already added") || !strings.Contains(errb.String(), name.Name+" remove") {
			t.Errorf("existing workspace %q: stderr %q", existing, errb.String())
		}
		if len(projects(t, c)) != 1 {
			t.Errorf("existing workspace %q: config changed", existing)
		}
	}
}

// Two projects with one key would share their Docker volumes (decision 2026-11-11-audit-fixes).
func TestAddRefusesSameKeyOnAnotherInstance(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, _, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
	saveConfig(t, c, config.Project{Workspace: "default", URL: "https://other.example.com", Key: "WEB", Repository: repoURL})
	if code := c.Run([]string{"add"}); code != 1 {
		t.Fatalf("code %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "WEB at https://other.example.com already names its Docker volumes and secrets WEB") {
		t.Errorf("stderr %q", errb.String())
	}
	if got := projects(t, c); len(got) != 1 {
		t.Errorf("config = %+v, want only the first project", got)
	}
}

func TestAddRefusesExistingProject(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, _, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
	existing := config.Project{Workspace: "default", URL: u, Key: "WEB", Repository: repoURL}
	saveConfig(t, c, existing)
	if code := c.Run([]string{"add"}); code != 1 {
		t.Fatalf("code %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "already added") || !strings.Contains(errb.String(), name.Name+" remove") {
		t.Errorf("stderr %q", errb.String())
	}
	if v := secret(t, c, existing, secrets.RunnerToken); v != "" {
		t.Error("runner token stored")
	}
}

func TestAddCopiesModelCredentials(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	other := config.Project{Workspace: "default", URL: "https://other.example.com", Key: "API", Repository: "https://git.example.com/o/api"}
	empty := config.Project{Workspace: "default", URL: "https://other.example.com", Key: "DOCS", Repository: "https://git.example.com/o/docs"}

	c, out, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok", "7", "x", "1"))
	saveConfig(t, c, other, empty)
	if _, err := c.Secrets.Set(other, secrets.AnthropicCredential, "sk-ant"); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"1. API at https://other.example.com", "2. DOCS at https://other.example.com", "Copied model credentials from API"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if n := strings.Count(out.String(), "Copy model credentials"); n != 3 {
		t.Errorf("asked %d times, want 3", n)
	}
	if v := secret(t, c, config.Project{Workspace: "default", URL: u, Key: "WEB"}, secrets.AnthropicCredential); v != "sk-ant" {
		t.Errorf("anthropic credential %q", v)
	}

	c, out, errb = newCLI(t, lines(u, goodToken, repoURL, "", "git-tok", "2"))
	saveConfig(t, c, other, empty)
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "DOCS at https://other.example.com holds no model credentials") {
		t.Errorf("stdout:\n%s", out.String())
	}
	if got := projects(t, c); len(got) != 3 {
		t.Errorf("projects %+v", got)
	}

	// EOF at the copy question means none; the project stays added.
	c, _, errb = newCLI(t, lines(u, goodToken, repoURL, "", "git-tok"))
	saveConfig(t, c, other)
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestRemove(t *testing.T) {
	a := config.Project{LocalID: "WEB", Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/a"}
	b := config.Project{LocalID: "WEB", Workspace: "default", URL: "https://b.example.com", Key: "WEB", Repository: "https://git.example.com/o/b"}
	api := config.Project{LocalID: "API", Workspace: "default", URL: "https://a.example.com", Key: "API", Repository: "https://git.example.com/o/api"}
	kinds := []secrets.Kind{secrets.RunnerToken, secrets.GitToken, secrets.AnthropicCredential, secrets.OpenRouterKey, secrets.OpenAIKey, secrets.GeminiKey}
	setup := func() (*CLI, *bytes.Buffer, *bytes.Buffer) {
		c, out, errb := newCLI(t, "")
		saveConfig(t, c, a, b, api)
		for _, p := range []config.Project{a, b, api} {
			for _, k := range kinds {
				if _, err := c.Secrets.Set(p, k, "v"); err != nil {
					t.Fatal(err)
				}
			}
		}
		return c, out, errb
	}

	c, out, errb := setup()
	d := &fakeDocker{lists: map[string]string{"docker volume ls --quiet --filter label=cinderline.project=API": "cinderline-API-repo\ncinderline-API-state-claude\n"}}
	c.exec = d.exec
	notes := run.PausedDir(c.Paths.State, api)
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"remove", "API"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if out.String() != "Removed API at https://a.example.com\n" || errb.Len() != 0 {
		t.Errorf("stdout %q, stderr %q", out.String(), errb.String())
	}
	// Its volumes hold the clones and the clients' sign-ins (decision 2026-11-11-audit-fixes).
	if want := []string{"docker", "volume", "rm", "--force", "cinderline-API-repo", "cinderline-API-state-claude"}; len(d.calls) != 4 || !reflect.DeepEqual(d.calls[3], want) {
		t.Errorf("docker calls %q, want three lists and %q", d.calls, want)
	}
	// The runner's sign-in has no project label: remove never names it.
	if strings.Contains(fmt.Sprint(d.calls), client.LoginVolume("", "")) {
		t.Errorf("docker calls %q touch the runner's sign-in", d.calls)
	}
	if _, err := os.Stat(notes); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("paused notes: %v, want removed", err)
	}
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{a, b}) {
		t.Errorf("projects %+v", got)
	}
	for _, k := range kinds {
		if secret(t, c, api, k) != "" {
			t.Errorf("%s of API not deleted", k)
		}
		if secret(t, c, a, k) == "" {
			t.Errorf("%s of WEB at a deleted", k)
		}
	}

	c, _, errb = setup()
	if code := c.Run([]string{"remove", "NOPE"}); code != 1 || !strings.Contains(errb.String(), "NOPE") {
		t.Errorf("unknown key: code %d, stderr %q", code, errb.String())
	}

	// A namesake on another instance still uses the Docker names; a failing docker only warns.
	c, _, errb = setup()
	d = &fakeDocker{fail: errors.New("docker down")}
	c.exec = d.exec
	if code := c.Run([]string{"remove", "-url", "https://a.example.com", "WEB"}); code != 0 || len(d.calls) != 0 {
		t.Errorf("shared key: code %d, docker calls %q, stderr %q", code, d.calls, errb.String())
	}
	if code := c.Run([]string{"remove", "API"}); code != 0 || !strings.Contains(errb.String(), "docker down") || len(projects(t, c)) != 1 {
		t.Errorf("docker down: code %d, stderr %q", code, errb.String())
	}

	c, _, errb = setup()
	if code := c.Run([]string{"remove", "WEB"}); code != 1 || !strings.Contains(errb.String(), "-url") {
		t.Errorf("ambiguous key: code %d, stderr %q", code, errb.String())
	}
	if len(projects(t, c)) != 3 {
		t.Error("ambiguous remove changed the config")
	}

	c, _, errb = setup()
	if code := c.Run([]string{"remove", "-url", "https://b.example.com/", "WEB"}); code != 0 {
		t.Fatalf("with -url: code %d, stderr %q", code, errb.String())
	}
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{a, api}) {
		t.Errorf("projects %+v", got)
	}
	if secret(t, c, b, secrets.RunnerToken) != "" || secret(t, c, a, secrets.RunnerToken) == "" {
		t.Error("removed the wrong project's secrets")
	}

	c, _, errb = setup()
	if code := c.Run([]string{"remove", "-url", "https://c.example.com", "WEB"}); code != 1 {
		t.Errorf("unknown url: code %d, stderr %q", code, errb.String())
	}
}

// CLR-233: remove saves the config before it deletes the secrets, so a
// failed save leaves the project as it was, tokens included.
func TestRemoveKeepsSecretsWhenSaveFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	p := config.Project{LocalID: "API", Workspace: "default", URL: "https://a.example.com", Key: "API", Repository: "https://git.example.com/o/api"}
	c, _, errb := newCLI(t, "")
	saveConfig(t, c, p)
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, err := c.Secrets.Set(p, k, "v"); err != nil {
			t.Fatal(err)
		}
	}
	c.exec = (&fakeDocker{}).exec
	// The secrets file is in the state folder, which stays writable.
	if err := os.Chmod(c.Paths.Dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(c.Paths.Dir, 0o700) })
	if code := c.Run([]string{"remove", "API"}); code != 1 || !strings.Contains(errb.String(), "permission denied") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{p}) {
		t.Errorf("projects %+v", got)
	}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if secret(t, c, p, k) == "" {
			t.Errorf("%s deleted though the config was not saved", k)
		}
	}
}

// CSR-97: commands that take a project key choose between namesakes in two
// workspaces with -workspace, and remove deletes only that workspace's Docker
// resources, by its own label.
func TestRemoveWithWorkspace(t *testing.T) {
	acme := config.Project{LocalID: "acme-WEB", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/a", Workspace: "acme"}
	beta := acme
	beta.LocalID, beta.Workspace = "beta-WEB", "beta"
	c, _, errb := newCLI(t, "")
	saveConfig(t, c, acme, beta)
	for _, p := range []config.Project{acme, beta} {
		if _, err := c.Secrets.Set(p, secrets.RunnerToken, "v"); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run([]string{"remove", "WEB"}); code != 1 || !strings.Contains(errb.String(), "-workspace") {
		t.Errorf("ambiguous key: code %d, stderr %q", code, errb.String())
	}
	d := &fakeDocker{}
	c.exec = d.exec
	if code := c.Run([]string{"remove", "-workspace", "beta", "WEB"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if got := projects(t, c); !reflect.DeepEqual(got, []config.Project{acme}) {
		t.Errorf("projects %+v", got)
	}
	if secret(t, c, acme, secrets.RunnerToken) == "" || secret(t, c, beta, secrets.RunnerToken) != "" {
		t.Error("removed the wrong workspace's secrets")
	}
	if want := "docker ps --all --quiet --filter label=cinderline.project=beta-WEB"; len(d.calls) == 0 || strings.Join(d.calls[0], " ") != want {
		t.Errorf("docker calls %q, want first %q", d.calls, want)
	}
}
