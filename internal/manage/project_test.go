package manage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

const gitToken = "git-token-of-the-new-project"

// addSetup is a runner with the projects ps in config.json, none for no
// file, and its secrets.
func addSetup(t *testing.T, ps ...config.Project) (config.Paths, *secrets.Secrets) {
	t.Helper()
	keyring.MockInit()
	p := paths(t)
	p.State = p.Dir
	if len(ps) > 0 {
		if err := (&config.Config{Projects: ps}).Save(p.File); err != nil {
			t.Fatal(err)
		}
	}
	return p, secrets.New(p.State)
}

// setupCode stores a setup code for the app at url, without the https check
// MakeSetupCode does.
func setupCode(t *testing.T, sec *secrets.Secrets, url string) SetupCode {
	t.Helper()
	sc := SetupCode{Code: "cls_test", URL: url, ExpiresAt: time.Now().Add(time.Hour)}
	v, _ := json.Marshal(sc)
	if _, err := sec.Set(secrets.Runner, secrets.SetupCode, string(v)); err != nil {
		t.Fatal(err)
	}
	return sc
}

// loadProjects is config.json's projects, none without the file.
func loadProjects(t *testing.T, p config.Paths) []config.Project {
	t.Helper()
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Projects
}

func addProject(p config.Paths, sec *secrets.Secrets, in NewProject) error {
	_, _, err := AddProject(context.Background(), p, sec, "test", in)
	return err
}

// noTokens fails the test when an error text holds a token or either is stored for w.
func noTokens(t *testing.T, what string, err error, sec *secrets.Secrets, w config.Project, tokens ...string) {
	t.Helper()
	for _, tok := range tokens {
		if err != nil && tok != "" && strings.Contains(err.Error(), tok) {
			t.Errorf("%s: the error holds a token: %v", what, err)
		}
	}
	if stored(t, sec, w, secrets.RunnerToken) != "" || stored(t, sec, w, secrets.GitToken) != "" {
		t.Errorf("%s: a token was stored", what)
	}
}

// CLR-301: AddProject adds the instance's project with the repository typed
// and stores both tokens. CLR-392: the repository is never compared with
// the instance's, and the forge typed is kept.
func TestAddProject(t *testing.T) {
	u := instance(t, "default")
	p, sec := addSetup(t)
	got, stores, err := AddProject(context.Background(), p, sec, "test", NewProject{URL: u + "/", RunnerToken: goodToken, Repository: "https://code.example.org/team/shop", Forge: "gitlab", GitToken: gitToken})
	if err != nil {
		t.Fatal(err)
	}
	want := config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", Repository: "https://code.example.org/team/shop", Forge: "gitlab"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(load(t, p).Projects, []config.Project{want}) {
		t.Errorf("added %+v, config %+v; want %+v", got, load(t, p).Projects, want)
	}
	if stores != [2]secrets.Store{secrets.Keychain, secrets.Keychain} {
		t.Errorf("stores %v", stores)
	}
	if stored(t, sec, want, secrets.RunnerToken) != goodToken || stored(t, sec, want, secrets.GitToken) != gitToken {
		t.Error("tokens not stored")
	}

	// The same repository typed another way, next to a project at another instance.
	u2 := instance(t, "beta")
	if err := addProject(p, sec, NewProject{URL: u2, RunnerToken: goodToken, Repository: "https://GIT.example.com/o/web.git", GitToken: gitToken}); err != nil {
		t.Fatal(err)
	}
	if ps := load(t, p).Projects; len(ps) != 2 || ps[1].Repository != "https://GIT.example.com/o/web.git" || ps[1].Workspace != "beta" {
		t.Errorf("projects %+v", ps)
	}
}

// CLR-478: a project added without a repository is saved as such, with
// only its runner token, and config.json loads again.
func TestAddProjectWithoutRepository(t *testing.T) {
	u := instance(t, "default")
	p, sec := addSetup(t)
	got, stores, err := AddProject(context.Background(), p, sec, "test", NewProject{URL: u, RunnerToken: goodToken, NoRepository: true})
	if err != nil {
		t.Fatal(err)
	}
	want := config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", NoRepository: true}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(load(t, p).Projects, []config.Project{want}) {
		t.Errorf("added %+v, config %+v; want %+v", got, load(t, p).Projects, want)
	}
	if stores != [2]secrets.Store{secrets.Keychain, ""} || stored(t, sec, want, secrets.RunnerToken) != goodToken || stored(t, sec, want, secrets.GitToken) != "" {
		t.Errorf("stores %v", stores)
	}
	refused(t, "forge", SetForge(p, Project{Key: "WEB"}, "github"), "WEB has no repository, so no forge")
	ks, err := ListKeys(sec, want)
	if err != nil || len(ks) == 0 || slices.ContainsFunc(ks, func(k KeyInfo) bool { return k.Kind == string(secrets.GitToken) }) {
		t.Errorf("keys %+v, %v; want no git token", ks, err)
	}
	if _, err := RemoveProject(p, Project{Key: "WEB"}); err != nil || len(loadProjects(t, p)) != 0 {
		t.Errorf("remove: %v, projects %+v", err, loadProjects(t, p))
	}
}

