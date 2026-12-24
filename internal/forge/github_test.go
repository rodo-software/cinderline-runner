package forge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// The GitHub forge against recorded answers instead of a network.

const testToken = "secret-token"

type reply struct {
	status int
	body   string
}

type request struct {
	method, url string
	header      http.Header
	body        map[string]any
}

// recorded returns a GitHub Forge for repository whose requests are recorded
// and answered with replies in order.
func recorded(t *testing.T, repository string, replies ...reply) (*GitHub, *[]request) {
	t.Helper()
	g, err := NewGitHub(repository, testToken)
	if err != nil {
		t.Fatal(err)
	}
	var reqs *[]request
	g.HTTP, reqs = recorder(t, replies)
	return g, reqs
}

// recorder is an HTTP client that records its requests and answers them
// with replies in order.
func recorder(t *testing.T, replies []reply) (*http.Client, *[]request) {
	var reqs []request
	c := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		req := request{method: r.Method, url: r.URL.String(), header: r.Header}
		if r.Body != nil {
			data, _ := io.ReadAll(r.Body)
			if len(data) > 0 {
				if err := json.Unmarshal(data, &req.body); err != nil {
					t.Errorf("request body %q: %v", data, err)
				}
			}
		}
		reqs = append(reqs, req)
		w := httptest.NewRecorder()
		if len(replies) == 0 {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
			return w.Result(), nil
		}
		w.WriteHeader(replies[0].status)
		io.WriteString(w, replies[0].body)
		replies = replies[1:]
		return w.Result(), nil
	})}
	t.Cleanup(func() {
		if len(replies) > 0 {
			t.Errorf("%d replies left unused", len(replies))
		}
	})
	return c, &reqs
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func urls(reqs []request) []string {
	var out []string
	for _, r := range reqs {
		out = append(out, r.method+" "+r.url)
	}
	return out
}

func wantURLs(t *testing.T, reqs []request, want ...string) {
	t.Helper()
	if got := urls(reqs); !reflect.DeepEqual(got, want) {
		t.Errorf("requests =\n%q\nwant\n%q", got, want)
	}
}

// githubRepo is GitHub's answer for the repository with the merge settings a
// token without contents:write sees: none, so RequestMerge squashes.
var githubRepo = reply{200, `{"default_branch":"main"}`}

var input = PullRequestInput{Branch: "cinderline/EMB-3", Base: "main", Title: "T", Body: "B"}

// parseRepository treats github.com as GitHub, in every https URL
// form and "parseRepository keeps an https port for the clone, the push and
// the API" (its GitHub Enterprise side). Telling GitHub from other forges by
// host is the forge choice's, not this file's.
func TestGitHubRepositoryForms(t *testing.T) {
	for _, tt := range []struct{ repository, api string }{
		{"https://github.com/willem/cinderline.git", "https://api.github.com/repos/willem/cinderline"},
		{"https://GitHub.com/willem/cinderline", "https://api.github.com/repos/willem/cinderline"},
		{"https://github.com:443/willem/cinderline/", "https://api.github.com/repos/willem/cinderline"},
		{"https://ghe.example.com:8443/team/app.git", "https://ghe.example.com:8443/api/v3/repos/team/app"},
	} {
		g, reqs := recorded(t, tt.repository, reply{200, `{"default_branch":"main"}`})
		if _, err := g.DefaultBranch(context.Background()); err != nil {
			t.Errorf("%s: %v", tt.repository, err)
		}
		wantURLs(t, *reqs, "GET "+tt.api)
	}

	for _, bad := range []string{"ext::sh -c evil", "ssh://git@host.example/o/r", "git@host.example:o/r", "https://user:pw@host.example/o/r", "https://github.com/group/sub/repo", "https://github.com/repo", "http://github.com/o/r", ""} {
		if _, err := NewGitHub(bad, testToken); err == nil {
			t.Errorf("NewGitHub(%q) succeeded", bad)
		}
	}
}

func TestGitHubDefaultBranch(t *testing.T) {
	g, _ := recorded(t, "https://github.com/willem/cinderline", reply{200, `{"default_branch":"develop"}`})
	if b, err := g.DefaultBranch(context.Background()); b != "develop" || err != nil {
		t.Errorf("DefaultBranch = %q, %v", b, err)
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline", reply{404, `{"message":"Not Found"}`})
	if _, err := g.DefaultBranch(context.Background()); err == nil || !strings.Contains(err.Error(), "404: Not Found") {
		t.Errorf("DefaultBranch on a 404 = %v", err)
	}
}

// A GitHub pull request is opened with a bearer header and GitHub's API headers.
func TestGitHubOpenPullRequest(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{201, `{"number":7,"html_url":"u","node_id":"PR_1"}`})

	pr, err := g.OpenPullRequest(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if pr != (PullRequest{Number: 7, URL: "u"}) {
		t.Errorf("pull request = %+v", pr)
	}
	wantURLs(t, *reqs, "POST https://api.github.com/repos/willem/cinderline/pulls")
	r := (*reqs)[0]
	for h, want := range map[string]string{
		"Authorization":        "Bearer " + testToken,
		"Accept":               "application/vnd.github+json",
		"X-Github-Api-Version": "2022-11-28",
		"User-Agent":           name.Name + "-runner",
		"Content-Type":         "application/json",
	} {
		if got := r.header.Get(h); got != want {
			t.Errorf("header %s = %q, want %q", h, got, want)
		}
	}
	if want := map[string]any{"head": "cinderline/EMB-3", "base": "main", "title": "T", "body": "B"}; !reflect.DeepEqual(r.body, want) {
		t.Errorf("body = %v, want %v", r.body, want)
	}
}

// The GitHub half of openPullRequest finds the pull request an
// earlier run opened: GitHub answers 422 when one is open.
func TestGitHubOpenPullRequestFindsEarlier(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{422, `{"message":"exists"}`},
		reply{200, `[{"number":2,"html_url":"u","head":{"ref":"cinderline/EMB-3"}}]`})

	pr, err := g.OpenPullRequest(context.Background(), input)
	if err != nil || pr != (PullRequest{Number: 2, URL: "u", AlreadyOpen: true}) {
		t.Errorf("OpenPullRequest = %+v, %v", pr, err)
	}
	wantURLs(t, *reqs,
		"POST https://api.github.com/repos/willem/cinderline/pulls",
		"GET https://api.github.com/repos/willem/cinderline/pulls?state=open&head=willem%3Acinderline%2FEMB-3")
}

