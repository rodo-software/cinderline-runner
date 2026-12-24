package forge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

var _ Forge = (*GitHub)(nil)

// GitHub is the Forge of a repository on github.com or on a GitHub
// Enterprise Server host (decisions 0117, 2026-11-04-github-enterprise).
// Its token stays in this process: it is sent only to the repository's own
// API host and never put in an error or a log line.
type GitHub struct {
	HTTP *http.Client // set by NewGitHub; replace it before first use, e.g. in tests

	repo    string // REST base of the repository: <api>/repos/<owner>/<repo>
	web     string // the repository's page: https://<host>/<owner>/<repo>
	graphql string
	owner   string
	token   string
}

// NewGitHub returns the Forge of repository, given as https://host/o/r,
// with or without .git. On github.com the API is api.github.com; on any
// other host it is GitHub Enterprise Server's https://<host>/api/v3, with
// GraphQL beside it at /api/graphql, with the repository's port.
func NewGitHub(repository, token string) (*GitHub, error) {
	host, path, err := parseRepository(repository)
	if err != nil {
		return nil, err
	}
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return nil, fmt.Errorf("repository URL %q does not name a GitHub owner/repository", repository)
	}
	api, graphql := "https://"+host+"/api/v3", "https://"+host+"/api/graphql"
	if host == "github.com" {
		api, graphql = "https://api.github.com", "https://api.github.com/graphql"
	}
	return &GitHub{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		repo:    api + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo),
		graphql: graphql,
		web:     "https://" + host + "/" + url.PathEscape(owner) + "/" + url.PathEscape(repo),
		owner:   owner,
		token:   token,
	}, nil
}

// githubPull is the part of a GitHub pull request the runner reads.
type githubPull struct {
	Number   int    `json:"number"`
	HTMLURL  string `json:"html_url"`
	NodeID   string `json:"node_id"`
	State    string `json:"state"`
	MergedAt string `json:"merged_at"`
	// nil when auto-merge is not enabled, or the field is null or absent.
	AutoMerge *json.RawMessage `json:"auto_merge"`
	Head      struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (p githubPull) pullRequest() PullRequest {
	return PullRequest{Number: p.Number, URL: p.HTMLURL, Target: p.Base.Ref}
}

func (g *GitHub) DefaultBranch(ctx context.Context) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := g.do(ctx, http.MethodGet, g.repo, nil, &r)
	return r.DefaultBranch, err
}

func (g *GitHub) OpenPullRequest(ctx context.Context, in PullRequestInput) (PullRequest, error) {
	var pr githubPull
	err := g.do(ctx, http.MethodPost, g.repo+"/pulls", map[string]string{
		"head": in.Branch, "base": in.Base, "title": in.Title, "body": in.Body,
	}, &pr)
	// GitHub answers 422 when the branch already has an open pull request; other 422s, such as no commits, find none.
	if status(err) == http.StatusUnprocessableEntity {
		if found, ok, ferr := g.FindPullRequest(ctx, in.Branch, in.Base); ferr == nil && ok {
			found.AlreadyOpen = true
			return found, nil
		}
	}
	if err != nil {
		return PullRequest{}, err
	}
	return pr.pullRequest(), nil
}

func (g *GitHub) SetBody(ctx context.Context, pr PullRequest, body string) error {
	return g.do(ctx, http.MethodPatch, g.repo+"/pulls/"+strconv.Itoa(pr.Number), map[string]string{"body": body}, nil)
}

func (g *GitHub) FindPullRequest(ctx context.Context, branch, base string) (PullRequest, bool, error) {
	var prs []githubPull
	if err := g.do(ctx, http.MethodGet, g.pulls("open", branch), nil, &prs); err != nil {
		return PullRequest{}, false, err
	}
	prs = slices.DeleteFunc(prs, func(pr githubPull) bool { return pr.Head.Ref != branch })
	if len(prs) == 0 {
		return PullRequest{}, false, nil
	}
	into := slices.IndexFunc(prs, func(pr githubPull) bool { return pr.Base.Ref == base })
	return prs[max(into, 0)].pullRequest(), true, nil
}

