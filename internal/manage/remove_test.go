package manage

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// withSecrets stores a runner and a git token for each of ps.
func withSecrets(t *testing.T, sec *secrets.Secrets, ps ...config.Project) {
	t.Helper()
	for _, p := range ps {
		for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
			if _, err := sec.Set(p, k, goodToken); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// crm is a connection the app expects a sign-in for, bigSignIn one that
// takes more than one entry, and holdsSignIn whether p keeps any part of it.
var (
	crm       = config.Connection{Name: "crm", URL: "https://crm.example/mcp", SignIn: true}
	bigSignIn = secrets.SignIn{AccessToken: "crm-access-" + strings.Repeat("a", 2000), RenewalToken: "crm-renewal-" + strings.Repeat("r", 2000), Issuer: "https://login.example", TokenURL: "https://login.example/token", ClientID: "https://app.example/connections/client"}
)

func holdsSignIn(t *testing.T, sec *secrets.Secrets, p config.Project) bool {
	t.Helper()
	p.Connections = []config.Connection{crm}
	return slices.ContainsFunc(secrets.Kinds(p), func(k secrets.Kind) bool { return k.OfSignIn() && stored(t, sec, p, k) != "" })
}

// noWarning fails the test on a warning.
func noWarning(t *testing.T) func(error) {
	return func(err error) { t.Errorf("warning: %v", err) }
}

// CLR-302: RemoveProject removes the one project its key, URL and
// workspace name from config.json. CLR-522: its secrets stay, as its runs
// still read them, until DropLocal; a namesake keeps its own.
func TestRemoveProject(t *testing.T) {
	a, b := web, web
	b.URL = "https://b.example.com"
	b.Connections = []config.Connection{cms, crm}
	p, sec := addSetup(t, a, b)
	withSecrets(t, sec, a, b)
	if _, err := sec.SetConnection(b, cms, "cms-credential-0123456789"); err != nil {
		t.Fatal(err)
	}
	if err := sec.SetSignIn(b, crm, bigSignIn); err != nil {
		t.Fatal(err)
	}

	if _, err := RemoveProject(p, Project{Key: "WEB"}); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "-url") {
		t.Errorf("a key two projects have: %v, want Refused naming -url", err)
	}
	for _, which := range []Project{{Key: "NOPE"}, {Key: "WEB", URL: "https://c.example.com"}} {
		if _, err := RemoveProject(p, which); !errors.As(err, new(NotFound)) {
			t.Errorf("%+v: %v, want NotFound", which, err)
		}
	}
	if ps := loadProjects(t, p); len(ps) != 2 {
		t.Fatalf("a refused remove changed the config: %+v", ps)
	}

	got, err := RemoveProject(p, Project{Key: "WEB", URL: b.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	if ps := loadProjects(t, p); got.URL != b.URL || len(ps) != 1 || ps[0].URL != a.URL {
		t.Errorf("removed %+v, config %+v; want %s gone, the other kept", got, loadProjects(t, p), b.URL)
	}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken, secrets.Connection("cms")} {
		if stored(t, sec, b, k) == "" {
			t.Errorf("%s is gone before DropLocal", k)
		}
	}
	if !holdsSignIn(t, sec, b) {
		t.Error("the sign-in is gone before DropLocal")
	}
	DropLocal(context.Background(), p, sec, (&docker{}).exec, got, noWarning(t))
	if stored(t, sec, b, secrets.RunnerToken) != "" || stored(t, sec, b, secrets.GitToken) != "" || stored(t, sec, b, secrets.Connection("cms")) != "" || holdsSignIn(t, sec, b) {
		t.Error("the removed project's secrets are still there")
	}
	if stored(t, sec, a, secrets.RunnerToken) == "" || stored(t, sec, a, secrets.GitToken) == "" {
		t.Error("the namesake's secrets are gone")
	}
}

// docker is an Exec that records its calls and answers list with its output.
type docker struct {
	calls [][]string
	list  map[string]string
}

func (d *docker) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	d.calls = append(d.calls, argv)
	return d.list[strings.Join(argv, " ")], nil
}

// CLR-302: DropLocal removes the Docker containers, networks and volumes,
// the session notes and the outbox of p's ID, the Docker ones only when no
// project in config.json still has the ID and the notes and outbox only
// when no project has both the same URL and the ID (CLR-468). The files of
// its runs and its windows last seen go with the Docker ones (CLR-566). Of a
// project added again it deletes only the secrets the new entry cannot hold
// (CLR-522).
func TestDropLocal(t *testing.T) {
	gone := web
	gone.URL = "https://b.example.com"
	again := gone
	gone.Connections = []config.Connection{cms}
	for _, tt := range []struct {
		what   string
		inCfg  *config.Project // a project config.json also holds
		docker bool            // want the Docker volumes, run files and windows removed
		notes  bool            // want the notes, outbox and tokens deleted
	}{
		{"not in the config", nil, true, true},
		{"same ID at another instance", &web, false, true},
		{"added again at the same URL", &again, false, false},
	} {
		var ps []config.Project
		if tt.inCfg != nil {
			ps = append(ps, *tt.inCfg)
		}
		p, sec := addSetup(t, append(ps, config.Project{Workspace: "default", URL: "https://c.example.com", Key: "API", Repository: "https://git.example.com/o/api"})...)
		notes, outbox := run.PausedDir(p.State, gone), run.OutboxFile(p.State, gone)
		var files []string // of WEB's and of API's runs, in turn
		for _, dir := range []string{"attachments", "agent-outbox", "library-skills"} {
			files = append(files, filepath.Join(p.State, dir, "WEB", "WEB-1", "f"), filepath.Join(p.State, dir, "API", "API-1", "f"))
		}
		for _, client := range config.LimitClients {
			if err := os.WriteFile(filepath.Join(p.State, run.WindowsFile(client)), []byte(`{"runner":{"label":"runner"},"project WEB":{"label":"WEB"},"project API":{"label":"API"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range append([]string{filepath.Join(notes, "WEB-1.json"), outbox}, files...) {
			if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		withSecrets(t, sec, gone)
		if _, err := sec.SetConnection(gone, cms, "cms-credential-0123456789"); err != nil {
			t.Fatal(err)
		}
		d := &docker{list: map[string]string{"docker volume ls --quiet --filter label=cinderline.project=WEB": "cinderline-WEB-repo\n"}}
		DropLocal(context.Background(), p, sec, d.exec, gone, noWarning(t))
		if kept := stored(t, sec, gone, secrets.GitToken) != ""; kept == tt.notes {
			t.Errorf("%s: git token kept %v, want %v", tt.what, kept, !tt.notes)
		}
		if stored(t, sec, gone, secrets.Connection("cms")) != "" {
			t.Errorf("%s: a credential no project in the config lists is still there", tt.what)
		}
		want := [][]string{
			{"docker", "ps", "--all", "--quiet", "--filter", "label=cinderline.project=WEB"},
			{"docker", "network", "ls", "--quiet", "--filter", "label=cinderline.project=WEB"},
			{"docker", "volume", "ls", "--quiet", "--filter", "label=cinderline.project=WEB"},
			{"docker", "volume", "rm", "--force", "cinderline-WEB-repo"},
		}
		if !tt.docker {
			want = nil
		}
		if !reflect.DeepEqual(d.calls, want) {
			t.Errorf("%s: docker calls %q, want %q", tt.what, d.calls, want)
		}
		for i, f := range files {
			removed := tt.docker && i%2 == 0
			if removed {
				f = filepath.Dir(filepath.Dir(f)) // the project's whole folder
			}
			if _, err := os.Stat(f); errors.Is(err, os.ErrNotExist) != removed {
				t.Errorf("%s: %s: %v", tt.what, f, err)
			}
		}
		for _, client := range config.LimitClients {
			wantSeen := []string{"API", "WEB", "runner"}
			if tt.docker {
				wantSeen = []string{"API", "runner"}
			}
			var labels []string
			_, _, seen := run.NewSubscription(p.State, client, slog.New(slog.DiscardHandler)).Status()
			for _, s := range seen {
				labels = append(labels, s.Label)
			}
			if !slices.Equal(labels, wantSeen) {
				t.Errorf("%s: %s windows of %q, want %q", tt.what, client, labels, wantSeen)
			}
		}
		for _, f := range []string{notes, outbox} {
			_, err := os.Stat(f)
			if tt.notes && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: %s was not deleted: %v", tt.what, f, err)
			}
			if !tt.notes && err != nil {
				t.Errorf("%s: %s is gone: %v", tt.what, f, err)
			}
		}
	}
}

// CLR-604: with a config.json that cannot be read, DropLocal cannot tell
// whether the project was added again: it removes nothing, and its one
// warning says so and where everything is.
func TestDropLocalUnreadableConfig(t *testing.T) {
	p, sec := addSetup(t, web)
	withSecrets(t, sec, web)
	notes, outbox := run.PausedDir(p.State, web), run.OutboxFile(p.State, web)
	files := []string{filepath.Join(notes, "WEB-1.json"), outbox}
	for _, dir := range []string{"attachments", "agent-outbox", "library-skills"} {
		files = append(files, filepath.Join(p.State, dir, "WEB", "WEB-1", "f"))
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.File, []byte(`{"version": 1,`), 0o600); err != nil {
		t.Fatal(err)
	}

	d := &docker{}
	var warnings []string
	DropLocal(context.Background(), p, sec, d.exec, web, func(err error) { warnings = append(warnings, err.Error()) })
	if len(warnings) != 1 {
		t.Fatalf("warnings %q, want one", warnings)
	}
	for _, want := range []string{p.File, "nothing", "id `WEB`", "label=cinderline.project=WEB", "`WEB " + web.URL + "`", notes, outbox, "attachments, agent-outbox and library-skills"} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("warning %q, want %q in it", warnings[0], want)
		}
	}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if stored(t, sec, web, k) == "" {
			t.Errorf("%s was deleted", k)
		}
	}
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s is gone: %v", f, err)
		}
	}
	if len(d.calls) != 0 {
		t.Errorf("docker calls %q, want none", d.calls)
	}
}

// CLR-302: RenameProject gives the project the key its instance gives it
// now and the ID with it, and moves its secrets; it refuses another
// new_key than the instance's and a project with a run in flight, and says
// with one ID that nothing changed.
func TestRenameProject(t *testing.T) {
	u := instance(t, "default") // says the key is WEB
	old := config.Project{LocalID: "OLD", Workspace: "default", URL: u, Key: "OLD", Repository: "https://git.example.com/o/web", Connections: []config.Connection{cms, crm}}
	p, sec := addSetup(t, old)
	withSecrets(t, sec, old)
	const credential = "cms-credential-0123456789"
	if _, err := sec.SetConnection(old, cms, credential); err != nil {
		t.Fatal(err)
	}
	if err := sec.SetSignIn(old, crm, bigSignIn); err != nil {
		t.Fatal(err)
	}
	idle := func() (localapi.Status, error) { return localapi.Status{}, nil }
	rename := func(newKey string, status func() (localapi.Status, error)) (config.Project, config.Project, error) {
		return RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", status, Project{Key: "OLD"}, newKey, noWarning(t))
	}

	busy := func() (localapi.Status, error) {
		return localapi.Status{Projects: []localapi.ProjectStatus{{Project: "OLD", Issues: []string{"OLD-5"}}}}, nil
	}
	for what, err := range map[string]error{
		"other new_key": second(rename("API", idle)),
		"busy":          second(rename("", busy)),
	} {
		if !errors.As(err, new(Refused)) {
			t.Errorf("%s: %v, want Refused", what, err)
		}
		if ps := loadProjects(t, p); !reflect.DeepEqual(ps, []config.Project{old}) || stored(t, sec, old, secrets.GitToken) == "" {
			t.Errorf("%s changed the config or the secrets: %+v", what, ps)
		}
	}
	if _, _, err := RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", idle, Project{Key: "NOPE"}, "", noWarning(t)); !errors.As(err, new(NotFound)) {
		t.Errorf("unknown project: %v, want NotFound", err)
	}

	before, after, err := rename("WEB", idle)
	if err != nil {
		t.Fatal(err)
	}
	want := old
	want.Key, want.LocalID = "WEB", "WEB"
	if !reflect.DeepEqual(before, old) || !reflect.DeepEqual(after, want) || !reflect.DeepEqual(loadProjects(t, p), []config.Project{want}) {
		t.Errorf("renamed %+v to %+v, config %+v; want %+v", before, after, loadProjects(t, p), want)
	}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if stored(t, sec, want, k) != goodToken || stored(t, sec, old, k) != "" {
			t.Errorf("%s did not move to the new ID", k)
		}
	}
	if v, err := sec.ConnectionCredential(want, cms); v != credential || err != nil || stored(t, sec, old, secrets.Connection("cms")) != "" {
		t.Errorf("the connection's credential did not move with its address: %q, %v", v, err)
	}
	if v, _, err := sec.SignIn(want, crm); v != bigSignIn || err != nil || holdsSignIn(t, sec, old) {
		t.Errorf("the connection's sign-in did not move whole: %v", err)
	}

	if before, after, err := RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", idle, Project{Key: "WEB"}, "", noWarning(t)); err != nil || before.ID() != after.ID() {
		t.Errorf("rename again: %+v, %+v, %v; want one ID", before, after, err)
	}
}

// CLR-478: a project without a repository renames with only its runner
// token, and stays without one.
func TestRenameProjectWithoutRepository(t *testing.T) {
	u := instance(t, "default") // says the key is WEB
	old := config.Project{LocalID: "OLD", Workspace: "default", URL: u, Key: "OLD", NoRepository: true}
	p, sec := addSetup(t, old)
	if _, err := sec.Set(old, secrets.RunnerToken, goodToken); err != nil {
		t.Fatal(err)
	}
	idle := func() (localapi.Status, error) { return localapi.Status{}, nil }
	_, after, err := RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", idle, Project{Key: "OLD"}, "", noWarning(t))
	if err != nil || after.Key != "WEB" || !after.NoRepository || !reflect.DeepEqual(loadProjects(t, p), []config.Project{after}) || stored(t, sec, after, secrets.RunnerToken) != goodToken {
		t.Errorf("renamed to %+v, %v; config %+v", after, err, loadProjects(t, p))
	}
}

// CLR-539: a rename takes no key Docker names cannot hold either, and an
// entry that has one already is left as it is.
func TestRenameProjectChecksTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"poll_after":30,"project":{"key":"A:b","name":"Web","workspace":"default"}}`))
	}))
	t.Cleanup(srv.Close)
	idle := func() (localapi.Status, error) { return localapi.Status{}, nil }
	for key, want := range map[string]string{"OLD": "a key must be letters, digits, - and _", "A:b": ""} {
		old := config.Project{LocalID: key, Workspace: "default", URL: srv.URL, Key: key, NoRepository: true}
		p, sec := addSetup(t, old)
		if _, err := sec.Set(old, secrets.RunnerToken, goodToken); err != nil {
			t.Fatal(err)
		}
		_, _, err := RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", idle, Project{Key: key}, "", noWarning(t))
		if want != "" {
			refused(t, key, err, want)
		} else if err != nil {
			t.Errorf("%s: %v", key, err)
		}
		if ps := loadProjects(t, p); !reflect.DeepEqual(ps, []config.Project{old}) || stored(t, sec, old, secrets.RunnerToken) != goodToken {
			t.Errorf("%s: the config or the secrets changed: %+v", key, ps)
		}
	}
}

func second[A, B any](_ A, _ B, err error) error { return err }

// Busy refuses what may hold work the forge has not: a run in flight, a
// Project Manager run, an outbox, a paused note and a clone without a kept note.
func TestBusy(t *testing.T) {
	p, _ := addSetup(t, web)
	none := &docker{}
	for what, st := range map[string]localapi.Status{
		"WEB-1": {Projects: []localapi.ProjectStatus{{Project: "WEB", Issues: []string{"WEB-1"}}}},
		"WEB-2": {Projects: []localapi.ProjectStatus{{Project: "WEB", Managers: []string{"WEB-2"}}}},
	} {
		if err := Busy(context.Background(), p, none.exec, st, web); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), what) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := Busy(context.Background(), p, none.exec, localapi.Status{}, web); err != nil {
		t.Errorf("idle: %v", err)
	}
	clones := func(_ context.Context, _ []string, argv ...string) (string, error) {
		if slices.Contains(argv, "run") {
			return "/runs/WEB-7\n", nil
		}
		return "", nil
	}
	if err := Busy(context.Background(), p, clones, localapi.Status{}, web); !errors.As(err, new(Refused)) || !strings.Contains(err.Error(), "WEB-7") {
		t.Errorf("a clone without a note: %v", err)
	}
	// CLR-480: a project without a repository's folders hold nothing to push.
	folders := web
	folders.Repository, folders.Forge, folders.NoRepository = "", "", true
	if err := Busy(context.Background(), p, clones, localapi.Status{}, folders); err != nil {
		t.Errorf("a folder without a repository: %v", err)
	}
}