// OpenPullRequest reports a refusal with the forge's answer.
func TestGitHubOpenPullRequestRefused(t *testing.T) {
	g, _ := recorded(t, "https://github.com/willem/cinderline.git",
		reply{422, `{"message":"No commits between main and cinderline/EMB-3"}`},
		reply{200, `[]`})

	_, err := g.OpenPullRequest(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "422: No commits between main") {
		t.Errorf("OpenPullRequest = %v, want the 422 and its message", err)
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{401, `{"message":"Bad credentials"}`})
	_, err = g.OpenPullRequest(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "401: Bad credentials") || strings.Contains(err.Error(), testToken) {
		t.Errorf("OpenPullRequest = %v, want the 401 without the token", err)
	}
}

func TestGitHubFindPullRequest(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `[{"number":2,"html_url":"u","head":{"ref":"cinderline/EMB-3"}}]`},
		reply{200, `[]`})
	ctx := context.Background()

	if pr, found, err := g.FindPullRequest(ctx, "cinderline/EMB-3", "main"); pr != (PullRequest{Number: 2, URL: "u"}) || !found || err != nil {
		t.Errorf("FindPullRequest = %+v, %v, %v", pr, found, err)
	}
	if pr, found, err := g.FindPullRequest(ctx, "cinderline/EMB-3", "main"); pr != (PullRequest{}) || found || err != nil {
		t.Errorf("FindPullRequest without one = %+v, %v, %v", pr, found, err)
	}
	if (*reqs)[0].url != "https://api.github.com/repos/willem/cinderline/pulls?state=open&head=willem%3Acinderline%2FEMB-3" {
		t.Errorf("url = %s", (*reqs)[0].url)
	}
}

// RequestMerge enables GitHub auto-merge over GraphQL. The
// pull request's node ID is read first: the Forge's PullRequest carries only
// its number.
func TestGitHubRequestMerge(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `{"number":7,"node_id":"PR_1"}`},
		reply{200, `{"default_branch":"main","allow_squash_merge":true,"allow_merge_commit":true,"allow_rebase_merge":true}`},
		reply{200, `{"data":{"enablePullRequestAutoMerge":{"clientMutationId":null}}}`})

	if err := g.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err != nil {
		t.Fatal(err)
	}
	wantURLs(t, *reqs,
		"GET https://api.github.com/repos/willem/cinderline/pulls/7",
		"GET https://api.github.com/repos/willem/cinderline",
		"POST https://api.github.com/graphql")
	r := (*reqs)[2]
	if r.header.Get("Authorization") != "Bearer "+testToken {
		t.Errorf("Authorization = %q", r.header.Get("Authorization"))
	}
	q, _ := r.body["query"].(string)
	if !strings.Contains(q, "enablePullRequestAutoMerge") || !strings.Contains(q, "mergeMethod: $method") {
		t.Errorf("query = %q", q)
	}
	if want := map[string]any{"id": "PR_1", "method": "SQUASH"}; !reflect.DeepEqual(r.body["variables"], want) {
		t.Errorf("variables = %v, want %v", r.body["variables"], want)
	}
}

// With now, RequestMerge merges directly, squashed and pinned to the head
// whose checks passed, when GitHub refuses auto-merge because the pull
// request can merge now. CLR-598: also when a newer push has since become
// the pull request's head, which GitHub then answers with a 409.
func TestGitHubRequestMergeCleanStatus(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `{"number":7,"node_id":"PR_1","head":{"sha":"newer"}}`},
		githubRepo,
		reply{200, `{"errors":[{"message":"Pull request Pull request is in clean status"}]}`},
		reply{200, `{"merged":true}`})

	if err := g.RequestMerge(context.Background(), PullRequest{Number: 7, Head: "abc123"}, true); err != nil {
		t.Fatal(err)
	}
	wantURLs(t, *reqs,
		"GET https://api.github.com/repos/willem/cinderline/pulls/7",
		"GET https://api.github.com/repos/willem/cinderline",
		"POST https://api.github.com/graphql",
		"PUT https://api.github.com/repos/willem/cinderline/pulls/7/merge")
	if want := map[string]any{"merge_method": "squash", "sha": "abc123"}; !reflect.DeepEqual((*reqs)[3].body, want) {
		t.Errorf("merge body = %v, want %v", (*reqs)[3].body, want)
	}
}

// RequestMerge uses the first merge method the repository allows, squash,
// merge commit, rebase, for the auto-merge and the direct merge, and squash
// when GitHub leaves the fields out (decision 2026-12-04-github-merge-method).
func TestGitHubRequestMergeMethod(t *testing.T) {
	for _, tt := range []struct {
		name, repo, graphql, rest string
	}{
		{"squash allowed", `{"allow_squash_merge":true,"allow_merge_commit":true,"allow_rebase_merge":true}`, "SQUASH", "squash"},
		{"squash off", `{"allow_squash_merge":false,"allow_merge_commit":true,"allow_rebase_merge":true}`, "MERGE", "merge"},
		{"only rebase", `{"allow_squash_merge":false,"allow_merge_commit":false,"allow_rebase_merge":true}`, "REBASE", "rebase"},
		{"fields absent", `{"default_branch":"main"}`, "SQUASH", "squash"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
				reply{200, `{"number":7,"node_id":"PR_1","head":{"sha":"abc123"}}`},
				reply{200, tt.repo},
				reply{200, `{"errors":[{"message":"Pull request Pull request is in clean status"}]}`},
				reply{200, `{"merged":true}`})
			if err := g.RequestMerge(context.Background(), PullRequest{Number: 7, Head: "abc123"}, true); err != nil {
				t.Fatal(err)
			}
			if len(*reqs) != 4 {
				t.Fatalf("requests = %q", urls(*reqs))
			}
			if want := map[string]any{"id": "PR_1", "method": tt.graphql}; !reflect.DeepEqual((*reqs)[2].body["variables"], want) {
				t.Errorf("variables = %v, want %v", (*reqs)[2].body["variables"], want)
			}
			if want := map[string]any{"merge_method": tt.rest, "sha": "abc123"}; !reflect.DeepEqual((*reqs)[3].body, want) {
				t.Errorf("merge body = %v, want %v", (*reqs)[3].body, want)
			}
		})
	}
}

