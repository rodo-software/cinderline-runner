package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// CLR-245: a merge request the forge refused gives the forge's own words,
// without the request's URL; an error that is not the forge's answer, or a
// 5xx, gives none, so the agent is not sent back for it.
func TestRefusalPerForge(t *testing.T) {
	ctx := context.Background()
	gh, _ := recorded(t, "https://github.com/willem/cinderline.git", reply{200, `{"number":7,"node_id":"x"}`}, githubRepo,
		reply{200, `{"errors":[{"message":"Pull request Pull request is in unstable status"}]}`})
	gl, _ := recordedGitLab(t, "https://gitlab.com/group/sub/repo.git", reply{405, `{"message":"405 Method Not Allowed"}`})
	fj, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{409, `{"message":"required approvals missing"}`})
	bb, _ := recordedBitbucket(t)
	for _, tt := range []struct {
		forge string
		err   error
		want  string // "": no reason
	}{
		{"GitHub", gh.RequestMerge(ctx, PullRequest{Number: 7}, false), "GitHub answered 200: Pull request Pull request is in unstable status"},
		{"GitLab", gl.RequestMerge(ctx, PullRequest{Number: 5}, false), "GitLab answered 405: 405 Method Not Allowed"},
		{"Forgejo", fj.RequestMerge(ctx, PullRequest{Number: 7}, false), "Forgejo answered 409: required approvals missing"},
		// The runner never asks Bitbucket; the agent cannot change that.
		{"Bitbucket", bb.RequestMerge(ctx, PullRequest{Number: 7}, false), ""},
		{"server error", RefusedError("GitLab", http.StatusBadGateway, "bad gateway"), ""},
		{"no answer", errors.New("dial tcp: connection refused"), ""},
		{"cancelled", context.Canceled, ""},
		{"none", nil, ""},
		{"helper", RefusedError("Forgejo", 405, "not mergeable"), "Forgejo answered 405: not mergeable"},
	} {
		got, v := Refusal(tt.err)
		if got != tt.want {
			t.Errorf("%s: Refusal(%v) = %q, want %q", tt.forge, tt.err, got, tt.want)
		}
		// The values are the words apart, for the merge_refused code (CLR-344).
		if words := fmt.Sprintf("%v answered %v: %v", v["forge"], v["status"], v["message"]); got != "" && (words != got || len(v) != 3) {
			t.Errorf("%s: Refusal values %v, want the parts of %q", tt.forge, v, got)
		}
		if strings.Contains(got, "http") {
			t.Errorf("%s: Refusal = %q carries a URL", tt.forge, got)
		}
	}
}

