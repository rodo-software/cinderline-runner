package forge

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// The Forgejo forge against recorded answers instead of a network. Gitea has the same API.

// recordedForgejo is recorded, for a Forgejo Forge whose merge retries
// record their waits instead of sleeping.
func recordedForgejo(t *testing.T, repository string, replies ...reply) (*Forgejo, *[]request, *[]time.Duration) {
	t.Helper()
	f, err := NewForgejo(repository, testToken)
	if err != nil {
		t.Fatal(err)
	}
	var reqs *[]request
	f.HTTP, reqs = recorder(t, replies)
	var waits []time.Duration
	f.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return f, reqs, &waits
}

const pulls = "https://git.rodo.nl/api/v1/repos/willem/cinderline/pulls"

// parseRepository takes https URLs and ports, and
// clones over https and "parseRepository keeps an https port for the
// clone, the push and the API" (its API side; the clone URL is
// internal/workspace's, the repository check internal/config's).
func TestForgejoRepositoryForms(t *testing.T) {
	for _, tt := range []struct{ repository, api string }{
		{"https://git.rodo.nl/willem/cinderline.git", "https://git.rodo.nl/api/v1/repos/willem/cinderline"},
		{"https://git.rodo.nl:443/willem/cinderline", "https://git.rodo.nl/api/v1/repos/willem/cinderline"},
		{"https://Git.Rodo.nl/willem/cinderline/", "https://git.rodo.nl/api/v1/repos/willem/cinderline"},
		{"https://git.rodo.nl:3000/willem/cinderline.git", "https://git.rodo.nl:3000/api/v1/repos/willem/cinderline"},
		{"https://gitea.com/o/r", "https://gitea.com/api/v1/repos/o/r"},
	} {
		f, reqs, _ := recordedForgejo(t, tt.repository, reply{200, `{"default_branch":"main"}`})
		if _, err := f.DefaultBranch(context.Background()); err != nil {
			t.Errorf("%s: %v", tt.repository, err)
		}
		wantURLs(t, *reqs, "GET "+tt.api)
	}

	for _, bad := range []string{"ext::sh -c evil", "ssh://git@host.example/o/r", "git@host.example:o/r", "https://user:pw@host.example/o/r", "https://git.rodo.nl/repo", "https://git.rodo.nl/o/sub/r", "http://git.rodo.nl/o/r", "https://git.rodo.nl/o/..", ""} {
		if _, err := NewForgejo(bad, testToken); err == nil {
			t.Errorf("NewForgejo(%q) succeeded", bad)
		}
	}
}

func TestForgejoDefaultBranch(t *testing.T) {
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline", reply{200, `{"default_branch":"develop"}`})
	if b, err := f.DefaultBranch(context.Background()); b != "develop" || err != nil {
		t.Errorf("DefaultBranch = %q, %v", b, err)
	}

	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline", reply{404, `{"message":"The target couldn't be found."}`})
	if _, err := f.DefaultBranch(context.Background()); err == nil || !strings.Contains(err.Error(), "404: The target couldn't be found.") {
		t.Errorf("DefaultBranch on a 404 = %v", err)
	}
}

// OpenPullRequest opens a Forgejo pull request with a token
// header and "openPullRequest targets the given base branch".
func TestForgejoOpenPullRequest(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{201, `{"number":7,"html_url":"u"}`})
	in := input
	in.Base = "develop"

	pr, err := f.OpenPullRequest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if pr != (PullRequest{Number: 7, URL: "u"}) {
		t.Errorf("pull request = %+v", pr)
	}
	wantURLs(t, *reqs, "POST "+pulls)
	r := (*reqs)[0]
	for h, want := range map[string]string{
		"Authorization": "token " + testToken,
		"Accept":        "application/json",
		"Content-Type":  "application/json",
	} {
		if got := r.header.Get(h); got != want {
			t.Errorf("header %s = %q, want %q", h, got, want)
		}
	}
	want := map[string]any{"head": "cinderline/EMB-3", "base": "develop", "title": "T", "body": "B"}
	if !reflect.DeepEqual(r.body, want) {
		t.Errorf("body = %v, want %v", r.body, want)
	}
}