// A refusal of the direct merge stays a refusal.
func TestGitHubRequestMergeCleanStatusRefused(t *testing.T) {
	for _, answer := range []reply{
		{405, `{"message":"Pull Request is not mergeable"}`},
		{409, `{"message":"Head branch was modified. Review and try the merge again."}`},
	} {
		g, _ := recorded(t, "https://github.com/willem/cinderline.git",
			reply{200, `{"number":7,"node_id":"PR_1","head":{"sha":"abc123"}}`},
			githubRepo,
			reply{200, `{"errors":[{"message":"Pull request Pull request is in clean status"}]}`},
			answer)
		err := g.RequestMerge(context.Background(), PullRequest{Number: 7, Head: "abc123"}, true)
		if want := strconv.Itoa(answer.status) + ": "; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RequestMerge = %v, want the %d", err, answer.status)
		}
	}
}

// CLR-355: on a base branch without protection GitHub cannot auto-merge;
// RequestMerge says so with ErrNoAutoMerge, which is no refusal, and merges
// nothing, as a check may still be to come. CLR-356: so does the first ask
// (not now) that GitHub answers with "clean status", which just after the
// push may come before CI started.
func TestGitHubRequestMergeWithoutProtection(t *testing.T) {
	for _, tt := range []struct {
		message string
		now     bool
	}{
		{"Pull request Protected branch rules not configured for this branch", false},
		{"Pull request Protected branch rules not configured for this branch", true},
		{"Pull request Pull request is in clean status", false},
	} {
		g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
			reply{200, `{"number":7,"node_id":"PR_1","head":{"sha":"abc123"}}`}, githubRepo,
			reply{200, `{"errors":[{"message":"` + tt.message + `"}]}`})

		err := g.RequestMerge(context.Background(), PullRequest{Number: 7, Head: "abc123"}, tt.now)
		if !errors.Is(err, ErrNoAutoMerge) {
			t.Fatalf("%q, now %v: RequestMerge = %v, want ErrNoAutoMerge", tt.message, tt.now, err)
		}
		if r, _ := Refusal(err); r != "" {
			t.Errorf("Refusal = %q, want none", r)
		}
		wantURLs(t, *reqs,
			"GET https://api.github.com/repos/willem/cinderline/pulls/7",
			"GET https://api.github.com/repos/willem/cinderline",
			"POST https://api.github.com/graphql")
	}
}

// GitHub Enterprise opens the pull request under /api/v3 and
// auto-merges over /api/graphql.
func TestGitHubEnterprise(t *testing.T) {
	g, reqs := recorded(t, "https://ghe.example.com/team/app.git",
		reply{201, `{"number":7,"html_url":"u","node_id":"PR_1"}`},
		reply{200, `{"number":7,"node_id":"PR_1"}`},
		githubRepo,
		reply{200, `{"data":{"enablePullRequestAutoMerge":null}}`})
	ctx := context.Background()
	in := input
	in.Base = "develop"

	pr, err := g.OpenPullRequest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.RequestMerge(ctx, pr, false); err != nil {
		t.Fatal(err)
	}
	wantURLs(t, *reqs,
		"POST https://ghe.example.com/api/v3/repos/team/app/pulls",
		"GET https://ghe.example.com/api/v3/repos/team/app/pulls/7",
		"GET https://ghe.example.com/api/v3/repos/team/app",
		"POST https://ghe.example.com/api/graphql")
	if (*reqs)[0].body["base"] != "develop" {
		t.Errorf("base = %v", (*reqs)[0].body["base"])
	}
	if (*reqs)[3].header.Get("Authorization") != "Bearer "+testToken {
		t.Errorf("Authorization = %q", (*reqs)[3].header.Get("Authorization"))
	}
}

// RequestMerge reports a refusal, also as GraphQL errors in a
// 200 and "requestMerge does not retry a 405 on GitHub".
func TestGitHubRequestMergeRefused(t *testing.T) {
	pr := reply{200, `{"number":7,"node_id":"x"}`}
	for _, tt := range []struct {
		answer reply
		want   string
	}{
		{reply{200, `{"errors":[{"message":"Auto merge is not allowed for this repository"}]}`}, "200: Auto merge is not allowed"},
		{reply{405, `{"message":"Please try again later"}`}, "405: Please try again later"},
	} {
		g, reqs := recorded(t, "https://github.com/willem/cinderline.git", pr, githubRepo, tt.answer)
		err := g.RequestMerge(context.Background(), PullRequest{Number: 7}, false)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("RequestMerge = %v, want %q", err, tt.want)
		}
		if len(*reqs) != 3 {
			t.Errorf("%d requests, want 3: no retry", len(*reqs))
		}
	}

	g, reqs := recorded(t, "https://github.com/willem/cinderline.git", reply{404, `{"message":"Not Found"}`})
	if err := g.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("RequestMerge of a missing pull request = %v", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1: no GraphQL call without a node ID", len(*reqs))
	}
}

