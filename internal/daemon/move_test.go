package daemon

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/loopback"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

const (
	movedServer = "https://new.cinderline.dev"
	tokenMoved  = "42|S3cr3tOfTheMovedOne"
	tokenStays  = "43|S3cr3tOfTheOtherOne"
)

// server is a Cinderline that answers polls by token: 200, a 503 while the
// workspace of tokenMoved moves, or the refusal once it moved. got are its
// requests, as "path token".
type server struct {
	moved  atomic.Value // the answer to tokenMoved: "", "busy" or an address
	proves string       // the secret its /proof has; "": it does not know the request
	mu     sync.Mutex
	got    []string
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	path := strings.TrimPrefix(r.URL.Path, "/api/runner/v2")
	s.mu.Lock()
	s.got = append(s.got, strings.TrimSpace(path+" "+token))
	s.mu.Unlock()
	if path == "/proof" && s.proves != "" {
		var q struct{ Nonce string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		key := sha256.Sum256([]byte(s.proves))
		mac := hmac.New(sha256.New, []byte(hex.EncodeToString(key[:])))
		mac.Write([]byte(q.Nonce + "\nnew.cinderline.dev"))
		_ = json.NewEncoder(w).Encode(map[string]string{"proof": hex.EncodeToString(mac.Sum(nil))})
		return
	}
	key := map[string]string{tokenMoved: "A", tokenStays: "B"}[token]
	moved, _ := s.moved.Load().(string)
	switch {
	case path != "/poll" || key == "":
		w.WriteHeader(http.StatusNotFound)
	case key == "A" && moved == "busy":
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"This workspace is being moved."}`)
	case key == "A" && moved != "":
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"moved","code":"workspace_moved","moved_to":"`+moved+`"}`)
	default:
		_, _ = io.WriteString(w, `{"poll_after":1,"review_after":300,"project":{"key":"`+key+`","base_branch":"main","environment":"default","linked_projects":[]},"job":null,"stop":[]}`)
	}
}

// requests are those so far with token, or all for "".
func (s *server) requests(token string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.got), func(q string) bool { return !strings.Contains(q, token) })
}

// twoProjects is a runner with project A, whose workspace moves, and B, both
// on one old server, and the new server, which three DNS services know.
func twoProjects(t *testing.T) (p config.Paths, a config.Project, old, there *server) {
	t.Helper()
	keyring.MockInit()
	old, there = &server{}, &server{proves: "S3cr3tOfTheMovedOne"}
	srv := httptest.NewServer(old)
	t.Cleanup(srv.Close)
	p = paths(t)
	a, b := project(srv.URL, "A"), project(srv.URL, "B")
	writeConfig(t, p, a, b)
	for pr, token := range map[*config.Project]string{&a: tokenMoved, &b: tokenStays} {
		for k, v := range map[secrets.Kind]string{secrets.RunnerToken: token, secrets.GitToken: "git-" + pr.Key} {
			if _, err := secrets.New(p.State).Set(*pr, k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, s := range []string{"cloudflare-dns.com", "dns.google", "dns.quad9.net"} {
		loopback.DNS(t, s, 0, "203.0.113.7")
	}
	ns := loopback.Serve(t, "new.cinderline.dev", there)
	loopback.Route(t, "203.0.113.7:443", ns)
	loopback.Route(t, "new.cinderline.dev:443", ns)
	return p, a, old, there
}

// The whole of a move: the runner waits while the old server is busy with
// it, stays while the proof is wrong, follows once it is right, and serves
// both projects after that, each on its own server, also after a restart.
func TestARunnerFollowsAMovedWorkspace(t *testing.T) {
	p, a, old, there := twoProjects(t)
	there.proves = "another secret"
	c, done := start(t, p)
	waitFor(t, "both projects to poll", func() bool { return len(old.requests(tokenMoved)) > 0 && len(old.requests(tokenStays)) > 0 })

	old.moved.Store("busy")
	waitFor(t, "the wait for the move", func() bool { return strings.Contains(status(t, c)["A"].LastError, "being moved") })
	if n := there.requests(""); len(n) > 0 {
		t.Fatalf("the new server got %q while the old one was busy", n)
	}

	old.moved.Store(movedServer)
	waitFor(t, "the wrong proof", func() bool { return strings.Contains(status(t, c)["A"].LastError, "check 4, the proof, failed") })
	if got := there.requests(""); !slices.Equal(got, []string{"/proof"}) {
		t.Errorf("the new server got %q before its proof was right", got)
	}
	if log, _ := os.ReadFile(p.Log); !strings.Contains(string(log), "check 4, the proof, failed") || strings.Contains(string(log), "S3cr3t") {
		t.Errorf("log:\n%s", log)
	}
	if cfg, err := config.Load(p.File); err != nil || cfg.Projects[0].URL != a.URL || cfg.Projects[0].Moved != nil {
		t.Errorf("config %+v, %v; want the old address", cfg, err)
	}
	if err := c.Stop(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	<-done // the next try is a minute away; a new start tries at once

	there.mu.Lock()
	there.proves, there.got = "S3cr3tOfTheMovedOne", nil
	there.mu.Unlock()
	c, done = start(t, p)
	follows := func() {
		t.Helper()
		waitFor(t, "A on the new server", func() bool { return status(t, c)["A"].Connected && len(there.requests(tokenMoved)) > 1 })
		n := len(old.requests(tokenStays))
		waitFor(t, "B on the old server", func() bool { return status(t, c)["B"].Connected && len(old.requests(tokenStays)) > n })
		if got := there.requests(tokenStays); len(got) > 0 {
			t.Errorf("the new server got the other project's token: %q", got)
		}
		m := status(t, c)["A"]
		if m.LastError != "" || m.Moved == nil || m.Moved.From != a.URL || m.Moved.To != movedServer || m.Moved.At.IsZero() || status(t, c)["B"].Moved != nil {
			t.Errorf("status %+v", m)
		}
	}
	follows()
	if got := there.requests(""); got[0] != "/proof" {
		t.Errorf("the new server got %q first, want the proof", got[0])
	}
	if log, _ := os.ReadFile(p.Log); !strings.Contains(string(log), "workspace moved: the runner follows it") {
		t.Error("the log does not say that the project moved")
	}
	cfg, err := config.Load(p.File)
	if err != nil || cfg.Projects[0].URL != movedServer || cfg.Projects[0].StoredAt() != a.URL || cfg.Projects[1].URL != a.URL {
		t.Fatalf("config %+v, %v", cfg, err)
	}

	if err := c.Stop(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	<-done
	n := len(old.requests(tokenMoved))
	c, _ = start(t, p)
	follows()
	if got := old.requests(tokenMoved); len(got) != n {
		t.Errorf("after a restart the old server still got the moved project's token: %q", got[n:])
	}
}

// A runner killed right after the one write of the move, before anything
// else, starts at the new address with everything it had.
func TestAMoveCutAfterItsWrite(t *testing.T) {
	p, a, old, there := twoProjects(t)
	old.moved.Store(movedServer)
	if err := manage.MoveProject(p, a.ID(), a.URL, movedServer); err != nil {
		t.Fatal(err)
	}
	c, _ := start(t, p)
	waitFor(t, "A on the new server", func() bool { return status(t, c)["A"].Connected && len(there.requests(tokenMoved)) > 0 })
	if got := old.requests(tokenMoved); len(got) > 0 {
		t.Errorf("the old server got %q", got)
	}
}
