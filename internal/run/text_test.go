package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// CLR-344: each sentence a step's report carries in error or reason goes
// with its code and values, its text as it was; a code another package
// gave an error or a forge's state goes as it is.
func TestStepTextCodes(t *testing.T) {
	const resolve = `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`
	conflict := func(f *fixture) {
		f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
		f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
		f.ws.Resets = []error{nil}
		f.cl.Runs = []client.RunReply{ok("r1", "Merged.")}
	}
	publish := func(f *fixture) {
		f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: false}}
		f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u"}}}
	}
	check := `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`
	for _, tc := range []struct {
		code   string
		steps  []string
		setup  func(*fixture, *cinderline.Project, *cinderline.Job)
		reason bool // the code is the reason's, not the error's
		text   string
		values text.Values
	}{
		{"usage_limit", []string{runNew}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			f.cl.Runs = []client.RunReply{{Result: client.Result{HitUsageLimit: true}, Err: text.Wrap(errors.New("claude: usage limit reached"), "usage_limit", text.Values{"client": "claude"})}}
		}, false, "claude: usage limit reached", text.Values{"client": "claude"}},
		{"client_not_run", []string{strings.Replace(runNew, `"Coder"`, `"Helper"`, 1)}, func(_ *fixture, _ *cinderline.Project, j *cinderline.Job) {
			j.Team.Agents = append(j.Team.Agents, cinderline.TeamAgent{Name: "Helper", Client: "codex"})
		}, false, "agent Helper runs on codex, which this runner does not run", text.Values{"agent": "Helper", "client": "codex"}},
		{"no_prompt", []string{strings.Replace(runNew, `"Do it."`, `" "`, 1)}, func(*fixture, *cinderline.Project, *cinderline.Job) {},
			false, "the step has no prompt", nil},
		{"no_check_command", []string{check}, func(_ *fixture, p *cinderline.Project, _ *cinderline.Job) { p.CheckCommand = "" },
			false, "the project has no check command", nil},
		{"check_not_run", []string{check}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			f.env.Runs = []environment.RunReply{{Err: errors.New("no such image")}}
		}, false, "the check could not run: no such image", text.Values{"error": "no such image"}},
		{"merge_not_verified", []string{`{"kind":"publish","resolve_conflicts":true}`, resolve}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			conflict(f)
			f.ws.Cleans = []workspace.BoolReply{{Yes: false}}
		}, false, "the runner could not verify the merge with main, so it undid it", text.Values{"base": "main"}},
		{"merge_not_verified_error", []string{`{"kind":"publish","resolve_conflicts":true}`, resolve}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			conflict(f)
			f.ws.Cleans = []workspace.BoolReply{{Err: errors.New("git status failed")}}
		}, false, "the runner could not verify the merge with main, so it undid it (git status failed)", text.Values{"base": "main", "error": "git status failed"}},
		{"push_failed", []string{`{"kind":"stop"}`}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			f.ws.Pushes = []error{text.Wrap(errors.New("rejected"), "push_failed", text.Values{"branch": "cinderline/CSR-1", "error": "rejected"})}
		}, false, "rejected", text.Values{"branch": "cinderline/CSR-1", "error": "rejected"}},
		{"merge_refused", []string{`{"kind":"publish","merge":true}`}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			publish(f)
			f.fg.Merges = []error{forge.RefusedError("Forgejo", 405, "not mergeable")}
		}, true, "The forge refused to merge the pull request: Forgejo answered 405: not mergeable", text.Values{"forge": "Forgejo", "status": 405, "message": "not mergeable"}},
		{"merge_dropped_gitlab_status", []string{`{"kind":"publish","merge":true}`}, func(f *fixture, _ *cinderline.Project, _ *cinderline.Job) {
			publish(f)
			f.fg.Merges = []error{nil}
			f.fg.MergeStates = fill(int(mergeLimit/mergeEvery)+1, forge.MergeStateReply{State: forge.MergePending, Head: "abc123",
				Unscheduled: "GitLab has no merge of it scheduled; its merge status is not_approved", UnscheduledCode: text.Coded{Code: "merge_dropped_gitlab_status", Values: text.Values{"status": "not_approved"}}})
		}, true, "The forge dropped the scheduled merge without merging: GitLab has no merge of it scheduled; its merge status is not_approved", text.Values{"status": "not_approved"}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f, p, j := newFixture(t), proj, soloJob()
			tc.setup(f, &p, &j)
			app := &fakeApp{onNext: stepsOf(tc.steps...)}
			if _, err := f.p.run(context.Background(), app.client(t), p, j, 0); err != nil {
				t.Fatal(err)
			}
			lasts := app.lasts()
			l := lasts[len(lasts)-1]
			got, code, values := l.Error, l.ErrorCode, l.ErrorValues
			if tc.reason {
				got, code, values = l.Reason, l.ReasonCode, l.ReasonValues
			}
			// Through JSON a number is a float64, printed the same.
			if deref(got) != tc.text || code != tc.code || fmt.Sprint(values) != fmt.Sprint(tc.values) {
				t.Errorf("sent %q, %q %v; want %q, %q %v", deref(got), code, values, tc.text, tc.code, tc.values)
			}
		})
	}
}