// pullRequestOutcome on GitHub and "awaitMerge reads GitHub
// pull requests" (the merge wait reads MergeState by branch, decision 0091).
func TestGitHubMergeState(t *testing.T) {
	const list = "GET https://api.github.com/repos/willem/cinderline/pulls?state=all&head=willem%3Acinderline%2FEMBER-1"
	const checks = "GET https://api.github.com/repos/willem/cinderline/commits/abc/check-runs?per_page=100&page=1"
	const combined = "GET https://api.github.com/repos/willem/cinderline/commits/abc/status?per_page=100"
	const runs = "GET https://api.github.com/repos/willem/cinderline/actions/runs?head_sha=abc&per_page=100&page=1"
	pr := func(fields string) reply {
		return reply{200, `[{"head":{"sha":"abc"},"merged_at":null,"html_url":"https://github.com/willem/cinderline/pull/7",` + fields + `}]`}
	}
	none := reply{200, `{"state":"pending","statuses":[]}`} // GitHub's combined state of a commit without statuses
	for _, tt := range []struct {
		name    string
		replies []reply
		want    MergeState
		running bool
		urls    []string
	}{
		{"merged", []reply{pr(`"merged_at":"2026-11-04T10:00:00Z","state":"closed"`)}, MergeMerged, false, []string{list}},
		{"closed", []reply{pr(`"state":"closed"`)}, MergeClosed, false, []string{list}},
		{"failed checks", []reply{pr(`"state":"open"`),
			{200, `{"check_runs":[{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"timed_out"}]}`}, none}, MergeFailed, false, []string{list, checks, combined}},
		{"cancelled checks", []reply{pr(`"state":"open"`),
			{200, `{"check_runs":[{"status":"completed","conclusion":"cancelled"}]}`}, none}, MergeFailed, false, []string{list, checks, combined}},
		{"running checks", []reply{pr(`"state":"open"`),
			{200, `{"check_runs":[{"status":"in_progress","conclusion":null}]}`}, none}, MergePending, true, []string{list, checks, combined}},
		{"no checks", []reply{pr(`"state":"open"`), {200, `{"check_runs":[]}`}, none, {200, `{"workflow_runs":[]}`}}, MergePending, false, []string{list, checks, combined, runs}},
		// CLR-244: commit statuses, which external CI sets, count too.
		{"failed status", []reply{pr(`"state":"open"`), {200, `{"check_runs":[]}`},
			{200, `{"state":"failure","statuses":[{"state":"failure","context":"ci/jenkins"}]}`}}, MergeFailed, false, []string{list, checks, combined}},
		{"erred status", []reply{pr(`"state":"open"`), {200, `{"check_runs":[]}`},
			{200, `{"state":"error","statuses":[{"state":"error","context":"ci/jenkins"}]}`}}, MergeFailed, false, []string{list, checks, combined}},
		{"pending status", []reply{pr(`"state":"open"`), {200, `{"check_runs":[]}`},
			{200, `{"state":"pending","statuses":[{"state":"pending","context":"ci/jenkins"},{"state":"success","context":"ci/other"}]}`}}, MergePending, true, []string{list, checks, combined}},
		{"none", []reply{{200, `[]`}}, "", false, []string{list}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, reqs := recorded(t, "https://github.com/willem/cinderline.git", tt.replies...)
			s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if s.State != tt.want || s.Running != tt.running || err != nil {
				t.Errorf("MergeState = %q running %v, %v; want %q running %v", s.State, s.Running, err, tt.want, tt.running)
			}
			if wantURL := "https://github.com/willem/cinderline/pull/7"; tt.want != "" && s.URL != wantURL {
				t.Errorf("URL = %q, want %q", s.URL, wantURL)
			}
			wantURLs(t, *reqs, tt.urls...)
			if (*reqs)[0].header.Get("Authorization") != "Bearer "+testToken {
				t.Errorf("Authorization = %q", (*reqs)[0].header.Get("Authorization"))
			}
		})
	}
}

// CLR-244: check runs are read 100 to a page until a page is not full, and
// a failure on a later page counts.
func TestGitHubMergeStatePagesCheckRuns(t *testing.T) {
	passed := make([]string, 100)
	for i := range passed {
		passed[i] = `{"id":` + strconv.Itoa(i) + `,"name":"ok","status":"completed","conclusion":"success"}`
	}
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `[{"head":{"sha":"abc"},"state":"open"}]`},
		reply{200, `{"total_count":101,"check_runs":[` + strings.Join(passed, ",") + `]}`},
		reply{200, `{"total_count":101,"check_runs":[{"id":500,"name":"late","status":"completed","conclusion":"failure","app":{"slug":"github-actions"}}]}`},
		reply{200, `{"state":"success","statuses":[]}`})
	s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
	want := PullState{State: MergeFailed, Head: "abc", Failed: []Check{{Name: "late", job: "500"}}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("MergeState = %+v, %v; want %+v", s, err, want)
	}
	const commit = "GET https://api.github.com/repos/willem/cinderline/commits/abc"
	wantURLs(t, *reqs, "GET https://api.github.com/repos/willem/cinderline/pulls?state=all&head=willem%3Acinderline%2FEMBER-1",
		commit+"/check-runs?per_page=100&page=1", commit+"/check-runs?per_page=100&page=2", commit+"/status?per_page=100")
}

// pullRequestOutcome throws on an error answer (GitHub).
func TestGitHubMergeStateError(t *testing.T) {
	g, _ := recorded(t, "https://github.com/willem/cinderline.git", reply{401, `{"message":"no"}`})
	if _, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("MergeState = %v, want the 401", err)
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{502, `<html>Bad Gateway</html>`})
	if _, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("MergeState = %v, want the 502", err)
	}
}

// CSR-81 point 1: GitHub keeps a merged pull request's head ref after the
// branch is deleted, and the list by head owner:branch still answers it, so
// the merge status poll sees the merge.
func TestGitHubMergeStateAfterBranchDeletion(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `[{"number":53,"html_url":"https://github.com/willem/cinderline/pull/53","head":{"ref":"cinderline/EMBER-1","sha":"abc"},"merged_at":"2026-11-07T09:47:00Z","state":"closed"}]`})
	s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
	if s.State != MergeMerged || s.Head != "abc" || s.URL != "https://github.com/willem/cinderline/pull/53" || err != nil {
		t.Errorf("MergeState = %+v, %v; want merged, with its head and page (CLR-393)", s, err)
	}
	wantURLs(t, *reqs, "GET https://api.github.com/repos/willem/cinderline/pulls?state=all&head=willem%3Acinderline%2FEMBER-1")
}