// RequestMerge enables auto-merge over GraphQL, so GitHub merges once checks
// pass, with the method mergeMethod picks. It needs "Allow auto-merge".
// GitHub refuses auto-merge with "clean status" on a pull request that can
// merge right now, which just after the push may be before CI started; then
// it merges directly only when now, pinned to pr.Head, the commit whose
// checks passed, so a newer push is refused (409), not merged. On a base
// branch without protection GitHub never auto-merges and, while the pull
// request cannot merge yet, answers "Protected branch rules not configured".
// Both answers, "clean status" when not now, are ErrNoAutoMerge, and the
// caller waits for the checks itself (decisions 2026-12-04-github-merge-without-protection,
// 2026-12-04-github-merge-right-after-push).
// Deleting the branch is the repository's own setting (0117). A 405 is not
// retried, unlike on Forgejo.
func (g *GitHub) RequestMerge(ctx context.Context, pr PullRequest, now bool) error {
	// The mutation takes the node ID, which PullRequest does not carry, so it is read first.
	var p githubPull
	if err := g.do(ctx, http.MethodGet, g.repo+"/pulls/"+strconv.Itoa(pr.Number), nil, &p); err != nil {
		return err
	}
	if p.NodeID == "" {
		return fmt.Errorf("GitHub named no node ID for pull request %d", pr.Number)
	}
	method, err := g.mergeMethod(ctx)
	if err != nil {
		return err
	}
	err = g.mutate(ctx, "mutation($id: ID!, $method: PullRequestMergeMethod!) { enablePullRequestAutoMerge(input: { pullRequestId: $id, mergeMethod: $method }) { clientMutationId } }",
		map[string]string{"id": p.NodeID, "method": strings.ToUpper(method)})
	var e *apiError
	if !errors.As(err, &e) || e.status != http.StatusOK {
		return err
	}
	clean := strings.Contains(e.message, "clean status")
	if clean && now {
		return g.do(ctx, http.MethodPut, g.repo+"/pulls/"+strconv.Itoa(pr.Number)+"/merge",
			map[string]string{"merge_method": method, "sha": pr.Head}, nil)
	}
	if clean || strings.Contains(e.message, "Protected branch rules not configured") {
		return ErrNoAutoMerge
	}
	return err
}

// CancelMerge disables auto-merge over GraphQL; REST has no call for it.
// shortcut: a pull request already in a merge queue is not taken out of it
// (dequeuePullRequest); add that once a repository with a queue needs it.
func (g *GitHub) CancelMerge(ctx context.Context, pr PullRequest) error {
	var p githubPull
	if err := g.do(ctx, http.MethodGet, g.repo+"/pulls/"+strconv.Itoa(pr.Number), nil, &p); err != nil {
		return err
	}
	if p.AutoMerge == nil {
		return nil
	}
	return g.mutate(ctx, "mutation($id: ID!) { disablePullRequestAutoMerge(input: { pullRequestId: $id }) { clientMutationId } }",
		map[string]string{"id": p.NodeID})
}

// mutate sends one GraphQL mutation. GitHub answers a refused one with 200
// and errors: an *apiError with status 200 and their messages.
func (g *GitHub) mutate(ctx context.Context, query string, variables map[string]string) error {
	var r struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := g.do(ctx, http.MethodPost, g.graphql, map[string]any{"query": query, "variables": variables}, &r); err != nil {
		return err
	}
	if len(r.Errors) == 0 {
		return nil
	}
	msgs := make([]string, len(r.Errors))
	for i, e := range r.Errors {
		msgs[i] = e.Message
	}
	return &apiError{forge: "GitHub", method: http.MethodPost, url: g.graphql, status: http.StatusOK, message: strings.Join(msgs, "; ")}
}