// CLR-301: each refused answer is Refused with add's text, in add's order,
// and stores nothing; no error holds a token.
func TestAddProjectRefuses(t *testing.T) {
	var polls int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { polls++ }))
	t.Cleanup(srv.Close)
	u := instance(t, "default")
	existing := web
	existing.URL = u
	w := config.Project{URL: u, Key: "WEB", Workspace: "default"}
	for _, tt := range []struct {
		what string
		in   NewProject
		ps   []config.Project
		want string
	}{
		// Refused by the URL's own check, not by "could not be reached": the token is never sent (decision 2026-11-19-https-instance).
		{"plain http", NewProject{URL: "http://cinderline.example.com", RunnerToken: goodToken, GitToken: gitToken}, nil, `"http://cinderline.example.com" must be an absolute https URL; plain http only on localhost`},
		{"not a URL", NewProject{URL: "not a url", RunnerToken: goodToken, GitToken: gitToken}, nil, `"not a url" must be an absolute https URL`},
		// srv counts the request an empty token must not make.
		{"no runner token", NewProject{URL: srv.URL, GitToken: gitToken}, nil, "a runner token is needed"},
		{"wrong token", NewProject{URL: u, RunnerToken: "wrong-token-of-sixteen", GitToken: gitToken}, nil, "the instance rejected this runner token"},
		{"duplicate", NewProject{URL: u, RunnerToken: goodToken, GitToken: gitToken}, []config.Project{existing}, "WEB at " + u + " is already added, in workspace default; run `"},
		{"same ID elsewhere", NewProject{URL: u, RunnerToken: goodToken, GitToken: gitToken}, []config.Project{web}, "WEB at https://a.example.com already names its Docker volumes and secrets WEB"},
		{"no repository", NewProject{URL: u, RunnerToken: goodToken, GitToken: gitToken}, nil, "a repository is needed"},
		{"repository not https", NewProject{URL: u, RunnerToken: goodToken, Repository: "ssh://git@git.example.com/o/web", GitToken: gitToken}, nil, "must be an https URL"},
		{"unknown forge", NewProject{URL: u, RunnerToken: goodToken, Repository: "https://git.example.com/o/web", Forge: "gitea", GitToken: gitToken}, nil, `forge "gitea" must be github, gitlab, forgejo, bitbucket`},
		{"bitbucket elsewhere", NewProject{URL: u, RunnerToken: goodToken, Repository: "https://git.example.com/o/web", Forge: "bitbucket", GitToken: gitToken}, nil, "is not on Bitbucket Cloud"},
		{"no git token", NewProject{URL: u, RunnerToken: goodToken, Repository: "https://git.example.com/o/web"}, nil, "a git token is needed"},
		// CLR-478: without a repository, none of the three is taken.
		{"no repository but one", NewProject{URL: u, RunnerToken: goodToken, NoRepository: true, Repository: "https://git.example.com/o/web"}, nil, "a project without a repository takes no repository"},
		{"no repository but a forge", NewProject{URL: u, RunnerToken: goodToken, NoRepository: true, Forge: "github"}, nil, "a project without a repository takes no repository"},
		{"no repository but a git token", NewProject{URL: u, RunnerToken: goodToken, NoRepository: true, GitToken: gitToken}, nil, "a project without a repository takes no repository"},
	} {
		p, sec := addSetup(t, tt.ps...)
		err := addProject(p, sec, tt.in)
		refused(t, tt.what, err, tt.want)
		noTokens(t, tt.what, err, sec, w, goodToken, gitToken, tt.in.RunnerToken)
		if n := len(loadProjects(t, p)); n != len(tt.ps) {
			t.Errorf("%s: %d projects in the config, want %d", tt.what, n, len(tt.ps))
		}
	}
	if polls != 0 {
		t.Errorf("%d requests to an instance before its URL and token were checked", polls)
	}
}