// CLR-201: the failed checks are the check runs that failed, timed out or
// were cancelled, described by their output's title, else its summary; one
// not completed is running. Only a GitHub Actions run has a log. CLR-244:
// then the commit statuses that failed or erred, described by their
// description; a pending one is running. A check run keeps its output's
// title, summary and text as the text sent without a log.
func TestGitHubFailedChecks(t *testing.T) {
	g, _ := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `[{"head":{"sha":"abc"},"state":"open"}]`},
		reply{200, `{"check_runs":[` +
			`{"id":11,"name":"test","status":"completed","conclusion":"failure","html_url":"https://github.com/willem/cinderline/actions/runs/1/job/11","output":{"title":"Process completed with exit code 1.","summary":"s"},"app":{"slug":"github-actions"}},` +
			`{"id":12,"name":"lint","status":"completed","conclusion":"timed_out","html_url":"h12","output":{"title":null,"summary":"Timed out"},"app":{"slug":"github-actions"}},` +
			`{"id":13,"name":"coverage","status":"completed","conclusion":"cancelled","html_url":"h13","output":{},"app":{"slug":"codecov"}},` +
			`{"id":16,"name":"sonar","status":"completed","conclusion":"failure","html_url":"h16","output":{"title":"Quality gate failed","summary":"2 new bugs","text":"bug in a.go:3\nbug in b.go:9"},"app":{"slug":"sonarcloud"}},` +
			`{"id":14,"name":"race","status":"in_progress","conclusion":null,"app":{"slug":"github-actions"}},` +
			`{"id":15,"name":"vet","status":"completed","conclusion":"success","app":{"slug":"github-actions"}}]}`},
		reply{200, `{"state":"failure","statuses":[` +
			`{"state":"failure","context":"continuous-integration/jenkins","description":"This commit cannot be built","target_url":"https://ci.example.com/job/7"},` +
			`{"state":"error","context":"buildkite","description":null,"target_url":null},` +
			`{"state":"success","context":"ci/ok"}]}`})
	s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
	want := PullState{State: MergeFailed, Head: "abc", Running: true, Failed: []Check{
		{Name: "test", Description: "Process completed with exit code 1.", URL: "https://github.com/willem/cinderline/actions/runs/1/job/11", job: "11", text: "Process completed with exit code 1.\n\ns"},
		{Name: "lint", Description: "Timed out", URL: "h12", job: "12", text: "Timed out"},
		{Name: "coverage", URL: "h13"},
		{Name: "sonar", Description: "Quality gate failed", URL: "h16", text: "Quality gate failed\n\n2 new bugs\n\nbug in a.go:3\nbug in b.go:9"},
		{Name: "continuous-integration/jenkins", Description: "This commit cannot be built", URL: "https://ci.example.com/job/7"},
		{Name: "buildkite"},
	}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("MergeState = %+v, %v; want %+v", s, err, want)
	}

	// A third-party app's check run and an external status have no log the
	// runner reads: their text is sent, read without a request.
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git")
	if log, _, err := Log(context.Background(), g, want.Failed[3]); err != nil || !strings.Contains(log, "with the CI that reported it") || !strings.HasSuffix(log, "bug in b.go:9") || len(*reqs) != 0 {
		t.Errorf("Log of a third-party check run = %q, %v after %d requests", log, err, len(*reqs))
	}
	if log, _, err := Log(context.Background(), g, want.Failed[4]); err != nil || !strings.HasSuffix(log, "This commit cannot be built") || len(*reqs) != 0 {
		t.Errorf("Log of an external status = %q, %v after %d requests", log, err, len(*reqs))
	}

	g, reqs = recorded(t, "https://github.com/willem/cinderline.git", reply{200, "##[error]exit 1"})
	if log, err := g.CheckLog(context.Background(), want.Failed[0]); log != "##[error]exit 1" || err != nil {
		t.Errorf("CheckLog = %q, %v", log, err)
	}
	wantURLs(t, *reqs, "GET https://api.github.com/repos/willem/cinderline/actions/jobs/11/logs")
	if h := (*reqs)[0].header; h.Get("Authorization") != "Bearer "+testToken || h.Get("Range") == "" {
		t.Errorf("log request header = %v", h)
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{403, `{"message":"Resource not accessible by personal access token"}`})
	if _, err := g.CheckLog(context.Background(), want.Failed[0]); status(err) != 403 || strings.Contains(err.Error(), testToken) {
		t.Errorf("CheckLog without Actions: read = %v, want the 403", err)
	}

	g, reqs = recorded(t, "https://github.com/willem/cinderline.git")
	if log, err := g.CheckLog(context.Background(), want.Failed[2]); log != "" || err != nil || len(*reqs) != 0 {
		t.Errorf("CheckLog of another app's check = %q, %v after %d requests", log, err, len(*reqs))
	}
}

// CLR-201: GitHub answers the log request with a redirect to the text on
// another host, which gets the request's range but never the token.
func TestGitHubCheckLogFollowsTheRedirectWithoutTheToken(t *testing.T) {
	var blob http.Header
	g, err := NewGitHub("https://github.com/willem/cinderline.git", testToken)
	if err != nil {
		t.Fatal(err)
	}
	g.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Host == "api.github.com" {
			w.Header().Set("Location", "https://results.blob.example.net/logs/11.txt?sig=x")
			w.WriteHeader(http.StatusFound)
			return w.Result(), nil
		}
		blob = r.Header
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "tail of the log")
		return w.Result(), nil
	})}
	if log, err := g.CheckLog(context.Background(), Check{job: "11"}); log != "tail of the log" || err != nil {
		t.Errorf("CheckLog = %q, %v", log, err)
	}
	if blob.Get("Authorization") != "" || blob.Get("Range") == "" {
		t.Errorf("redirected request header = %v; want a range and no token", blob)
	}
}

