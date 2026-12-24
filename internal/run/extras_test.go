package run

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-587, decision 2026-12-24-extra-copy-per-run: each run has its own copy
// of the extra and linked repositories, which no other run touches and which
// goes with the run.

// dockerVolumes is a docker that keeps, by volume, the repositories fetched into it.
type dockerVolumes struct {
	mu   sync.Mutex
	in   map[string][]string
	down map[string]bool // the URLs that cannot be fetched
	stay bool            // no volume can be removed
}

func (d *dockerVolumes) exec(ctx context.Context, env []string, argv ...string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(argv)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case argv[1] == "volume" && argv[2] == "create":
		if _, ok := d.in[argv[n-1]]; !ok {
			d.in[argv[n-1]] = []string{}
		}
	case argv[1] == "volume" && argv[2] == "rm":
		if d.stay {
			return "", errors.New("volume is in use")
		}
		for _, v := range argv[4:] { // after --force
			delete(d.in, v)
		}
	case slices.Contains(argv, "GIT_TOKEN"): // a fetch of name, URL and ref
		if d.down[argv[n-2]] {
			return "", errors.New("fetch failed")
		}
		vol, _, _ := strings.Cut(argv[slices.Index(argv, "-v")+1], ":")
		d.in[vol] = append(d.in[vol], argv[n-3])
	default:
		return noSignIn(ctx, env, argv...)
	}
	return "", nil
}

func (d *dockerVolumes) now() map[string][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.in)
}

const libURL, appURL = "https://git.example/o/lib", "https://git.example/cl/app"

// extrasFixture is a project with the extra repository lib and the linked
// project CL, whose repository is app, with the functions NewProject gives
// it on the docker d.
func extrasFixture(t *testing.T) (f *fixture, d *dockerVolumes, pr cinderline.Project) {
	t.Helper()
	keyring.MockInit()
	d = &dockerVolumes{in: map[string][]string{}, down: map[string]bool{}}
	f = newFixture(t)
	linked := config.Project{URL: cfg.URL, Workspace: cfg.Workspace, Key: "CL", Repository: appURL}
	f.p.Config.ExtraRepositories = []config.ExtraRepository{{URL: libURL}}
	f.p.Others = []config.Project{linked}
	for _, s := range []struct {
		p config.Project
		k secrets.Kind
	}{{cfg, secrets.GitToken}, {f.p.Config, secrets.ExtraGitToken(libURL)}, {linked, secrets.GitToken}} {
		if _, err := f.p.Secrets.Set(s.p, s.k, "token"); err != nil {
			t.Fatal(err)
		}
	}
	built, err := NewProject(t.Context(), f.p.Config, nil, f.p.Secrets, f.p.State, &environment.Docker{Project: cfg.ID(), Exec: d.exec, Log: discard()}, discard())
	if err != nil {
		t.Fatal(err)
	}
	f.p.fetchExtras, f.p.removeExtras = built.fetchExtras, built.removeExtras
	f.p.prepare = func(context.Context, *environment.Compose, func(string)) (int64, tools.Mount, error) {
		return 0, tools.Mount{}, nil
	}
	pr = proj
	pr.LinkedProjects = []cinderline.LinkedProject{{Key: "CL", BaseBranch: "main"}}
	return f, d, pr
}

// copyOf are the volumes of run ref once everything is fetched.
func copyOf(ref string) map[string][]string {
	return map[string][]string{"cinderline-CSR-extra-" + ref: {"lib"}, "cinderline-CSR-linked-" + ref: {"CL/app"}}
}

func mountsOf(ref string) []string {
	return []string{"-v", "cinderline-CSR-extra-" + ref + ":/extra:ro", "-v", "cinderline-CSR-linked-" + ref + ":/linked:ro"}
}

func sameVolumes(a, b map[string][]string) bool { return maps.EqualFunc(a, b, slices.Equal) }