// OpenPullRequest finds the pull request an earlier run
// opened, its Forgejo half: a 409, then the open pull requests, matched by
// head ref.
func TestForgejoOpenPullRequestFindsEarlier(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{409, `{"message":"exists"}`},
		reply{200, `[{"number":1,"head":{"label":"cinderline/EMB-1","ref":"cinderline/EMB-1"}},{"number":2,"html_url":"u","head":{"label":"cinderline/EMB-3","ref":"cinderline/EMB-3"}}]`})

	pr, err := f.OpenPullRequest(context.Background(), input)
	if err != nil || pr != (PullRequest{Number: 2, URL: "u", AlreadyOpen: true}) {
		t.Errorf("OpenPullRequest = %+v, %v", pr, err)
	}
	wantURLs(t, *reqs, "POST "+pulls, "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=1")
}

// OpenPullRequest reports a refusal with the forge's answer,
// on Forgejo: a 409 with none found, and any other refusal, end in the
// first answer, without the token.
func TestForgejoOpenPullRequestRefused(t *testing.T) {
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{409, `{"message":"exists"}`},
		reply{200, `[]`})
	_, err := f.OpenPullRequest(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "Forgejo answered POST "+pulls+" with 409: exists") {
		t.Errorf("OpenPullRequest = %v, want the 409 and its message", err)
	}

	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{422, `{"message":"no commits between main and cinderline/EMB-3"}`})
	_, err = f.OpenPullRequest(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "422: no commits") || strings.Contains(err.Error(), testToken) {
		t.Errorf("OpenPullRequest = %v, want the 422 without the token", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1: only a 409 looks for an open one", len(*reqs))
	}
}

