package run

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-207: the check container mounts only the issue's own folder of the
// runs volume, at the clone's usual path, and the repo read-only: never the
// whole runs volume with the other issues' clones.
func TestTheCheckMountsOnlyTheIssuesClone(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	f.env.Runs = []environment.RunReply{{}}
	app := &fakeApp{onNext: stepsOf(runNew, checkStep, `{"kind":"stop"}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	calls := f.env.Calls()
	if len(calls) != 1 {
		t.Fatalf("environment calls = %+v, want the check's one", calls)
	}
	want := []string{
		"-v", "cinderline-CSR-repo:/repo:ro",
		"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-1,volume-subpath=CSR-1,volume-nocopy",
	}
	if got := calls[0].Args[0].(environment.Spec).Mounts; !slices.Equal(got, want) {
		t.Errorf("check mounts %q, want %q", got, want)
	}
}

// CLR-364: the check runs the command the step carries, which wins over the
// one from the run's start; a step without it (an app from before CL-605)
// runs the run's.
func TestTheCheckRunsTheStepsCommand(t *testing.T) {
	for _, tc := range []struct {
		name, job, step, want string
		err                   error
		outcome               string
	}{
		{"added during the run, passed", "", `"make check"`, "make check", nil, "passed"},
		{"added during the run, failed", "", `"make check"`, "make check", exitError(1), "failed"},
		{"changed during the run", "a", `"b"`, "b", nil, "passed"},
		{"older app", "a", "", "a", nil, "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, p := newFixture(t), proj
			p.CheckCommand = tc.job
			f.env.Runs = []environment.RunReply{{Err: tc.err}}
			step := `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`
			if tc.step != "" {
				step = `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"},"check_command":` + tc.step + `}`
			}
			app := &fakeApp{onNext: stepsOf(step)}
			if _, err := f.p.run(context.Background(), app.client(t), p, soloJob(), 0); err != nil {
				t.Fatal(err)
			}
			calls := f.env.Calls()
			if len(calls) != 1 {
				t.Fatalf("environment calls = %+v, want the check's one", calls)
			}
			if got := calls[0].Args[0].(environment.Spec).Cmd; !slices.Equal(got, []string{"sh", "-c", tc.want}) {
				t.Errorf("check ran %q, want sh -c %q", got, tc.want)
			}
			if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != tc.outcome {
				t.Errorf("lasts = %+v, want %s", lasts, tc.outcome)
			}
		})
	}
}

// CLR-631: the check's container gets the merge base and the changed paths
// of the whole branch, a sub-issue's check too. A fact that cannot be given
// is not set, never empty or cut, and the check runs all the same.
func TestTheCheckGetsWhatTheBranchChanged(t *testing.T) {
	const base = "CINDERLINE_BASE_COMMIT=b1"
	fits := strings.Repeat("a", maxChangedFiles)
	for _, tc := range []struct {
		name  string
		reply workspace.ChangedFilesReply
		want  []string
	}{
		{"changed", workspace.ChangedFilesReply{Base: "b1", Files: []string{"a b", `q"$(x)`, "é"}}, []string{base, "CINDERLINE_CHANGED_FILES=a b\nq\"$(x)\né"}},
		{"nothing changed", workspace.ChangedFilesReply{Base: "b1"}, []string{base, "CINDERLINE_CHANGED_FILES="}},
		{"at the limit", workspace.ChangedFilesReply{Base: "b1", Files: []string{fits}}, []string{base, "CINDERLINE_CHANGED_FILES=" + fits}},
		{"over the limit", workspace.ChangedFilesReply{Base: "b1", Files: []string{fits[1:], "b"}}, []string{base}},
		{"a newline in a path", workspace.ChangedFilesReply{Base: "b1", Files: []string{"a\nb"}}, []string{base}},
		{"a path that is not UTF-8", workspace.ChangedFilesReply{Base: "b1", Files: []string{"a\xff"}}, []string{base}},
		{"no list", workspace.ChangedFilesReply{Base: "b1", Err: errors.New("diff")}, []string{base}},
		{"no base", workspace.ChangedFilesReply{Err: errors.New("no base")}, nil},
	} {
		for _, ref := range []string{"CSR-1", "CSR-1.2"} {
			t.Run(tc.name+" "+ref, func(t *testing.T) {
				f := newFixture(t)
				f.ws.ChangedLists = []workspace.ChangedFilesReply{tc.reply}
				f.env.Runs = []environment.RunReply{{}}
				app := &fakeApp{onNext: stepsOf(strings.Replace(checkStep, "CSR-1", ref, 1))}
				if _, err := f.run(t, app); err != nil {
					t.Fatal(err)
				}
				if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "passed" {
					t.Fatalf("lasts = %+v, want passed", lasts)
				}
				if got := f.env.Calls()[0].Args[0].(environment.Spec).Env; !slices.Equal(got, tc.want) {
					t.Errorf("env = %.200q, want %.200q", got, tc.want)
				}
				if i := slices.IndexFunc(f.ws.Calls(), func(c workspace.Call) bool { return c.Method == "ChangedFiles" }); i < 0 || !slices.Equal(f.ws.Calls()[i].Args, []any{"/runs/CSR-1", "main"}) {
					t.Errorf("workspace calls %v, want ChangedFiles of the run's clone against main", f.ws.Calls())
				}
			})
		}
	}
}