// mergeMethod is the first merge method the repository allows, in the
// order squash, merge commit, rebase, as the REST merge names it (decision
// 2026-12-04-github-merge-method). GitHub leaves the allow_* fields out for
// a token without contents:write; then, as when it allows none, squash.
func (g *GitHub) mergeMethod(ctx context.Context) (string, error) {
	var r struct {
		Squash *bool `json:"allow_squash_merge"`
		Merge  *bool `json:"allow_merge_commit"`
		Rebase *bool `json:"allow_rebase_merge"`
	}
	if err := g.do(ctx, http.MethodGet, g.repo, nil, &r); err != nil {
		return "", err
	}
	switch {
	case r.Squash == nil || *r.Squash:
		return "squash", nil
	case r.Merge != nil && *r.Merge:
		return "merge", nil
	case r.Rebase != nil && *r.Rebase:
		return "rebase", nil
	}
	return "squash", nil
}

func (g *GitHub) MergeState(ctx context.Context, branch, base string, merge bool) (PullState, error) {
	var prs []githubPull
	if err := g.do(ctx, http.MethodGet, g.pulls("all", branch), nil, &prs); err != nil {
		return PullState{}, err
	}
	if len(prs) == 0 {
		return PullState{}, nil
	}
	into := slices.IndexFunc(prs, func(pr githubPull) bool { return pr.State == "open" && pr.Base.Ref == base })
	pr := prs[max(into, 0)] // else the newest: GitHub lists by creation, newest first
	switch {
	case pr.MergedAt != "":
		return PullState{State: MergeMerged, Head: pr.Head.SHA, URL: pr.HTMLURL}, nil
	case pr.State == "closed":
		return PullState{State: MergeClosed, Head: pr.Head.SHA, URL: pr.HTMLURL}, nil
	}
	s := PullState{State: MergePending, Head: pr.Head.SHA, URL: pr.HTMLURL, Target: pr.Base.Ref}
	if merge {
		// Only the single pull request carries GitHub's merge answer, not the list.
		var one struct {
			Mergeable      *bool  `json:"mergeable"` // null while GitHub computes it
			MergeableState string `json:"mergeable_state"`
		}
		if err := g.do(ctx, http.MethodGet, g.repo+"/pulls/"+strconv.Itoa(pr.Number), nil, &one); err != nil {
			return PullState{}, err
		}
		switch one.MergeableState {
		case "dirty":
			s.Conflict = true
		case "", "unknown", "clean", "has_hooks": // not computed yet, or nothing in the way
		default: // blocked, behind, unstable, draft
			s.MergeStatus = one.MergeableState
		}
		if one.Mergeable != nil && !*one.Mergeable {
			s.Conflict, s.MergeStatus = true, "" // false is GitHub's word for conflicts
		}
	}
	commit := g.repo + "/commits/" + url.PathEscape(pr.Head.SHA)
	runs, err := g.checkRuns(ctx, commit)
	// A fine-grained token has no Checks permission; a rate-limit 403 is no
	// refusal and the fallback only spends more of the same quota (CLR-466).
	fallback := status(err) == http.StatusForbidden && !rateLimited(err)
	if fallback {
		runs, err = g.actionsJobs(ctx, pr.Head.SHA)
	}
	if err != nil {
		return PullState{}, err
	}
	for _, c := range runs {
		if c.Status != "completed" {
			s.Running = true
		}
		if c.failed() {
			s.State = MergeFailed
			s.Failed = append(s.Failed, c.check())
		}
	}
	var st struct {
		Statuses []struct {
			State       string `json:"state"`
			Context     string `json:"context"`
			Description string `json:"description"` // may be null
			TargetURL   string `json:"target_url"`  // may be null
		} `json:"statuses"`
	}
	if err := g.do(ctx, http.MethodGet, commit+"/status?per_page=100", nil, &st); err != nil {
		return PullState{}, err
	}
	for _, c := range st.Statuses { // the top-level state is ignored: pending when the commit has no statuses
		switch c.State {
		case "pending":
			s.Running = true
		case "failure", "error":
			s.State = MergeFailed
			s.Failed = append(s.Failed, Check{Name: c.Context, Description: c.Description, URL: c.TargetURL})
		}
	}
	if !fallback && s.State == MergePending && !s.Running {
		// A workflow run that failed without jobs has no check run. Seeing it
		// costs a request, so only where the head would else count as green
		// (decision 2026-12-24-github-runs-without-jobs).
		runs, err := g.workflowRuns(ctx, pr.Head.SHA)
		if err != nil && status(err) != http.StatusNotFound { // 404: a GitHub without Actions; the token has just read the repository
			return PullState{}, err
		}
		for _, r := range runs {
			if r.failed() {
				s.State = MergeFailed
				s.Failed = append(s.Failed, r.check())
			}
		}
	}
	if s.State == MergePending && !s.Running && pr.AutoMerge == nil {
		s.Unscheduled, s.UnscheduledCode = "GitHub has no auto-merge enabled on it", text.Coded{Code: "merge_dropped_github"}
	}
	return s, nil
}