func TestForgejoFindPullRequest(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"number":2,"html_url":"u","head":{"label":"cinderline/EMB-3","ref":"cinderline/EMB-3"}}]`},
		reply{200, `[{"number":1,"head":{"label":"cinderline/EMB-1","ref":"cinderline/EMB-1"}}]`})
	ctx := context.Background()

	if pr, found, err := f.FindPullRequest(ctx, "cinderline/EMB-3", "main"); pr != (PullRequest{Number: 2, URL: "u"}) || !found || err != nil {
		t.Errorf("FindPullRequest = %+v, %v, %v", pr, found, err)
	}
	if pr, found, err := f.FindPullRequest(ctx, "cinderline/EMB-3", "main"); pr != (PullRequest{}) || found || err != nil {
		t.Errorf("FindPullRequest without one = %+v, %v, %v", pr, found, err)
	}
	wantURLs(t, (*reqs)[:1], "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=1")
}

// RequestMerge asks Forgejo to squash-merge when the checks
// succeed: Forgejo answers the merge with an empty 200.
func TestForgejoRequestMerge(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, ``})

	if err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err != nil {
		t.Fatal(err)
	}
	wantURLs(t, *reqs, "POST "+pulls+"/7/merge")
	want := map[string]any{"Do": "squash", "merge_when_checks_succeed": true, "delete_branch_after_merge": true}
	if r := (*reqs)[0]; !reflect.DeepEqual(r.body, want) {
		t.Errorf("body = %v, want %v", r.body, want)
	}
}

const tryAgain = `{"message":"Please try again later"}`

// RequestMerge retries a Forgejo 405 and then succeeds.
func TestForgejoRequestMergeRetries405(t *testing.T) {
	f, reqs, waits := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{405, tryAgain}, reply{405, tryAgain}, reply{200, `null`})

	if err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err != nil {
		t.Fatal(err)
	}
	wantURLs(t, *reqs, "POST "+pulls+"/7/merge", "POST "+pulls+"/7/merge", "POST "+pulls+"/7/merge")
	if want := []time.Duration{5 * time.Second, 5 * time.Second}; !reflect.DeepEqual(*waits, want) {
		t.Errorf("waits = %v, want %v", *waits, want)
	}
}

// RequestMerge gives up on Forgejo after twelve 405s.
func TestForgejoRequestMergeGivesUp(t *testing.T) {
	replies := make([]reply, 12)
	for i := range replies {
		replies[i] = reply{405, tryAgain}
	}
	f, reqs, waits := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", replies...)

	err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false)
	if err == nil || !strings.Contains(err.Error(), "Forgejo answered POST") || !strings.Contains(err.Error(), "405: Please try again later") {
		t.Errorf("RequestMerge = %v, want Forgejo's 405", err)
	}
	if !NotMergeable(err) {
		t.Errorf("NotMergeable(%v) = false", err)
	}
	if len(*reqs) != 12 || len(*waits) != 11 {
		t.Errorf("%d requests and %d waits, want 12 and 11", len(*reqs), len(*waits))
	}
}

// Only Forgejo's 405 for a pull request not in a mergeable state is no
// refusal; its other 405s and other forges' are (CLR-552).
func TestNotMergeable(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{RefusedError("Forgejo", 405, "Please try again later"), true},
		{RefusedError("Forgejo", 405, "User not allowed to merge PR"), false},
		{RefusedError("Forgejo", 405, "Work in progress PRs cannot be merged"), false},
		{RefusedError("Forgejo", 405, "PR is not ready to be merged"), false},
		{RefusedError("Forgejo", 409, "Please try again later"), false},
		{RefusedError("GitLab", 405, "Please try again later"), false},
		{context.Canceled, false},
		{nil, false},
	} {
		if got := NotMergeable(tt.err); got != tt.want {
			t.Errorf("NotMergeable(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

// A 409 for a pull request already scheduled to auto merge, as after a
// failed CI run and a fix, is the merge already asked for (CLR-342).
func TestForgejoRequestMergeAlreadyScheduled(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{409, `{"message":"pull request is already scheduled to auto merge when checks succeed [pull_id: 865]"}`})
	if err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err != nil {
		t.Errorf("RequestMerge = %v, want nil", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1", len(*reqs))
	}
}

// Other refusals are not retried, and a cancelled wait ends
// the retries with the context's error.
func TestForgejoRequestMergeStops(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{409, `{"message":"not mergeable"}`})
	if err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false); err == nil || !strings.Contains(err.Error(), "409: not mergeable") {
		t.Errorf("RequestMerge = %v, want the 409", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1", len(*reqs))
	}

	f, reqs, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{405, tryAgain})
	f.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if err := f.RequestMerge(context.Background(), PullRequest{Number: 7}, false); !errors.Is(err, context.Canceled) {
		t.Errorf("RequestMerge = %v, want context.Canceled", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1", len(*reqs))
	}
}

// pullRequestOutcome on Forgejo: the open pull request of the branch, else
// the newest one in any state, on the pages read, then the combined commit
// status of its head.
func TestForgejoMergeState(t *testing.T) {
	const open = "GET " + pulls + "?state=open&sort=recentupdate&limit=50&page=1"
	const list = "GET " + pulls + "?state=all&sort=recentupdate&limit=50&page=1"
	none := reply{200, `[]`}
	const status = "GET https://git.rodo.nl/api/v1/repos/willem/cinderline/commits/abc/status?limit=50&page=1"
	pr := func(fields string) reply {
		return reply{200, `[{"head":{"label":"cinderline/OTHER","ref":"cinderline/OTHER","sha":"x"}},{"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"abc"},"html_url":"https://git.rodo.nl/willem/cinderline/pulls/7",` + fields + `}]`}
	}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    MergeState
		urls    []string
	}{
		{"merged", []reply{none, pr(`"merged":true,"state":"closed"`)}, MergeMerged, []string{open, list}},
		{"closed", []reply{none, pr(`"merged":false,"state":"closed"`)}, MergeClosed, []string{open, list}},
		{"failure", []reply{pr(`"merged":false,"state":"open"`), {200, `{"state":"failure"}`}}, MergeFailed, []string{open, status}},
		{"error", []reply{pr(`"state":"open"`), {200, `{"state":"error"}`}}, MergeFailed, []string{open, status}},
		{"pending", []reply{pr(`"state":"open"`), {200, `{"state":"pending"}`}}, MergePending, []string{open, status}},
		{"none", []reply{none, none}, "", []string{open, list}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", tt.replies...)
			s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if s.State != tt.want || err != nil {
				t.Errorf("MergeState = %q, %v; want %q", s.State, err, tt.want)
			}
			if wantURL := "https://git.rodo.nl/willem/cinderline/pulls/7"; tt.want != "" && s.URL != wantURL {
				t.Errorf("URL = %q, want %q", s.URL, wantURL)
			}
			wantURLs(t, *reqs, tt.urls...)
			if got := (*reqs)[0].header.Get("Authorization"); got != "token "+testToken {
				t.Errorf("Authorization = %q", got)
			}
		})
	}
}