// CLR-365: a fine-grained token gets 403 on the check runs; the runner then
// reads the head's GitHub Actions jobs. Any other error is no fallback, and
// a fallback that fails is an error, never "no checks".
func TestGitHubMergeStateActionsFallback(t *testing.T) {
	const repo = "GET https://api.github.com/repos/willem/cinderline"
	const list = repo + "/pulls?state=all&head=willem%3Acinderline%2FEMBER-1"
	const checks = repo + "/commits/abc/check-runs?per_page=100&page=1"
	const runs = repo + "/actions/runs?head_sha=abc&per_page=100&page=1"
	const jobs = repo + "/actions/runs/7/jobs?per_page=100"
	const combined = repo + "/commits/abc/status?per_page=100"
	open := reply{200, `[{"head":{"sha":"abc"},"state":"open","auto_merge":{}}]`}
	refused := reply{403, `{"message":"Resource not accessible by personal access token"}`}
	oneRun := reply{200, `{"total_count":1,"workflow_runs":[{"id":7,"name":"CI","status":"completed"}]}`}
	none := reply{200, `{"state":"pending","statuses":[]}`}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    PullState
		urls    []string
	}{
		{"failed job", []reply{open, refused, oneRun, {200, `{"jobs":[` +
			`{"id":31,"name":"vet","status":"completed","conclusion":"success","html_url":"h31"},` +
			`{"id":32,"name":"test","status":"completed","conclusion":"failure","html_url":"https://github.com/willem/cinderline/actions/runs/7/job/32"}]}`}, none},
			PullState{State: MergeFailed, Head: "abc", Failed: []Check{{Name: "test", URL: "https://github.com/willem/cinderline/actions/runs/7/job/32", job: "32"}}},
			[]string{list, checks, runs, jobs, combined}},
		{"running job", []reply{open, refused, oneRun, {200, `{"jobs":[{"id":31,"name":"test","status":"in_progress","conclusion":null}]}`}, none},
			PullState{State: MergePending, Head: "abc", Running: true}, []string{list, checks, runs, jobs, combined}},
		{"queued run without jobs", []reply{open, refused, {200, `{"workflow_runs":[{"id":7,"name":"CI","status":"queued"}]}`}, {200, `{"jobs":[]}`}, none},
			PullState{State: MergePending, Head: "abc", Running: true}, []string{list, checks, runs, jobs, combined}},
		{"succeeded", []reply{open, refused, oneRun, {200, `{"jobs":[{"id":31,"name":"test","status":"completed","conclusion":"success"},{"id":32,"name":"opt","status":"completed","conclusion":"skipped"}]}`}, none},
			PullState{State: MergePending, Head: "abc"}, []string{list, checks, runs, jobs, combined}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, reqs := recorded(t, "https://github.com/willem/cinderline.git", tt.replies...)
			s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if err != nil || !reflect.DeepEqual(s, tt.want) {
				t.Errorf("MergeState = %+v, %v; want %+v", s, err, tt.want)
			}
			wantURLs(t, *reqs, tt.urls...)
		})
	}

	// The failed job's log is read as a check run's.
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git", reply{200, "##[error]exit 1"})
	if log, err := g.CheckLog(context.Background(), Check{job: "32"}); log != "##[error]exit 1" || err != nil {
		t.Errorf("CheckLog = %q, %v", log, err)
	}
	wantURLs(t, *reqs, repo+"/actions/jobs/32/logs")

	g, reqs = recorded(t, "https://github.com/willem/cinderline.git", open, refused, reply{403, `{"message":"Resource not accessible by personal access token"}`})
	if _, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); status(err) != 403 || !strings.Contains(err.Error(), "/actions/runs") {
		t.Errorf("MergeState with Actions refused = %v, want the Actions 403", err)
	}
	wantURLs(t, *reqs, list, checks, runs)

	g, reqs = recorded(t, "https://github.com/willem/cinderline.git", open, reply{500, `{"message":"boom"}`})
	if _, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); status(err) != 500 {
		t.Errorf("MergeState with check runs 500 = %v, want the 500", err)
	}
	wantURLs(t, *reqs, list, checks)
}

// CLR-583: every conclusion but success, neutral and skipped, the ones
// GitHub itself lets a merge through on, is a failed check: of a check run,
// and of a completed workflow run without jobs, which is how GitHub ends one
// it could not start. That run has no check run either, so both tokens read
// it from the workflow runs.
func TestGitHubConclusions(t *testing.T) {
	open := reply{200, `[{"head":{"sha":"abc"},"state":"open","auto_merge":{}}]`}
	refused := reply{403, `{"message":"Resource not accessible by personal access token"}`}
	none := reply{200, `{"state":"pending","statuses":[]}`}
	const page = "https://github.com/willem/cinderline/actions/runs/7"
	for conclusion, failed := range map[string]bool{
		"success": false, "neutral": false, "skipped": false,
		"failure": true, "timed_out": true, "cancelled": true, "action_required": true, "startup_failure": true, "stale": true,
	} {
		run := `{"id":7,"name":"CI","path":".github/workflows/ci.yml","status":"completed","conclusion":"` + conclusion + `","html_url":"` + page + `"}`
		noJobs := Check{Name: "CI", Description: conclusion, URL: page, text: conclusion}
		for path, tt := range map[string]struct {
			replies []reply
			check   Check
		}{
			"check run":                            {[]reply{open, {200, `{"check_runs":[` + run + `]}`}, none}, Check{Name: "CI", URL: page}},
			"run without jobs, classic token":      {[]reply{open, {200, `{"check_runs":[]}`}, none, {200, `{"workflow_runs":[` + run + `]}`}}, noJobs},
			"run without jobs, fine-grained token": {[]reply{open, refused, {200, `{"workflow_runs":[` + run + `]}`}, {200, `{"jobs":[]}`}, none}, noJobs},
		} {
			t.Run(conclusion+" "+path, func(t *testing.T) {
				want := PullState{State: MergePending, Head: "abc"}
				if failed {
					want.State, want.Failed = MergeFailed, []Check{tt.check}
				}
				if path == "check run" && !failed { // looks green: the workflow runs are read too
					tt.replies = append(tt.replies, reply{200, `{"workflow_runs":[` + run + `]}`})
				}
				g, _ := recorded(t, "https://github.com/willem/cinderline.git", tt.replies...)
				if s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err != nil || !reflect.DeepEqual(s, want) {
					t.Errorf("MergeState = %+v, %v; want %+v", s, err, want)
				}
			})
		}
	}
}