// githubCheckRun is a GitHub check run, or an Actions job or workflow run:
// those have the same id, name, status, conclusion and html_url, and no
// output.
type githubCheckRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"` // queued, in_progress, completed, ...
	Conclusion string `json:"conclusion"`
	HTMLURL    string `json:"html_url"`
	Output     struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Text    string `json:"text"`
	} `json:"output"`
	App struct {
		Slug string `json:"slug"`
	} `json:"app"`
}

// failed says whether the check has ended in anything but the conclusions
// GitHub itself lets a merge through on, so also in one GitHub adds later.
// "" is a check that has not ended.
func (c githubCheckRun) failed() bool {
	return !slices.Contains([]string{"", "success", "neutral", "skipped"}, c.Conclusion)
}

// check is the failed c as a Check.
func (c githubCheckRun) check() Check {
	check := Check{Name: c.Name, Description: cmp.Or(c.Output.Title, c.Output.Summary), URL: c.HTMLURL}
	if c.App.Slug == "github-actions" { // an Actions check run's ID is its job's
		check.job = strconv.FormatInt(c.ID, 10)
	}
	output := []string{strings.TrimSpace(c.Output.Title), strings.TrimSpace(c.Output.Summary), strings.TrimSpace(c.Output.Text)}
	check.text = strings.Join(slices.DeleteFunc(output, func(s string) bool { return s == "" }), "\n\n")
	return check
}

// checkRuns is the check runs of the commit at the REST URL commit.
// shortcut: 100 check runs to a page, at most 10 pages.
func (g *GitHub) checkRuns(ctx context.Context, commit string) ([]githubCheckRun, error) {
	var runs []githubCheckRun
	for page := 1; page <= 10; page++ {
		var checks struct {
			CheckRuns []githubCheckRun `json:"check_runs"`
		}
		if err := g.do(ctx, http.MethodGet, commit+"/check-runs?per_page=100&page="+strconv.Itoa(page), nil, &checks); err != nil {
			return nil, err
		}
		runs = append(runs, checks.CheckRuns...)
		if len(checks.CheckRuns) < 100 {
			break
		}
	}
	return runs, nil
}