// CLR-239: a closed older pull request of the branch that was updated after
// the open one does not hide it; the open one is read first, so the state
// list, where the closed one would come first, is not read at all.
func TestForgejoMergeStateOpenBeforeClosed(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"number":20,"head":{"label":"cinderline/CSR-7","ref":"cinderline/CSR-7","sha":"new"},"state":"open"}]`},
		reply{200, `{"state":"pending"}`})
	s, err := f.MergeState(context.Background(), "cinderline/CSR-7", "main", false)
	if s.State != MergePending || s.Head != "new" || err != nil {
		t.Errorf("MergeState = %+v, %v; want pending at new", s, err)
	}
	wantURLs(t, *reqs, "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=1",
		"GET https://git.rodo.nl/api/v1/repos/willem/cinderline/commits/new/status?limit=50&page=1")
}

// CLR-608: Forgejo pages the statuses of a commit, and up to 17 works out
// the combined state from the page asked for only, so MergeState reads every
// page. The page after the last one has no state.
func TestForgejoMergeStatePagesOfChecks(t *testing.T) {
	const status = "GET https://git.rodo.nl/api/v1/repos/willem/cinderline/commits/abc/status?limit=50&page="
	const open = "GET " + pulls + "?state=open&sort=recentupdate&limit=50&page=1"
	page := func(state string, n int, last string) reply {
		one := `{"status":"success","context":"ok"}`
		return reply{200, `{"state":"` + state + `","statuses":[` + strings.Repeat(one+",", n-1) + last + `]}`}
	}
	const passed, running = `{"status":"success","context":"ok"}`, `{"status":"pending","context":"slow"}`
	const failed = `{"status":"failure","context":"test","description":"Failing","target_url":"/run/1"}`
	test := []Check{{Name: "test", Description: "Failing", URL: "/run/1", head: "abc"}}
	for _, tt := range []struct {
		name    string
		replies []reply
		want    MergeState
		running bool
		failed  []Check
	}{
		{"failed on page 2", []reply{page("pending", 50, running), page("failure", 3, failed)}, MergeFailed, true, test},
		{"failed on page 1, running on page 2", []reply{page("failure", 50, failed), page("pending", 1, running)}, MergeFailed, true, test},
		{"running on page 2", []reply{page("success", 50, passed), page("pending", 1, running)}, MergePending, true, nil},
		{"failed on page 1, page 2 empty", []reply{page("failure", 50, failed), {200, `{"state":"","statuses":null}`}}, MergeFailed, false, test},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
				append([]reply{{200, `[{"number":7,"head":{"label":"cinderline/EMBER-1","sha":"abc"},"state":"open"}]`}}, tt.replies...)...)
			s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if err != nil || s.State != tt.want || s.Running != tt.running || !reflect.DeepEqual(s.Failed, tt.failed) {
				t.Errorf("MergeState = %+v, %v; want %q, running %v, failed %+v", s, err, tt.want, tt.running, tt.failed)
			}
			wantURLs(t, *reqs, open, status+"1", status+"2")
		})
	}
}

// pullRequestOutcome throws on an error answer (Forgejo).
func TestForgejoMergeStateError(t *testing.T) {
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{401, `{"message":"no"}`})
	if _, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err == nil || !strings.Contains(err.Error(), "401: no") {
		t.Errorf("MergeState = %v, want the 401", err)
	}

	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{502, `<html>Bad Gateway</html>`})
	if _, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false); err == nil || !strings.Contains(err.Error(), "502: <html>Bad Gateway</html>") || strings.Contains(err.Error(), testToken) {
		t.Errorf("MergeState = %v, want the 502", err)
	}
}

// CSR-81 point 1 (decision 2026-11-07-publish-resilience): Forgejo keeps
// the pull request's own head branch in head.label; head.ref is rewritten
// to refs/pull/N/head once the branch is deleted after the merge (seen on
// git.rodo.nl, PR 53, and on codeberg.org). Matching on the label finds the
// merged pull request, so the merge status poll turns an earlier "issue"
// into "success".
func TestForgejoMergeStateAfterBranchDeletion(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"number":54,"head":{"label":"cinderline/EMBER-116","ref":"cinderline/EMBER-116","sha":"y"},"state":"open"}]`},
		reply{200, `[{"number":54,"head":{"label":"cinderline/EMBER-116","ref":"cinderline/EMBER-116","sha":"y"},"state":"open"},` +
			`{"number":53,"html_url":"https://git.rodo.nl/willem/cinderline/pulls/53","head":{"label":"cinderline/EMBER-115","ref":"refs/pull/53/head","sha":"x"},"merged":true,"state":"closed"}]`})
	s, err := f.MergeState(context.Background(), "cinderline/EMBER-115", "main", false)
	if s.State != MergeMerged || s.Head != "x" || s.URL != "https://git.rodo.nl/willem/cinderline/pulls/53" || err != nil {
		t.Errorf("MergeState = %+v, %v; want merged, with its head and page (CLR-393)", s, err)
	}
	wantURLs(t, *reqs, "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=1", "GET "+pulls+"?state=all&sort=recentupdate&limit=50&page=1")
}

