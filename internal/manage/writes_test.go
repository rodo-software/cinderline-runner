package manage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-494: the loops of several projects save at once, and none erases what
// another saved.
func TestLoopWritesAtOnce(t *testing.T) {
	cs := []config.Connection{{Name: "cms", URL: "https://cms.example/mcp", Credential: true}}
	for range 20 { // one round may pass by luck without the lock
		p := twoWEBs(t)
		var wg sync.WaitGroup
		for _, u := range []string{"https://a.example.com", "https://b.example.com"} {
			wg.Go(func() {
				if err := SetConnections(p, Project{Key: "WEB", URL: u}, cs); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Go(func() {
			if err := TakeForge(p, Project{Key: "API"}, "gitlab"); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		ps := load(t, p).Projects
		if len(ps[0].Connections) != 1 || len(ps[1].Connections) != 1 || ps[2].Forge != "gitlab" {
			t.Fatalf("a save erased another: %+v", ps)
		}
	}
}

// CLR-494: a write made while a setup item's token is checked goes through
// at once and stays.
func TestAddSetupItemKeepsAWriteMeanwhile(t *testing.T) {
	p, sec := addSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !Writes.TryLock() {
			t.Error("the token check holds up every other write")
		} else {
			if err := SetAutoUpdate(p, false); err != nil {
				t.Error(err)
			}
			Writes.Unlock()
		}
		w.Write([]byte(`{"poll_after":30,"project":{"key":"WEB","environment":"default"}}`))
	}))
	t.Cleanup(srv.Close)
	it := cinderline.SetupItem{ID: "item-1", Kind: cinderline.SetupAddProject, RunnerToken: goodToken, NoRepository: true}
	if _, err := AddSetupItem(context.Background(), p, sec, "test", setupCode(t, sec, srv.URL), it); err != nil {
		t.Fatal(err)
	}
	if cfg := load(t, p); cfg.AutoUpdate != "off" || len(cfg.Projects) != 1 {
		t.Errorf("auto_update %q, projects %+v; want off and WEB", cfg.AutoUpdate, cfg.Projects)
	}
}

// CLR-494: an item that waits for another write until its window has ended
// adds nothing.
func TestAddSetupItemEndsWhileItWaits(t *testing.T) {
	p, sec := addSetup(t)
	u := instance(t, "default")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	it := cinderline.SetupItem{ID: "item-1", Kind: cinderline.SetupAddProject, RunnerToken: goodToken, NoRepository: true}
	sc := setupCode(t, sec, u)
	Writes.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := AddSetupItem(ctx, p, sec, "test", sc, it)
		done <- err
	}()
	<-ctx.Done()
	Writes.Unlock()
	if err := <-done; err == nil {
		t.Error("added after the end")
	}
	if ps := loadProjects(t, p); len(ps) != 0 {
		t.Errorf("projects %+v, want none", ps)
	}
	noTokens(t, "ended", nil, sec, config.Project{URL: u, Key: "WEB", Workspace: "default"}, goodToken)
}