// CLR-583: a failed run whose failed job is listed is that job's check
// alone; one whose listed jobs all passed is a check of its own. GitHub
// leaves the name of a run it could not start empty: its path then.
func TestGitHubFailedRunBesideItsJobs(t *testing.T) {
	const run = `{"workflow_runs":[{"id":7,"name":"","path":"BuildFailed","status":"completed","conclusion":"failure","html_url":"h7"}]}`
	for jobConclusion, want := range map[string]Check{
		"failure": {Name: "test", URL: "h32", job: "32"},
		"success": {Name: "BuildFailed", Description: "failure", URL: "h7", text: "failure"},
	} {
		g, _ := recorded(t, "https://github.com/willem/cinderline.git",
			reply{200, `[{"head":{"sha":"abc"},"state":"open"}]`},
			reply{403, `{"message":"Resource not accessible by personal access token"}`},
			reply{200, run},
			reply{200, `{"jobs":[{"id":32,"name":"test","status":"completed","conclusion":"` + jobConclusion + `","html_url":"h32"}]}`},
			reply{200, `{"state":"pending","statuses":[]}`})
		if s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err != nil || !reflect.DeepEqual(s.Failed, []Check{want}) {
			t.Errorf("job %s: MergeState = %+v, %v; want the failed check %+v", jobConclusion, s, err, want)
		}
	}
}

// Willem's A in CLR-583: with the check runs read, the workflow runs cost a
// request only where the pull request would else count as green. A 404 is a
// GitHub without Actions; any other error is one, never "no failure".
func TestGitHubWorkflowRunsReadWhenGreen(t *testing.T) {
	open := reply{200, `[{"head":{"sha":"abc"},"state":"open","auto_merge":{}}]`}
	passed := reply{200, `{"check_runs":[{"name":"vet","status":"completed","conclusion":"success"}]}`}
	none := reply{200, `{"state":"pending","statuses":[]}`}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    PullState
		status  int
	}{
		{"green", []reply{open, passed, none, {200, `{"workflow_runs":[{"id":7,"name":"CI","status":"completed","conclusion":"startup_failure","html_url":"h7"}]}`}},
			PullState{State: MergeFailed, Head: "abc", Failed: []Check{{Name: "CI", Description: "startup_failure", URL: "h7", text: "startup_failure"}}}, 0},
		{"running status", []reply{open, passed, {200, `{"statuses":[{"state":"pending","context":"ci"}]}`}}, PullState{State: MergePending, Head: "abc", Running: true}, 0},
		{"failed status", []reply{open, passed, {200, `{"statuses":[{"state":"failure","context":"ci"}]}`}}, PullState{State: MergeFailed, Head: "abc", Failed: []Check{{Name: "ci"}}}, 0},
		{"no Actions", []reply{open, passed, none, {404, `{"message":"Not Found"}`}}, PullState{State: MergePending, Head: "abc"}, 0},
		{"refused", []reply{open, passed, none, {403, `{"message":"API rate limit exceeded"}`}}, PullState{}, 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, reqs := recorded(t, "https://github.com/willem/cinderline.git", tt.replies...)
			s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if status(err) != tt.status || (err != nil) != (tt.status != 0) || !reflect.DeepEqual(s, tt.want) {
				t.Errorf("MergeState = %+v, %v; want %+v, status %d", s, err, tt.want, tt.status)
			}
			if len(*reqs) != len(tt.replies) {
				t.Errorf("%d requests, want %d", len(*reqs), len(tt.replies))
			}
		})
	}
}

// CLR-466: a 403 that says a rate limit stands (X-RateLimit-Remaining: 0, a
// Retry-After, or only its message, CLR-511) is not the fine-grained token's
// refusal: MergeState gives it back as an error the runner tries again,
// without spending more requests on the Actions fallback.
func TestGitHubMergeStateRateLimit403(t *testing.T) {
	const repo = "GET https://api.github.com/repos/willem/cinderline"
	const list = repo + "/pulls?state=all&head=willem%3Acinderline%2FEMBER-1"
	const checks = repo + "/commits/abc/check-runs?per_page=100&page=1"
	open := reply{200, `[{"head":{"sha":"abc"},"state":"open","auto_merge":{}}]`}
	for _, tt := range []struct {
		name    string
		headers map[string]string
	}{
		{"quota spent", map[string]string{"X-RateLimit-Remaining": "0"}},
		{"retry after", map[string]string{"Retry-After": "60"}},
		{"message only", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var urls []string
			g, err := NewGitHub("https://github.com/willem/cinderline.git", testToken)
			if err != nil {
				t.Fatal(err)
			}
			replies := []reply{open, {403, `{"message":"API rate limit exceeded"}`}}
			g.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				urls = append(urls, r.Method+" "+r.URL.String())
				w := httptest.NewRecorder()
				if len(replies) == 0 {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusTeapot)
					return w.Result(), nil
				}
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(replies[0].status)
				io.WriteString(w, replies[0].body)
				replies = replies[1:]
				return w.Result(), nil
			})}
			_, err = g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if status(err) != http.StatusForbidden {
				t.Errorf("MergeState = %v; want the check runs' 403", err)
			}
			if Permanent(err) {
				t.Errorf("Permanent(%v) = true; a rate-limit 403 must be tried again", err)
			}
			if !reflect.DeepEqual(urls, []string{list, checks}) {
				t.Errorf("requests =\n%q\nwant\n%q", urls, []string{list, checks})
			}
		})
	}
}

