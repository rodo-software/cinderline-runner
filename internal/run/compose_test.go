package run

import (
	"context"
	"reflect"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// overlapEnv runs during, once, inside the first turn of CSR-1.
type overlapEnv struct {
	*environment.Fake
	during func()
}

func (e *overlapEnv) Run(ctx context.Context, s environment.Spec) (string, error) {
	if during := e.during; during != nil && s.Issue == "CSR-1" {
		e.during = nil
		during()
	}
	return e.Fake.Run(ctx, s)
}

// CLR-525: the environment settings change in the app while a run is in
// flight, and another run prepares with the new ones: every turn and check
// runs in the compose file of its own run's prepare.
func TestOverlappingRunsKeepTheirOwnCompose(t *testing.T) {
	docker, other := proj, proj
	docker.Environment = "docker"
	other.Environment, other.ComposeFile, other.AgentService = "docker", "ci/compose.yml", "app"
	inDocker := &environment.Compose{Base: "main", File: environment.DefaultComposeFile, Service: environment.DefaultAgentService}
	inOther := &environment.Compose{Base: "main", File: "ci/compose.yml", Service: "app"}
	for _, tt := range []struct {
		name                  string
		first, second         cinderline.Project
		wantFirst, wantSecond *environment.Compose
	}{
		{"switched to docker", proj, docker, nil, inDocker},
		{"switched to default", docker, proj, inDocker, nil},
		{"another file and service", docker, other, inDocker, inOther},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-1"}, {Dir: "/runs/CSR-2"}}
			f.ws.Removes = []error{nil}
			var prepared []*environment.Compose
			f.p.prepare = func(_ context.Context, c *environment.Compose, _ func(string)) (int64, tools.Mount, error) {
				prepared = append(prepared, c)
				return 0, tools.Mount{}, nil
			}
			f.env.Runs = make([]environment.RunReply, 4)
			env := &overlapEnv{Fake: f.env}
			f.p.Env = env
			f.p.Clients["claude"] = &client.CLI{
				Name: "claude", Project: "CSR", Env: env,
				Exec: func(context.Context, []string, ...string) (string, error) { return "", nil },
			}
			app := &fakeApp{onNext: perRef(map[string][]string{"CSR-1": {runNew, runNew, checkStep}, "CSR-2": {managerRun}})}
			c := app.client(t)
			env.during = func() {
				if _, err := f.p.run(context.Background(), c, tt.second, managerJob(), managerSlot); err != nil {
					t.Error(err)
				}
			}
			if _, err := f.p.run(context.Background(), c, tt.first, soloJob(), 0); err != nil {
				t.Fatal(err)
			}
			if want := []*environment.Compose{tt.wantFirst, tt.wantSecond}; !reflect.DeepEqual(prepared, want) {
				t.Errorf("prepared %+v, want %+v", prepared, want)
			}
			ran := map[string]int{}
			for _, call := range f.env.Calls() {
				if call.Method != "Run" {
					continue // Drop
				}
				s := call.Args[0].(environment.Spec)
				ran[s.Issue]++
				want := tt.wantFirst
				if s.Issue == "CSR-2" {
					want = tt.wantSecond
				}
				if !reflect.DeepEqual(s.Compose, want) {
					t.Errorf("%s ran %q in %+v, want %+v", s.Issue, s.Cmd[0], s.Compose, want)
				}
			}
			if ran["CSR-1"] != 3 || ran["CSR-2"] != 1 {
				t.Errorf("containers per run = %v, want two turns and a check of CSR-1, one turn of CSR-2", ran)
			}
		})
	}
}