// CLR-245: an open pull request whose checks all finished without a
// failure, and of which the forge has no merge scheduled, says so in
// Unscheduled; one with a merge scheduled, a running check or a failure does
// not. GitHub reads auto_merge from the list, GitLab merge_when_pipeline_succeeds
// and detailed_merge_status from the single merge request.
func TestUnscheduledPerForge(t *testing.T) {
	ctx := context.Background()
	ghPull := func(autoMerge string) reply {
		return reply{200, `[{"head":{"sha":"abc"},"merged_at":null,"state":"open","auto_merge":` + autoMerge + `}]`}
	}
	noRuns, none := reply{200, `{"check_runs":[]}`}, reply{200, `{"state":"pending","statuses":[]}`}
	noActions := reply{200, `{"workflow_runs":[]}`}
	running := reply{200, `{"check_runs":[{"status":"in_progress","conclusion":null}]}`}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    string
		code    text.Coded
	}{
		{"dropped", []reply{ghPull(`null`), noRuns, none, noActions}, "GitHub has no auto-merge enabled on it", text.Coded{Code: "merge_dropped_github"}},
		{"scheduled", []reply{ghPull(`{"merge_method":"squash"}`), noRuns, none, noActions}, "", text.Coded{}},
		{"running", []reply{ghPull(`null`), running, none}, "", text.Coded{}},
	} {
		g, _ := recorded(t, "https://github.com/willem/cinderline.git", tt.replies...)
		s, err := g.MergeState(ctx, "cinderline/EMBER-1", "main", false)
		if err != nil || s.Unscheduled != tt.want || !reflect.DeepEqual(s.UnscheduledCode, tt.code) {
			t.Errorf("GitHub %s: Unscheduled = %q %+v, %v; want %q %+v", tt.name, s.Unscheduled, s.UnscheduledCode, err, tt.want, tt.code)
		}
	}

	mr := reply{200, `[{"iid":5,"state":"opened"}]`}
	one := func(fields string) reply { return reply{200, `{"sha":"abc",` + fields + `}`} }
	noStatuses := reply{200, `[]`}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    string
		code    text.Coded
	}{
		{"dropped", []reply{mr, one(`"head_pipeline":{"id":9,"status":"success"},"merge_when_pipeline_succeeds":false,"detailed_merge_status":"not_approved"`), noStatuses},
			"GitLab has no merge of it scheduled; its merge status is not_approved", text.Coded{Code: "merge_dropped_gitlab_status", Values: text.Values{"status": "not_approved"}}},
		{"dropped without a status", []reply{mr, one(`"head_pipeline":null,"merge_when_pipeline_succeeds":false`), noStatuses},
			"GitLab has no merge of it scheduled", text.Coded{Code: "merge_dropped_gitlab"}},
		{"scheduled", []reply{mr, one(`"head_pipeline":{"id":9,"status":"success"},"merge_when_pipeline_succeeds":true,"detailed_merge_status":"not_approved"`), noStatuses}, "", text.Coded{}},
		{"running", []reply{mr, one(`"head_pipeline":{"id":9,"status":"running"},"merge_when_pipeline_succeeds":false`), noStatuses}, "", text.Coded{}},
		{"failed", []reply{mr, one(`"head_pipeline":null,"merge_when_pipeline_succeeds":false`), {200, `[{"name":"jenkins","status":"failed"}]`}}, "", text.Coded{}},
	} {
		g, _ := recordedGitLab(t, "https://gitlab.com/group/sub/repo.git", tt.replies...)
		s, err := g.MergeState(ctx, "cinderline/EMBER-1", "main", false)
		if err != nil || s.Unscheduled != tt.want || !reflect.DeepEqual(s.UnscheduledCode, tt.code) {
			t.Errorf("GitLab %s: Unscheduled = %q %+v, %v; want %q %+v", tt.name, s.Unscheduled, s.UnscheduledCode, err, tt.want, tt.code)
		}
	}

	// Forgejo's API does not say whether a merge is scheduled.
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"number":7,"state":"open","head":{"ref":"cinderline/EMBER-1","sha":"abc","label":"cinderline/EMBER-1"}}]`},
		reply{200, `{"state":"success","statuses":[]}`})
	if s, err := f.MergeState(ctx, "cinderline/EMBER-1", "main", false); err != nil || s.State != MergePending || s.Unscheduled != "" {
		t.Errorf("Forgejo: MergeState = %+v, %v; want pending without Unscheduled", s, err)
	}
}

// The fake passes Unscheduled through.
func TestFakeUnscheduled(t *testing.T) {
	f := &Fake{MergeStates: []MergeStateReply{{State: MergePending, Unscheduled: "dropped"}}}
	if s, _ := f.MergeState(context.Background(), "b", "main", false); s.Unscheduled != "dropped" {
		t.Errorf("Unscheduled = %q", s.Unscheduled)
	}
}

// CLR-366: only a 401, 403 or 404 answer is permanent; a 429, a 5xx and no
// answer at all are tried again. A 403 that says a rate limit stands is not
// permanent either (CLR-466).
func TestPermanent(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{RefusedError("GitHub", http.StatusUnauthorized, "Bad credentials"), true},
		{fmt.Errorf("check runs: %w", RefusedError("GitHub", http.StatusForbidden, "Resource not accessible")), true},
		{RefusedError("Forgejo", http.StatusNotFound, "not found"), true},
		{&apiError{forge: "GitHub", status: http.StatusForbidden, message: "rate limit", retryAfter: "60"}, false},
		{&apiError{forge: "GitHub", status: http.StatusForbidden, message: "rate limit", rateRemaining: "0"}, false},
		{&apiError{forge: "GitHub", status: http.StatusForbidden, message: "no Checks permission", rateRemaining: "4999"}, true},
		{RefusedError("GitHub", http.StatusTooManyRequests, "rate limit"), false},
		{RefusedError("GitLab", http.StatusInternalServerError, "oops"), false},
		{errors.New("dial tcp: connection refused"), false},
		{nil, false},
	} {
		if got := Permanent(tt.err); got != tt.want {
			t.Errorf("Permanent(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}