// CSR-81 point 1: with no open pull request, the list in any state is
// walked page by page, most recently updated first, until the list ends or
// three pages were read. A page shorter than 50 is the last one.
func TestForgejoMergeStatePagesUntilFound(t *testing.T) {
	others := make([]string, 50)
	for i := range others {
		others[i] = `{"number":` + strconv.Itoa(100+i) + `,"head":{"label":"other-` + strconv.Itoa(i) + `","ref":"other-` + strconv.Itoa(i) + `","sha":"o"},"state":"open"}`
	}
	full := reply{200, `[` + strings.Join(others, ",") + `]`}
	none := reply{200, `[]`}
	const open = "GET " + pulls + "?state=open&sort=recentupdate&limit=50&page=1"
	const page1 = "GET " + pulls + "?state=all&sort=recentupdate&limit=50&page=1"
	const page2 = "GET " + pulls + "?state=all&sort=recentupdate&limit=50&page=2"
	const page3 = "GET " + pulls + "?state=all&sort=recentupdate&limit=50&page=3"
	for _, tt := range []struct {
		name    string
		replies []reply
		want    MergeState
		urls    []string
	}{
		{"on page 2", []reply{none, full, {200, `[{"number":7,"head":{"label":"cinderline/EMBER-1","ref":"refs/pull/7/head","sha":"x"},"merged":true,"state":"closed"}]`}}, MergeMerged, []string{open, page1, page2}},
		{"on page 3", []reply{none, full, full, {200, `[{"number":7,"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"x"},"merged":false,"state":"closed"}]`}}, MergeClosed, []string{open, page1, page2, page3}},
		{"none, list ends with an empty page", []reply{none, full, {200, `[]`}}, "", []string{open, page1, page2}},
		{"none in the pages it reads", []reply{none, full, full, full}, "", []string{open, page1, page2, page3}},
		{"none, list ends with a short page", []reply{none, {200, `[{"number":1,"head":{"label":"other","ref":"other","sha":"o"},"state":"open"}]`}}, "", []string{open, page1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", tt.replies...)
			s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if s.State != tt.want || err != nil {
				t.Errorf("MergeState = %q, %v; want %q", s.State, err, tt.want)
			}
			wantURLs(t, *reqs, tt.urls...)
		})
	}
}

// CLR-512: with no open pull request, the newest one of the branch counts,
// not the one updated last: #1 merged, its follow-up #2 was closed, then
// someone commented on #1. #2 may be on a later page of the list.
func TestForgejoMergeStateNewestOfClosed(t *testing.T) {
	const older = `{"number":1,"head":{"label":"cinderline/EMBER-1","ref":"refs/pull/1/head","sha":"old"},"merged":true,"state":"closed"}`
	const newer = `{"number":2,"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"new"},"merged":false,"state":"closed"}`
	others := strings.Repeat(`,{"number":100,"head":{"label":"other","ref":"other","sha":"o"},"state":"closed"}`, 49)
	none := reply{200, `[]`}
	for _, tt := range []struct {
		name    string
		replies []reply
	}{
		{"on one page", []reply{none, {200, `[` + older + `,` + newer + `]`}}},
		{"newer one listed first", []reply{none, {200, `[` + newer + `,` + older + `]`}}},
		{"on the next page", []reply{none, {200, `[` + older + others + `]`}, {200, `[` + newer + `]`}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", tt.replies...)
			s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if s.State != MergeClosed || s.Head != "new" || err != nil {
				t.Errorf("MergeState = %+v, %v; want closed at new", s, err)
			}
		})
	}
}