// CLR-539: a key Docker names cannot hold is refused, at the address, whose
// answer it is; what the app gives keys today is not.
func TestEntryChecksTheKey(t *testing.T) {
	for _, key := range []string{"A,x", "A:b", "A/b", "-A", "A.b", "A\n", ""} {
		_, err := Entry(&config.Config{}, "https://a.example.com", cinderline.Project{Key: key})
		var f Field
		refused(t, key, err, "a key must be letters, digits, - and _")
		if !errors.As(err, &f) || f.Name != "url" || refusalCode(err) != codeRunnerTokenRefused {
			t.Errorf("%q: %v, want it at url", key, err)
		}
	}
	if p, err := Entry(&config.Config{}, "https://a.example.com", cinderline.Project{Key: "WEB"}); err != nil || p.ID() != "WEB" {
		t.Errorf("WEB: %+v, %v", p, err)
	}
}

// CLR-301: a refused token is ErrTokenRejected, so add asks it again; an
// instance that answers anything else is refused too, so add asks the URL
// again, and its error does not hold the token it echoes.
func TestAddProjectInstanceErrors(t *testing.T) {
	p, sec := addSetup(t)
	if err := addProject(p, sec, NewProject{URL: instance(t, "default"), RunnerToken: "wrong-token-of-sixteen", GitToken: gitToken}); !errors.Is(err, ErrTokenRejected) {
		t.Errorf("wrong token: %v, want ErrTokenRejected", err)
	}
	// CLR-375: a 423 is told by its status, not by the message, and stays at the token.
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusLocked)
		w.Write([]byte(`{"message":"could not be reached"}`))
	}))
	t.Cleanup(locked.Close)
	var f Field
	if err := addProject(p, sec, NewProject{URL: locked.URL, RunnerToken: goodToken, GitToken: gitToken}); !errors.Is(err, ErrTokenInUse) || !errors.As(err, &f) || f.Name != "runner_token" || !errors.As(err, new(Refused)) {
		t.Errorf("token in use: %v, want ErrTokenInUse at runner_token", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"message":"broken for ` + r.Header.Get("Authorization") + `"}`))
	}))
	t.Cleanup(srv.Close)
	err := addProject(p, sec, NewProject{URL: srv.URL, RunnerToken: goodToken, GitToken: gitToken})
	refused(t, "not an instance", err, srv.URL+" could not be reached as a cinderline instance: ")
	if errors.Is(err, ErrTokenRejected) || strings.Contains(err.Error(), goodToken) {
		t.Errorf("not an instance: %v", err)
	}
}

// CLR-301: a token that cannot be stored undoes the add: no project, no token.
func TestAddProjectUndoesAFailedStore(t *testing.T) {
	u := instance(t, "default")
	api := config.Project{Workspace: "default", URL: "https://b.example.com", Key: "API", Repository: "https://git.example.com/o/api"}
	p, sec := addSetup(t, api)
	err := addProject(p, sec, NewProject{URL: u, RunnerToken: goodToken, Repository: "https://git.example.com/o/web", GitToken: strings.Repeat("g", secrets.MaxSecretBytes+1)})
	if err == nil || !strings.Contains(err.Error(), "the limit is") {
		t.Fatalf("err %v", err)
	}
	if ps := load(t, p).Projects; len(ps) != 1 || ps[0].Key != "API" {
		t.Errorf("projects %+v, want only the one before", ps)
	}
	noTokens(t, "undo", nil, sec, config.Project{URL: u, Key: "WEB", Workspace: "default"})
}

// CLR-392: SetForge sets and clears a project's forge, refusing a kind
// config.json does not take or one its repository cannot be on; TakeForge
// sets it only while the project has none.
func TestSetAndTakeForge(t *testing.T) {
	p := twoWEBs(t)
	api := Project{Key: "API"}
	forgeOf := func() string { t.Helper(); return load(t, p).Projects[2].Forge }
	if err := SetForge(p, api, "gitlab"); err != nil || forgeOf() != "gitlab" {
		t.Fatalf("set: %v, forge %q", err, forgeOf())
	}
	refused(t, "unknown", SetForge(p, api, "gitea"), `forge "gitea" must be`)
	refused(t, "bitbucket elsewhere", SetForge(p, api, "bitbucket"), "Bitbucket Cloud")
	refused(t, "no project", SetForge(p, Project{}, "github"), "project")
	if err := TakeForge(p, api, "github"); err != nil || forgeOf() != "gitlab" {
		t.Errorf("take over a set forge: %v, forge %q; want gitlab kept", err, forgeOf())
	}
	if err := SetForge(p, api, ""); err != nil || forgeOf() != "" {
		t.Fatalf("clear: %v, forge %q", err, forgeOf())
	}
	if err := TakeForge(p, api, "github"); err != nil || forgeOf() != "github" {
		t.Errorf("take over: %v, forge %q; want github", err, forgeOf())
	}
	if ps := load(t, p).Projects; ps[0].Forge != "" || ps[1].Forge != "" {
		t.Errorf("another project changed: %+v", ps[:2])
	}
}