// actionsJobs is the GitHub Actions jobs of the workflow runs on sha, as
// check runs of the github-actions app, for a token GitHub refuses the
// check runs: a fine-grained one, which cannot have "Checks: read"
// (decision 2026-12-05-github-actions-fallback). A workflow run not
// completed counts as a running check, also before it has jobs; one that
// failed without a failed job, such as one GitHub could not start, is a
// failed check itself, described by its conclusion (CLR-583).
// shortcut: check runs of other apps (Vercel, CodeQL, ...) are not seen
// this way; a classic token reads them. The first 100 jobs of a run, its
// latest attempt.
func (g *GitHub) actionsJobs(ctx context.Context, sha string) ([]githubCheckRun, error) {
	runs, err := g.workflowRuns(ctx, sha)
	if err != nil {
		return nil, err
	}
	var out []githubCheckRun
	for _, r := range runs {
		var jobs struct {
			Jobs []githubCheckRun `json:"jobs"`
		}
		if err := g.do(ctx, http.MethodGet, g.repo+"/actions/runs/"+strconv.FormatInt(r.ID, 10)+"/jobs?per_page=100", nil, &jobs); err != nil {
			return nil, err
		}
		if r.Status != "completed" || r.failed() && !slices.ContainsFunc(jobs.Jobs, githubCheckRun.failed) {
			out = append(out, r)
		}
		for _, j := range jobs.Jobs {
			j.App.Slug = "github-actions"
			out = append(out, j)
		}
	}
	return out, nil
}

// workflowRuns is the GitHub Actions workflow runs on sha, as check runs
// whose output is their conclusion.
// shortcut: 100 runs to a page, at most 10 pages.
func (g *GitHub) workflowRuns(ctx context.Context, sha string) ([]githubCheckRun, error) {
	var out []githubCheckRun
	for page := 1; page <= 10; page++ {
		var runs struct {
			WorkflowRuns []struct {
				githubCheckRun
				Path string `json:"path"`
			} `json:"workflow_runs"`
		}
		u := g.repo + "/actions/runs?head_sha=" + url.QueryEscape(sha) + "&per_page=100&page=" + strconv.Itoa(page)
		if err := g.do(ctx, http.MethodGet, u, nil, &runs); err != nil {
			return nil, err
		}
		for _, r := range runs.WorkflowRuns {
			r.Name = cmp.Or(r.Name, r.Path) // GitHub leaves the name of a run it could not start empty
			r.Output.Title = r.Conclusion
			out = append(out, r.githubCheckRun)
		}
		if len(runs.WorkflowRuns) < 100 {
			break
		}
	}
	return out, nil
}

func (g *GitHub) CompareURL(start, branch string) string {
	return g.web + "/compare/" + start + "..." + branch
}

// CheckLog reads the log of a GitHub Actions job. GitHub answers with a
// redirect to the text elsewhere, which the client follows without the
// token. It needs "Actions: read".
func (g *GitHub) CheckLog(ctx context.Context, c Check) (string, error) {
	if c.job == "" {
		return "", nil
	}
	h := g.auth()
	h["Accept"] = "application/vnd.github+json" // as GitHub's docs ask; the text it redirects to is plain
	return logTail(ctx, g.HTTP, "GitHub", g.repo+"/actions/jobs/"+c.job+"/logs", h)
}

// pulls is the list of the branch's pull requests in state, by head
// owner:branch, which only matches branches in the repository itself.
func (g *GitHub) pulls(state, branch string) string {
	return g.repo + "/pulls?state=" + state + "&head=" + url.QueryEscape(g.owner+":"+branch)
}

// do sends one API request with in as its JSON body, when not nil, and
// decodes a 2xx answer into out.
func (g *GitHub) do(ctx context.Context, method, u string, in, out any) error {
	h := g.auth()
	h["Accept"] = "application/vnd.github+json"
	return do(ctx, g.HTTP, "GitHub", method, u, h, githubMessage, in, out)
}

// auth is the headers that authenticate a request.
func (g *GitHub) auth() map[string]string {
	return map[string]string{"Authorization": "Bearer " + g.token, "X-GitHub-Api-Version": "2022-11-28"}
}

// githubMessage is the message of an error answer, GitHub's or Forgejo's: its JSON message, else
// the start of its text.
func githubMessage(data []byte) string {
	var r struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &r) == nil && r.Message != "" {
		return r.Message
	}
	return textStart(string(data))
}