// CSR-81 point 1: the open pull request of a branch is matched on its label
// too, and the open list is paged the same way.
func TestForgejoFindPullRequestByLabel(t *testing.T) {
	others := make([]string, 50)
	for i := range others {
		others[i] = `{"number":` + strconv.Itoa(100+i) + `,"head":{"label":"other-` + strconv.Itoa(i) + `","ref":"other-` + strconv.Itoa(i) + `"}}`
	}
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[` + strings.Join(others, ",") + `]`},
		reply{200, `[{"number":2,"html_url":"u","head":{"label":"cinderline/EMB-3","ref":"cinderline/EMB-3"}}]`})
	if pr, found, err := f.FindPullRequest(context.Background(), "cinderline/EMB-3", "main"); pr != (PullRequest{Number: 2, URL: "u"}) || !found || err != nil {
		t.Errorf("FindPullRequest = %+v, %v, %v", pr, found, err)
	}
	wantURLs(t, *reqs, "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=1", "GET "+pulls+"?state=open&sort=recentupdate&limit=50&page=2")
}

// CLR-201: the failed checks of the head are its commit statuses that
// failed or erred, the newest of each context; a pending one is running.
func TestForgejoFailedChecks(t *testing.T) {
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"abc"},"state":"open"}]`},
		reply{200, `{"state":"failure","statuses":[` +
			`{"status":"failure","context":"ci / test (push)","description":"Failing after 1m","target_url":"https://git.rodo.nl/willem/cinderline/actions/runs/7/jobs/1"},` +
			`{"status":"error","context":"lint","description":"","target_url":""},` +
			`{"status":"success","context":"ci / vet (push)"},{"status":"pending","context":"ci / race (push)"}]}`})
	s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
	want := PullState{State: MergeFailed, Head: "abc", Running: true, Failed: []Check{
		{Name: "ci / test (push)", Description: "Failing after 1m", URL: "https://git.rodo.nl/willem/cinderline/actions/runs/7/jobs/1", head: "abc"},
		{Name: "lint", head: "abc"},
	}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("MergeState = %+v, %v; want %+v", s, err, want)
	}
}

// CLR-201: the log of a failed status is the log of the Actions job it
// links: the head's run whose page starts the link, then that run's job
// with the linked page, else the job at the link's index. The shapes are
// those of codeberg.org's API description (runs in workflow_runs, jobs a
// bare list). A status no run links has none; Forgejo 15, as on
// git.rodo.nl, lists runs but answers 404 for their jobs.
func TestForgejoCheckLog(t *testing.T) {
	const repo = "https://git.rodo.nl/api/v1/repos/willem/cinderline"
	const runs = `{"workflow_runs":[{"id":40,"index_in_repo":6,"html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/6"},` +
		`{"id":41,"index_in_repo":7,"html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/7"}],"total_count":2}`
	check := Check{Name: "ci / test (push)", URL: "https://git.rodo.nl/willem/cinderline/actions/runs/7/jobs/1", head: "abc"}
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, runs},
		reply{200, `[{"id":91,"name":"vet","html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/7/jobs/0"},{"id":92,"name":"test","html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/7/jobs/1"}]`},
		reply{206, "--- FAIL: TestX"})
	if log, err := f.CheckLog(context.Background(), check); log != "--- FAIL: TestX" || err != nil {
		t.Errorf("CheckLog = %q, %v", log, err)
	}
	wantURLs(t, *reqs, "GET "+repo+"/actions/runs?head_sha=abc", "GET "+repo+"/actions/runs/41/jobs", "GET "+repo+"/actions/jobs/92/logs")
	if h := (*reqs)[2].header; h.Get("Authorization") != "token "+testToken || h.Get("Range") == "" {
		t.Errorf("log request header = %v", h)
	}

	// Jobs whose pages are not the status's link: the one at its index.
	f, reqs, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, runs}, reply{200, `[{"id":91,"html_url":"https://git.rodo.nl/x/91"},{"id":92,"html_url":""}]`}, reply{200, "log"})
	if log, err := f.CheckLog(context.Background(), check); log != "log" || err != nil {
		t.Errorf("CheckLog by index = %q, %v", log, err)
	}
	wantURLs(t, *reqs, "GET "+repo+"/actions/runs?head_sha=abc", "GET "+repo+"/actions/runs/41/jobs", "GET "+repo+"/actions/jobs/92/logs")

	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, runs}, reply{200, `[{"id":91,"html_url":"https://git.rodo.nl/x/91"}]`})
	if log, err := f.CheckLog(context.Background(), check); log != "" || noLog(err) != "run https://git.rodo.nl/willem/cinderline/actions/runs/7 has 1 jobs, none at "+check.URL {
		t.Errorf("CheckLog of a job the run does not have = %q, %v", log, err)
	}

	other := Check{Name: "woodpecker", URL: "https://ci.example.com/repos/1/pipeline/5", head: "abc"}
	f, reqs, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, runs})
	if log, err := f.CheckLog(context.Background(), other); log != "" || noLog(err) != "none of the 2 runs of head abc (the first at https://git.rodo.nl/willem/cinderline/actions/runs/6) has a page that the status's link "+other.URL+" starts with, followed by /jobs/<n>" || len(*reqs) != 1 {
		t.Errorf("CheckLog of another CI's status = %q, %v after %d requests", log, err, len(*reqs))
	}

	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, runs}, reply{404, `{"message":"The target couldn't be found."}`})
	if _, err := f.CheckLog(context.Background(), check); status(err) != 404 {
		t.Errorf("CheckLog on Forgejo 15 = %v, want the 404", err)
	}

	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, runs}, reply{200, `[{"id":91},{"id":92}]`}, reply{200, " \n"})
	if log, err := f.CheckLog(context.Background(), check); log != "" || noLog(err) != "job 92 of run https://git.rodo.nl/willem/cinderline/actions/runs/7 has an empty log" {
		t.Errorf("CheckLog of an empty log = %q, %v", log, err)
	}

	f, reqs, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git")
	if log, err := f.CheckLog(context.Background(), Check{Name: "lint", head: "abc"}); log != "" || noLog(err) != "the status links no page" || len(*reqs) != 0 {
		t.Errorf("CheckLog of a status without a URL = %q, %v after %d requests", log, err, len(*reqs))
	}
}

