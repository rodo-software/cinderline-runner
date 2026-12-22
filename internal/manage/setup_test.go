package manage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// setupApp records each setup request's bearer token and body.
type setupApp struct {
	mu    sync.Mutex
	asked []string // "token body"
	url   string
}

func newSetupApp(t *testing.T) *setupApp {
	a := &setupApp{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.asked = append(a.asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		a.mu.Unlock()
		io.WriteString(w, `{"status":"closed"}`)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

func TestMakeSetupCode(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	a := newSetupApp(t) // the second code closes the first there
	now := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	for _, h := range []int{0, 2, 12, 25, -1} {
		var f Field
		if _, err := MakeSetupCode(context.Background(), sec, "1.2.3", "https://cl.example.com", h, now); !errors.As(err, &f) || f.Name != "hours" {
			t.Errorf("%d hours: %v, want a refusal of hours", h, err)
		}
	}
	var f Field
	if _, err := MakeSetupCode(context.Background(), sec, "1.2.3", "http://cl.example.com", 1, now); !errors.As(err, &f) || f.Name != "url" {
		t.Errorf("plain http: %v, want a refusal of url", err)
	}
	if _, ok, _ := StoredSetupCode(sec, now); ok {
		t.Fatal("a refused code was stored")
	}
	for _, h := range []int{1, 24} {
		sc, err := MakeSetupCode(context.Background(), sec, "1.2.3", a.url+"/", h, now)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`^cls_[0-9a-f]{64}$`).MatchString(sc.Code) || sc.URL != a.url || !sc.ExpiresAt.Equal(now.Add(time.Duration(h)*time.Hour)) {
			t.Errorf("%d hours: %+v", h, sc)
		}
		if got, ok, err := StoredSetupCode(sec, now); err != nil || !ok || got != sc {
			t.Errorf("stored %+v %v %v, want %+v", got, ok, err, sc)
		}
		if s := redact.String("x " + sc.Code); s != "x [redacted setup code]" {
			t.Errorf("not redacted: %q", s)
		}
	}
}

// The code is forgotten once its end has passed by the runner's clock.
func TestStoredSetupCodeEnds(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	now := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	sc, err := MakeSetupCode(context.Background(), sec, "1.2.3", "https://cl.example.com", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := StoredSetupCode(sec, sc.ExpiresAt.Add(-time.Second)); !ok {
		t.Fatal("ended a second early")
	}
	if _, ok, err := StoredSetupCode(sec, sc.ExpiresAt); ok || err != nil {
		t.Fatalf("at its end: %v %v", ok, err)
	}
	if _, _, err := sec.Get(secrets.Runner, secrets.SetupCode); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("an ended code is still stored: %v", err)
	}
}

// Closing forgets the code and tells the app once, with closing; a new code
// does the same for the earlier one, so the old code is in no later request.
func TestCloseAndReplaceSetupCode(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	a := newSetupApp(t)
	now := time.Now()
	first, err := MakeSetupCode(context.Background(), sec, "1.2.3", a.url, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := MakeSetupCode(context.Background(), sec, "1.2.3", a.url, 24, now)
	if err != nil {
		t.Fatal(err)
	}
	end, _ := json.Marshal(first.ExpiresAt)
	if len(a.asked) != 1 || a.asked[0] != "POST /api/runner/v2/setup Bearer "+first.Code+` {"expires_at":`+string(end)+`,"closing":true}` {
		t.Fatalf("requests %q, want one closing with the first code", a.asked)
	}
	closed, notTold, err := CloseSetupCode(context.Background(), sec, "1.2.3", now)
	if err != nil || notTold != nil || closed != second {
		t.Fatalf("close: %+v %v %v", closed, notTold, err)
	}
	if _, ok, _ := StoredSetupCode(sec, now); ok {
		t.Error("closed code still stored")
	}
	if len(a.asked) != 2 || a.asked[1][:len("POST /api/runner/v2/setup Bearer ")+len(second.Code)] != "POST /api/runner/v2/setup Bearer "+second.Code {
		t.Errorf("requests %q", a.asked)
	}
	// Nothing open: nothing to close, nothing sent.
	if closed, _, err := CloseSetupCode(context.Background(), sec, "1.2.3", now); err != nil || closed.Code != "" || len(a.asked) != 2 {
		t.Errorf("second close: %+v %v, %d requests", closed, err, len(a.asked))
	}
}

// A code made meanwhile is not forgotten for the one before it.
func TestForgetSetupCodeKeepsANewerOne(t *testing.T) {
	keyring.MockInit()
	sec := secrets.New(t.TempDir())
	sc, err := MakeSetupCode(context.Background(), sec, "1.2.3", "https://cl.example.com", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := ForgetSetupCode(sec, "cls_older"); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := StoredSetupCode(sec, time.Now()); !ok || got != sc {
		t.Errorf("forgot the newer code: %+v %v", got, ok)
	}
}

// CLR-486: an add_project item adds exactly what `add` adds with the same
// answers, at the window's address; each refusal is its code, and leaves
// nothing of the project in config.json or the secrets.
func TestAddSetupItem(t *testing.T) {
	u := instance(t, "default")
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusLocked)
		io.WriteString(w, `{"message":"another runner"}`)
	}))
	t.Cleanup(locked.Close)
	existing := web
	existing.URL = u
	repo := "https://code.example.org/team/shop"
	item := func(it cinderline.SetupItem) cinderline.SetupItem {
		it.ID, it.ProjectKey = "item-1", "WEB"
		if it.Kind == "" {
			it.Kind = cinderline.SetupAddProject
		}
		return it
	}
	w := config.Project{URL: u, Key: "WEB", Workspace: "default"}
	for _, tt := range []struct {
		what string
		url  string // the window's; "": u
		it   cinderline.SetupItem
		ps   []config.Project
		code string // "": added
		want config.Project
	}{
		{what: "with a repository", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo, Forge: "gitlab", GitToken: gitToken}),
			want: config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", Repository: repo, Forge: "gitlab"}},
		{what: "forge told from the host", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo, GitToken: gitToken}),
			want: config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", Repository: repo}},
		{what: "without a repository", it: item(cinderline.SetupItem{RunnerToken: goodToken, NoRepository: true}),
			want: config.Project{LocalID: "WEB", URL: u, Key: "WEB", Workspace: "default", NoRepository: true}},
		{what: "already added", it: item(cinderline.SetupItem{RunnerToken: goodToken, NoRepository: true}), ps: []config.Project{existing}, code: "already_added"},
		{what: "same ID elsewhere", it: item(cinderline.SetupItem{RunnerToken: goodToken, NoRepository: true}), ps: []config.Project{web}, code: "already_added"},
		{what: "repository not https", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: "ssh://git@git.example.com/o/web", GitToken: gitToken}), code: "repository_refused"},
		{what: "no repository", it: item(cinderline.SetupItem{RunnerToken: goodToken, GitToken: gitToken}), code: "repository_refused"},
		{what: "no git token", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo}), code: "repository_refused"},
		{what: "a repository and none", it: item(cinderline.SetupItem{RunnerToken: goodToken, NoRepository: true, Repository: repo}), code: "repository_refused"},
		{what: "forge that does not fit", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo, Forge: "bitbucket", GitToken: gitToken}), code: "forge_refused"},
		{what: "unknown forge", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo, Forge: "gitea", GitToken: gitToken}), code: "forge_refused"},
		{what: "token the app rejects", it: item(cinderline.SetupItem{RunnerToken: "wrong-token-of-sixteen", NoRepository: true}), code: "runner_token_refused"},
		{what: "no token", it: item(cinderline.SetupItem{NoRepository: true}), code: "runner_token_refused"},
		{what: "token in use", url: locked.URL, it: item(cinderline.SetupItem{RunnerToken: goodToken, NoRepository: true}), code: "runner_token_in_use"},
		{what: "failed store", it: item(cinderline.SetupItem{RunnerToken: goodToken, Repository: repo, GitToken: strings.Repeat("g", secrets.MaxSecretBytes+1)}), code: "storage_failed"},
		{what: "unknown kind", it: item(cinderline.SetupItem{Kind: "remove_project", RunnerToken: goodToken, NoRepository: true}), code: "unknown_kind"},
	} {
		p, sec := addSetup(t, tt.ps...)
		before := loadProjects(t, p)
		got, err := AddSetupItem(context.Background(), p, sec, "test", setupCode(t, sec, cmp.Or(tt.url, u)), tt.it)
		if tt.code == "" {
			if err != nil || got != (cinderline.SetupResult{ID: "item-1", Outcome: "added"}) {
				t.Errorf("%s: %+v, %v", tt.what, got, err)
				continue
			}
			if ps := loadProjects(t, p); !reflect.DeepEqual(ps, []config.Project{tt.want}) {
				t.Errorf("%s: config %+v, want %+v", tt.what, ps, tt.want)
			}
			if stored(t, sec, tt.want, secrets.RunnerToken) != tt.it.RunnerToken || stored(t, sec, tt.want, secrets.GitToken) != tt.it.GitToken {
				t.Errorf("%s: tokens not stored as add stores them", tt.what)
			}
			continue
		}
		if err == nil || got != (cinderline.SetupResult{ID: "item-1", Outcome: "refused", Code: tt.code}) {
			t.Errorf("%s: %+v, %v; want refused with %s", tt.what, got, err, tt.code)
		}
		if ps := loadProjects(t, p); len(ps)+len(before) > 0 && !reflect.DeepEqual(ps, before) {
			t.Errorf("%s: config %+v, want %+v", tt.what, ps, before)
		}
		noTokens(t, tt.what, err, sec, w, goodToken, gitToken)
	}
}