// CLR-541: the proxy and default images of other versions go, built or
// pulled by digest, never this version's, a published one a project's compose
// file names by its version tag, or one the runner did not make, and never by
// force (decision 2026-12-22-old-images-removed). The fixed name for compose
// files stays and moves to this version's image first, so that it holds no old
// one; before that image is built, the old default images wait.
func TestRemoveOldImages(t *testing.T) {
	current := []string{environment.DefaultRef(), environment.ProxyTag()}
	old := []string{
		"cinderline-default:000000000001",
		"cinderline-proxy:000000000001", "cinderline-proxy:000000000002",
		environment.PublishedImage + "@sha256:" + strings.Repeat("0", 64),
	}
	others := []string{
		environment.PublishedImage + ":v0.1.1", environment.PublishedImage + "@<none>", environment.PublishedImage + "@",
		"cinderline-proxy:mine", "cinderline-default:latest", environment.LocalImage, "cinderline-web-agent:latest", "my/cinderline-proxy:000000000001",
	}
	for name, tc := range map[string]struct {
		tagErr     error
		have, want []string
	}{
		"old ones":                 {nil, slices.Concat(current, others, old), old},
		"old ones, none built yet": {errors.New("no such image"), slices.Concat(others, old), old[1:]},
		"only current":             {nil, current, nil},
		"none":                     {nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var calls [][]string
			err := RemoveOldImages(t.Context(), func(_ context.Context, _ []string, argv ...string) (string, error) {
				calls = append(calls, argv)
				switch len(calls) {
				case 1:
					return "", tc.tagErr
				case 2:
					return strings.Join(tc.have, "\n") + "\n", nil
				}
				return "", nil
			})
			want := [][]string{{"docker", "tag", environment.DefaultRef(), "cinderline-default:local"}, {"docker", "image", "ls", "--digests", "--format", `{{.Repository}}{{if eq .Tag "<none>"}}@{{.Digest}}{{else}}:{{.Tag}}{{end}}`,
				"--filter", "reference=cinderline-proxy", "--filter", "reference=cinderline-default", "--filter", "reference=" + environment.PublishedImage}}
			if tc.want != nil {
				want = append(want, append([]string{"docker", "image", "rm"}, tc.want...))
			}
			if err != nil || !reflect.DeepEqual(calls, want) {
				t.Errorf("calls, %v\n got %q\nwant %q", err, calls, want)
			}
		})
	}
}