// App decision 2026-12-20-merge-check-notes, Willem's B in CLR-483: only a
// merge check (merge true) reads the single pull request, one request more,
// for GitHub's merge answer. dirty, or mergeable false, is a conflict;
// clean, has_hooks and a state not computed yet say nothing; any other
// state is the merge status in GitHub's word.
func TestGitHubMergeStateMergeAnswer(t *testing.T) {
	const list = "GET https://api.github.com/repos/willem/cinderline/pulls?state=all&head=willem%3Acinderline%2FEMBER-1"
	const one = "GET https://api.github.com/repos/willem/cinderline/pulls/7"
	const checks = "GET https://api.github.com/repos/willem/cinderline/commits/abc/check-runs?per_page=100&page=1"
	const combined = "GET https://api.github.com/repos/willem/cinderline/commits/abc/status?per_page=100"
	pr := reply{200, `[{"number":7,"head":{"sha":"abc"},"merged_at":null,"state":"open","auto_merge":null}]`}
	running := reply{200, `{"check_runs":[{"status":"in_progress","conclusion":null}]}`}
	none := reply{200, `{"state":"pending","statuses":[]}`}
	for _, tt := range []struct {
		answer, status string
		conflict       bool
	}{
		{`"mergeable":false,"mergeable_state":"dirty"`, "", true},
		{`"mergeable":false,"mergeable_state":"unknown"`, "", true},
		{`"mergeable":true,"mergeable_state":"blocked"`, "blocked", false},
		{`"mergeable":true,"mergeable_state":"unstable"`, "unstable", false},
		{`"mergeable":true,"mergeable_state":"clean"`, "", false},
		{`"mergeable":true,"mergeable_state":"has_hooks"`, "", false},
		{`"mergeable":null,"mergeable_state":"unknown"`, "", false},
	} {
		t.Run(tt.answer, func(t *testing.T) {
			g, reqs := recorded(t, "https://github.com/willem/cinderline.git", pr, reply{200, `{"number":7,` + tt.answer + `}`}, running, none)
			s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", true)
			if err != nil || s.State != MergePending || !s.Running || s.Conflict != tt.conflict || s.MergeStatus != tt.status || s.Unmergeable {
				t.Errorf("MergeState = %+v, %v; want running, conflict %v, merge status %q", s, err, tt.conflict, tt.status)
			}
			wantURLs(t, *reqs, list, one, checks, combined)
		})
	}
	// Without merge, as the Review upkeep reads it: no request more, no answer.
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git", pr, running, none)
	if s, err := g.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err != nil || s.Conflict || s.MergeStatus != "" {
		t.Errorf("MergeState = %+v, %v; want no merge answer", s, err)
	}
	wantURLs(t, *reqs, list, checks, combined)
}

// CancelMerge disables auto-merge over GraphQL, on github.com and on an
// Enterprise host, and asks nothing when auto_merge is null; GitHub's
// refusal, a 200 with errors, is an error.
func TestGitHubCancelMerge(t *testing.T) {
	const enabled = `{"number":7,"node_id":"PR_1","auto_merge":{"merge_method":"squash"}}`
	disabled := reply{200, `{"data":{"disablePullRequestAutoMerge":{"clientMutationId":null}}}`}
	for _, tt := range []struct {
		name, repository, api, graphql string
		replies                        []reply
		want                           string // "": no error
	}{
		{"scheduled", "https://github.com/willem/cinderline.git", "https://api.github.com", "https://api.github.com/graphql", []reply{{200, enabled}, disabled}, ""},
		{"scheduled, Enterprise", "https://git.example.com/willem/cinderline.git", "https://git.example.com/api/v3", "https://git.example.com/api/graphql", []reply{{200, enabled}, disabled}, ""},
		{"nothing scheduled", "https://github.com/willem/cinderline.git", "https://api.github.com", "", []reply{{200, `{"number":7,"node_id":"PR_1","auto_merge":null}`}}, ""},
		{"refused", "https://github.com/willem/cinderline.git", "https://api.github.com", "https://api.github.com/graphql", []reply{{200, enabled}, {200, `{"errors":[{"message":"Resource not accessible by personal access token"}]}`}}, "Resource not accessible"},
		{"not read", "https://github.com/willem/cinderline.git", "https://api.github.com", "", []reply{{403, `{"message":"Forbidden"}`}}, "403: Forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, reqs := recorded(t, tt.repository, tt.replies...)
			err := g.CancelMerge(context.Background(), PullRequest{Number: 7})
			if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Errorf("CancelMerge = %v, want %q", err, tt.want)
			}
			want := []string{"GET " + tt.api + "/repos/willem/cinderline/pulls/7"}
			if tt.graphql != "" {
				want = append(want, "POST "+tt.graphql)
			}
			wantURLs(t, *reqs, want...)
			if tt.graphql == "" {
				return
			}
			body := (*reqs)[1].body
			if q, _ := body["query"].(string); !strings.Contains(q, "disablePullRequestAutoMerge(input: { pullRequestId: $id })") {
				t.Errorf("query = %q", q)
			}
			if want := map[string]any{"id": "PR_1"}; !reflect.DeepEqual(body["variables"], want) {
				t.Errorf("variables = %v, want %v", body["variables"], want)
			}
		})
	}
}

// SetBody sends the body alone: GitHub leaves out what the request does.
func TestGitHubSetBody(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{200, `{"number":7}`}, reply{403, `{"message":"Resource not accessible by personal access token"}`})
	if err := g.SetBody(context.Background(), PullRequest{Number: 7}, "B2"); err != nil {
		t.Error(err)
	}
	if err := g.SetBody(context.Background(), PullRequest{Number: 7}, "B2"); err == nil || !strings.Contains(err.Error(), "403: Resource not accessible") {
		t.Errorf("SetBody = %v, want the 403 and its message", err)
	}
	const patch = "PATCH https://api.github.com/repos/willem/cinderline/pulls/7"
	wantURLs(t, *reqs, patch, patch)
	if got, want := (*reqs)[0].body, map[string]any{"body": "B2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}
