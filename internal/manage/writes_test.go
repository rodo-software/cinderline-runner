package manage

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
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

// CLR-565: writers that share no memory, as the CLI and the daemon, keep each
// other's change. No caller here holds Writes, so only the file's lock, which
// each takes on its own handle, is between them.
func TestUnsharedWritesAtOnce(t *testing.T) {
	for range 20 { // one round may pass by luck without the lock
		p := twoWEBs(t)
		var wg sync.WaitGroup
		for _, write := range []func() error{
			func() error { return SetParallel(p, Project{}, 2) },
			func() error { return SetAutoUpdate(p, false) },
			func() error { return SetPin(p, "claude", "2.1.316") },
			func() error { return AddHost(p, "", "example.com:443") },
			func() error { _, err := RemoveProject(p, Project{Key: "API"}); return err },
		} {
			wg.Go(func() {
				if err := write(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if cfg := load(t, p); cfg.MaxParallelRuns != 2 || cfg.AutoUpdate != "off" || cfg.Pinned["claude"] != "2.1.316" || len(cfg.AllowHosts) != 1 || len(cfg.Projects) != 2 {
			t.Fatalf("a save erased another: %+v", cfg)
		}
	}
}

// CLR-565: a change another process saves during the git check of AddRepo or
// the requests of RenameProject goes through at once and stays, also one to
// the same project.
func TestRequestsKeepAWriteMeanwhile(t *testing.T) {
	write := func(t *testing.T, p config.Paths, key string) {
		t.Helper()
		if err := SetMemory(p, Project{Key: key}, "8g"); err != nil {
			t.Error(err)
		}
	}
	t.Run("AddRepo", func(t *testing.T) {
		p, sec, _ := repoSetup(t)
		x := func(context.Context, []string, ...string) (string, error) { write(t, p, "WEB"); return "", nil }
		if _, err := AddRepo(context.Background(), slog.New(slog.DiscardHandler), p, sec, x, "WEB", lib, goodToken); err != nil {
			t.Fatal(err)
		}
		if w := loadProjects(t, p)[0]; w.Memory != "8g" || len(w.ExtraRepositories) != 1 {
			t.Errorf("project %+v, want 8g and the repository", w)
		}
	})
	t.Run("RenameProject", func(t *testing.T) {
		old := config.Project{LocalID: "OLD", Workspace: "default", URL: instance(t, "default"), Key: "OLD", NoRepository: true}
		p, sec := addSetup(t, old)
		if _, err := sec.Set(old, secrets.RunnerToken, goodToken); err != nil {
			t.Fatal(err)
		}
		status := func() (localapi.Status, error) { write(t, p, "OLD"); return localapi.Status{}, nil }
		if _, _, err := RenameProject(context.Background(), p, sec, (&docker{}).exec, "test", "", status, Project{Key: "OLD"}, "", noWarning(t)); err != nil {
			t.Fatal(err)
		}
		if w := loadProjects(t, p)[0]; w.Memory != "8g" || w.Key != "WEB" {
			t.Errorf("project %+v, want WEB with 8g", w)
		}
	})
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
// adds nothing, whether the daemon or another process (CLR-565) writes.
func TestAddSetupItemEndsWhileItWaits(t *testing.T) {
	for _, by := range []string{"daemon", "another process"} {
		p, sec := addSetup(t)
		u := instance(t, "default")
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		it := cinderline.SetupItem{ID: "item-1", Kind: cinderline.SetupAddProject, RunnerToken: goodToken, NoRepository: true}
		sc := setupCode(t, sec, u)
		Writes.Lock()
		unlock := Writes.Unlock
		if by != "daemon" {
			Writes.Unlock()
			var err error
			if unlock, err = config.LockWrites(p.File); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() {
			_, err := AddSetupItem(ctx, p, sec, "test", sc, it)
			done <- err
		}()
		<-ctx.Done()
		unlock()
		if err := <-done; err == nil {
			t.Errorf("%s: added after the end", by)
		}
		if ps := loadProjects(t, p); len(ps) != 0 {
			t.Errorf("%s: projects %+v, want none", by, ps)
		}
		noTokens(t, by, nil, sec, config.Project{URL: u, Key: "WEB", Workspace: "default"}, goodToken)
	}
}