// CLR-343: Forgejo 15.0.11 on git.rodo.nl links a status to its job by a
// path without the host. The status is its real answer for pull request
// #410, trimmed to the fields read; the runs and jobs are not (that
// Forgejo has no jobs API), so they are in codeberg.org's shapes.
func TestForgejoCheckLogOfRelativeLink(t *testing.T) {
	const repo = "https://git.rodo.nl/api/v1/repos/willem/cinderline"
	const sha = "6b212d45b1939876c8db4cb1728be4db4a7c7a0c"
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{200, `[{"head":{"label":"cinderline/CL-507","ref":"cinderline/CL-507","sha":"` + sha + `"},"state":"open"}]`},
		reply{200, `{"state":"failure","sha":"` + sha + `","total_count":3,"statuses":[` +
			`{"id":6,"status":"success","target_url":"/willem/cinderline/actions/runs/919/jobs/1","description":"Has been skipped","context":"ci / deploy (pull_request)"},` +
			`{"id":7,"status":"failure","target_url":"/willem/cinderline/actions/runs/919/jobs/0","description":"Failing after 1m55s","context":"ci / test (pull_request)"},` +
			`{"id":10,"status":"success","target_url":"/willem/cinderline/actions/runs/919/jobs/2","description":"Successful in 2s","context":"ci / notify (pull_request)"}]}`},
		reply{200, `{"workflow_runs":[{"id":1201,"index_in_repo":919,"html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/919"}],"total_count":1}`},
		reply{200, `[{"id":3301,"html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/919/jobs/0"},{"id":3302,"html_url":"https://git.rodo.nl/willem/cinderline/actions/runs/919/jobs/1"}]`},
		reply{200, "FAILED  ExampleTest"})
	s, err := f.MergeState(context.Background(), "cinderline/CL-507", "main", false)
	if err != nil || len(s.Failed) != 1 || s.Failed[0].URL != "/willem/cinderline/actions/runs/919/jobs/0" {
		t.Fatalf("MergeState = %+v, %v", s, err)
	}
	if log, err := f.CheckLog(context.Background(), s.Failed[0]); log != "FAILED  ExampleTest" || err != nil {
		t.Errorf("CheckLog = %q, %v", log, err)
	}
	wantURLs(t, (*reqs)[2:], "GET "+repo+"/actions/runs?head_sha="+sha, "GET "+repo+"/actions/runs/1201/jobs", "GET "+repo+"/actions/jobs/3301/logs")
}

// noLog is the why of err when it is a *NoLog, else err's text.
func noLog(err error) string {
	var none *NoLog
	if errors.As(err, &none) {
		return none.Why
	}
	return fmt.Sprint(err)
}