// While a team run works, a Project Manager run starts, works and ends: the
// team run's copy stays as it is, and the manager has its own.
func TestARunLeavesAnotherRunsCopyAlone(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(f *fixture, d *dockerVolumes, pr *cinderline.Project) // before the manager run
		mounts []string                                                   // of the manager's turn
	}{
		{"everything fetched", func(*fixture, *dockerVolumes, *cinderline.Project) {}, mountsOf("CSR-2")},
		{"a fetch fails", func(_ *fixture, d *dockerVolumes, _ *cinderline.Project) { d.down[libURL] = true }, mountsOf("CSR-2")[2:]},
		{"removed from the settings", func(f *fixture, _ *dockerVolumes, pr *cinderline.Project) {
			f.p.Config.ExtraRepositories, pr.LinkedProjects = nil, nil
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, d, pr := extrasFixture(t)
			manager := &client.Fake{Runs: []client.RunReply{ok("s-2", "Planned.")}}
			var during map[string][]string
			manager.OnRun = func(client.Turn) { during = d.now() }
			f.cl.Runs = []client.RunReply{ok("s-1", "Done.")}
			f.cl.OnRun = func(client.Turn) {
				// The manager's config is a newer version of the project (Renew).
				next := &fixture{p: &Project{}}
				*next.p = *f.p
				next.p.Clients = map[string]client.Client{"claude": manager}
				tt.change(next, d, &pr)
				if _, err := next.p.run(context.Background(), (&fakeApp{onNext: stepsOf(managerRun)}).client(t), pr, managerJob(), managerSlot); err != nil {
					t.Error(err)
				}
				if got := d.now(); !sameVolumes(got, copyOf("CSR-1")) {
					t.Errorf("volumes after the manager run %v, want the team run's %v", got, copyOf("CSR-1"))
				}
			}
			f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}, {Dir: "/runs/CSR-2"}}
			f.ws.Removes = []error{nil}
			if _, err := f.p.run(context.Background(), (&fakeApp{onNext: stepsOf(runNew)}).client(t), pr, soloJob(), 0); err != nil {
				t.Fatal(err)
			}
			team, mgr := turns(f.cl), turns(manager)
			if len(team) != 1 || len(mgr) != 1 {
				t.Fatalf("%d team and %d manager turns, want one each", len(team), len(mgr))
			}
			if !slices.Equal(team[0].Tools.Args, mountsOf("CSR-1")) || !slices.Equal(mgr[0].Tools.Args, tt.mounts) {
				t.Errorf("team mounts %q, manager mounts %q; want %q and %q", team[0].Tools.Args, mgr[0].Tools.Args, mountsOf("CSR-1"), tt.mounts)
			}
			for vol, repos := range copyOf("CSR-1") {
				if !slices.Equal(during[vol], repos) {
					t.Errorf("%s holds %q during the manager's turn, want %q", vol, during[vol], repos)
				}
			}
			if got := d.now(); len(got) != 0 {
				t.Errorf("volumes left after both runs: %v", got)
			}
		})
	}
}

// The copy goes however the run ends.
func TestTheCopyGoesWithItsRun(t *testing.T) {
	for _, tt := range []struct {
		name  string
		steps []string
		setup func(f *fixture, cancel func())
		turns int
	}{
		{"finished", []string{runNew}, func(*fixture, func()) {}, 1},
		{"stopped by Cinderline", []string{runNew, `{"kind":"stop"}`, `{"kind":"done","session":"paused"}`}, func(f *fixture, _ func()) {
			f.cl.OnRun = func(client.Turn) { f.p.stopTurn("CSR-1") }
		}, 1},
		{"the runner stops", []string{runNew}, func(f *fixture, cancel func()) {
			f.cl.OnRun = func(client.Turn) { cancel() }
		}, 1},
		{"turn failed", []string{runNew}, func(f *fixture, _ func()) {
			f.cl.Runs = []client.RunReply{{Err: errors.New("exit 1")}}
		}, 1},
		{"prepare failed", nil, func(f *fixture, _ func()) {
			f.ws.Prepares = []workspace.PrepareReply{{Err: errors.New("no clone")}}
		}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, d, pr := extrasFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.cl.Runs = []client.RunReply{ok("s-1", "Done.")}
			tt.setup(f, cancel)
			fetched := false
			remove := f.p.removeExtras
			f.p.removeExtras = func(ctx context.Context, ref string) error {
				fetched = sameVolumes(d.now(), copyOf("CSR-1"))
				return remove(ctx, ref)
			}
			if started, err := f.p.run(ctx, (&fakeApp{onNext: stepsOf(tt.steps...)}).client(t), pr, soloJob(), 0); !started || err != nil {
				t.Fatalf("run = %v, %v", started, err)
			}
			if n := len(turns(f.cl)); n != tt.turns {
				t.Errorf("%d turns, want %d", n, tt.turns)
			}
			if got := d.now(); !fetched || len(got) != 0 {
				t.Errorf("fetched %v, volumes left %v; want a copy during the run and none after it", fetched, got)
			}
		})
	}
}

// A copy that an earlier run of the issue left and that cannot be removed is
// never read: nothing is mounted, and each repository gets its note.
func TestAStaleCopyIsNotMounted(t *testing.T) {
	f, d, pr := extrasFixture(t)
	d.in, d.stay = copyOf("CSR-1"), true
	f.cl.Runs = []client.RunReply{ok("s-1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew)}
	if _, err := f.p.run(context.Background(), app.client(t), pr, soloJob(), 0); err != nil {
		t.Fatal(err)
	}
	if tr := turns(f.cl); len(tr) != 1 || len(tr[0].Tools.Args) != 0 {
		t.Errorf("turns %+v, want one without a mount", tr)
	}
	if ws := app.requests()[0].Workspace; len(ws.Notes) != 2 || len(ws.ExtraRepositories) != 0 {
		t.Errorf("notes %q, extra repositories %+v; want a note for each repository and none fetched", ws.Notes, ws.ExtraRepositories)
	}
}