// CLR-244: a combined failure without a failed status is one check that
// says so; an external CI's status, such as Woodpecker's, has no log the
// forge serves, so its log is its description with the reason.
func TestForgejoFailedWithoutStatusesAndExternalCI(t *testing.T) {
	const prs = `[{"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"abc"},"state":"open"}]`
	f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, prs}, reply{200, `{"state":"error","statuses":[]}`})
	s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
	want := PullState{State: MergeFailed, Head: "abc", Failed: []Check{
		{Name: "combined status", Description: "The head's combined commit status is error without a failed status.", head: "abc",
			DescriptionCode: text.Coded{Code: "combined_status", Values: text.Values{"state": "error"}}},
	}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("MergeState = %+v, %v; want %+v", s, err, want)
	}

	woodpecker := Check{Name: "ci/woodpecker/pr/test", Description: "Pipeline failed at step test", URL: "https://ci.example.com/repos/1/pipeline/5", head: "abc"}
	f, _, _ = recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", reply{200, `{"workflow_runs":[]}`})
	log, _, err := Log(context.Background(), f, woodpecker)
	if !strings.HasPrefix(noLog(err), "none of the 0 runs") || !strings.Contains(log, "with the CI that reported it") || !strings.HasSuffix(log, "Pipeline failed at step test") {
		t.Errorf("Log = %q, %v", log, err)
	}
}

// App decision 2026-12-20-merge-check-notes: Forgejo's mergeable on the
// pull request it lists is its merge answer. false is also a draft or a
// merge still being tested, so it is unmergeable, never a conflict; true or
// left out says nothing. A running status is Running.
func TestForgejoMergeStateMergeable(t *testing.T) {
	pr := func(fields string) reply {
		return reply{200, `[{"number":7,"head":{"label":"cinderline/EMBER-1","ref":"cinderline/EMBER-1","sha":"abc"},"state":"open","merged":false` + fields + `}]`}
	}
	running := reply{200, `{"state":"pending","statuses":[{"status":"pending","context":"ci / test"}]}`}
	for _, tt := range []struct {
		name        string
		fields      string
		unmergeable bool
	}{
		{"not mergeable", `,"mergeable":false,"draft":true`, true},
		{"mergeable", `,"mergeable":true`, false},
		{"left out", ``, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", pr(tt.fields), running)
			s, err := f.MergeState(context.Background(), "cinderline/EMBER-1", "main", false)
			if err != nil || s.State != MergePending || !s.Running || s.Unmergeable != tt.unmergeable || s.Conflict || s.MergeStatus != "" {
				t.Errorf("MergeState = %+v, %v; want running, unmergeable %v and nothing else", s, err, tt.unmergeable)
			}
		})
	}
}

// CancelMerge deletes the scheduled merge: Forgejo answers 204, 404 when
// none is scheduled, and 403 when the token's user may not.
func TestForgejoCancelMerge(t *testing.T) {
	for _, tt := range []struct {
		name  string
		reply reply
		want  string // "": no error
	}{
		{"scheduled", reply{204, ``}, ""},
		{"nothing scheduled", reply{404, `{"message":"The target couldn't be found."}`}, ""},
		{"refused", reply{403, `{"message":"user has no permission to cancel the scheduled auto merge"}`}, "403: user has no permission"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git", tt.reply)
			err := f.CancelMerge(context.Background(), PullRequest{Number: 7})
			if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Errorf("CancelMerge = %v, want %q", err, tt.want)
			}
			wantURLs(t, *reqs, "DELETE "+pulls+"/7/merge")
		})
	}
}

// SetBody sends the body alone: Forgejo changes only the fields it gets.
func TestForgejoSetBody(t *testing.T) {
	f, reqs, _ := recordedForgejo(t, "https://git.rodo.nl/willem/cinderline.git",
		reply{201, `{"number":7}`}, reply{404, `{"message":"The target couldn't be found."}`})
	if err := f.SetBody(context.Background(), PullRequest{Number: 7}, "B2"); err != nil {
		t.Error(err)
	}
	if err := f.SetBody(context.Background(), PullRequest{Number: 7}, "B2"); err == nil || !strings.Contains(err.Error(), "404: The target couldn't be found.") {
		t.Errorf("SetBody = %v, want the 404 and its message", err)
	}
	wantURLs(t, *reqs, "PATCH "+pulls+"/7", "PATCH "+pulls+"/7")
	if got, want := (*reqs)[0].body, map[string]any{"body": "B2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}
