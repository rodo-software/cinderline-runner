package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

var _ Forge = (*GitLab)(nil)

// GitLab is the Forge of a repository on gitlab.com or a self-managed
// GitLab (decision 2026-11-04-gitlab-and-forge-per-project). Its token
// stays in this process: it is sent only to the repository's own API host
// and never put in an error or a log line.
type GitLab struct {
	HTTP *http.Client // set by NewGitLab; replace it before first use, e.g. in tests

	project string // REST base of the project: <host>/api/v4/projects/<group%2F...%2Frepo>
	web     string // the project's page: https://<host>/<group>/.../<repo>
	token   string
}

// NewGitLab returns the Forge of repository, given as https://host/g/r,
// with or without .git, in any depth of subgroups. Its API is
// https://<host>/api/v4 on any host, with the repository's port: the
// project's forge, not the host, says it is GitLab.
func NewGitLab(repository, token string) (*GitLab, error) {
	host, path, err := parseRepository(repository)
	if err != nil {
		return nil, err
	}
	segments := strings.Split(path, "/")
	if len(segments) < 2 {
		return nil, fmt.Errorf("repository URL %q does not name a GitLab group/project", repository)
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return nil, fmt.Errorf("repository URL %q does not name a GitLab group/project", repository)
		}
	}
	return &GitLab{
		HTTP: &http.Client{Timeout: 30 * time.Second, CheckRedirect: sameHost},
		// PathEscape also escapes the slashes: GitLab takes the project's full path as one segment.
		project: "https://" + host + "/api/v4/projects/" + url.PathEscape(path),
		web:     "https://" + host + "/" + path,
		token:   token,
	}, nil
}

// sameHost refuses a redirect to another host, another port or plain http.
// Go drops an Authorization header on the way to another host, but never a
// custom one such as PRIVATE-TOKEN (CLR-561). The refusal is GitLab's own
// 3xx answer, so send does not try it again.
func sameHost(req *http.Request, via []*http.Request) error {
	from, _, _ := parseRepository(via[0].URL.String())
	if to, _, err := parseRepository(req.URL.String()); err != nil || to != from {
		return &apiError{forge: "GitLab", method: via[0].Method, url: via[0].URL.String(), status: req.Response.StatusCode,
			// No scheme://, which the app client would cut to <URL>, host included.
			message: "a redirect to " + req.URL.Host + " over " + req.URL.Scheme + ", not followed: the token goes only to " + from + " over https"}
	}
	if len(via) >= 10 { // the limit of Go's own CheckRedirect, which this one replaces
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// gitlabMR is the part of a GitLab merge request the runner reads.
type gitlabMR struct {
	IID          int    `json:"iid"`
	WebURL       string `json:"web_url"`
	SHA          string `json:"sha"` // the head
	State        string `json:"state"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	// A merge request from a fork has its own source project; its branch
	// can have the same name as the runner's (CLR-237).
	SourceProjectID int `json:"source_project_id"`
	TargetProjectID int `json:"target_project_id"`
}

// own reports whether mr comes from the project itself, not from a fork.
func (mr gitlabMR) own() bool { return mr.SourceProjectID == mr.TargetProjectID }

func (mr gitlabMR) pullRequest() PullRequest {
	return PullRequest{Number: mr.IID, URL: mr.WebURL, Target: mr.TargetBranch}
}

func (g *GitLab) DefaultBranch(ctx context.Context) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := g.do(ctx, http.MethodGet, g.project, nil, &r)
	return r.DefaultBranch, err
}

func (g *GitLab) OpenPullRequest(ctx context.Context, in PullRequestInput) (PullRequest, error) {
	var mr gitlabMR
	err := g.do(ctx, http.MethodPost, g.project+"/merge_requests", map[string]string{
		"source_branch": in.Branch, "target_branch": in.Base, "title": in.Title, "description": in.Body,
	}, &mr)
	// GitLab answers 409 when the source branch already has an open merge request.
	if status(err) == http.StatusConflict {
		if found, ok, ferr := g.FindPullRequest(ctx, in.Branch, in.Base); ferr == nil && ok {
			found.AlreadyOpen = true
			return found, nil
		}
	}
	if err != nil {
		return PullRequest{}, err
	}
	return mr.pullRequest(), nil
}

// quickAction is the start of a line GitLab may run as a quick action, such
// as /close or /merge; it drops every \r before it looks.
var quickAction = regexp.MustCompile(`(?m)^\r*/`)

// SetBody puts a space before a line's leading slash: GitLab runs the quick
// actions of a description it updates, which would change more than the body
// (its lib/gitlab/quick_actions/extractor.rb, read 2026-12-22).
func (g *GitLab) SetBody(ctx context.Context, pr PullRequest, body string) error {
	return g.do(ctx, http.MethodPut, g.project+"/merge_requests/"+strconv.Itoa(pr.Number),
		map[string]string{"description": quickAction.ReplaceAllString(body, " /")}, nil)
}

func (g *GitLab) FindPullRequest(ctx context.Context, branch, base string) (PullRequest, bool, error) {
	var mrs []gitlabMR
	if err := g.do(ctx, http.MethodGet, g.project+"/merge_requests?state=opened&source_branch="+url.QueryEscape(branch), nil, &mrs); err != nil {
		return PullRequest{}, false, err
	}
	mrs = slices.DeleteFunc(mrs, func(mr gitlabMR) bool { return mr.SourceBranch != branch || !mr.own() })
	if len(mrs) == 0 {
		return PullRequest{}, false, nil
	}
	into := slices.IndexFunc(mrs, func(mr gitlabMR) bool { return mr.TargetBranch == base })
	return mrs[max(into, 0)].pullRequest(), true, nil
}

// RequestMerge asks GitLab to squash-merge the merge request and delete its
// branch once the pipeline succeeds. A refusal, such as a 405 when it
// cannot be merged, is not retried.
func (g *GitLab) RequestMerge(ctx context.Context, pr PullRequest, _ bool) error {
	var r json.RawMessage
	return g.do(ctx, http.MethodPut, g.project+"/merge_requests/"+strconv.Itoa(pr.Number)+"/merge", map[string]bool{
		// auto_merge replaced merge_when_pipeline_succeeds in GitLab 17.11; both are sent so an older GitLab does not merge at once.
		"auto_merge":                   true,
		"merge_when_pipeline_succeeds": true,
		"squash":                       true,
		"should_remove_source_branch":  true,
	}, &r)
}

// CancelMerge cancels the auto-merge. GitLab answers 201 also when it
// cancelled nothing, with an error in the body whose http_status 406 means
// both "none set" and "could not cancel it" (its source, read 2026-12-22), so
// the merge request says first whether one is set. GitLab 19.5 deprecated
// this endpoint for cancel_auto_merge, which older ones do not have.
func (g *GitLab) CancelMerge(ctx context.Context, pr PullRequest) error {
	mr := g.project + "/merge_requests/" + strconv.Itoa(pr.Number)
	var one struct {
		MergeWhenPipelineSucceeds bool `json:"merge_when_pipeline_succeeds"`
	}
	if err := g.do(ctx, http.MethodGet, mr, nil, &one); err != nil || !one.MergeWhenPipelineSucceeds {
		return err
	}
	var r struct {
		Status     string `json:"status"`
		Message    string `json:"message"`
		HTTPStatus int    `json:"http_status"`
	}
	u := mr + "/cancel_merge_when_pipeline_succeeds"
	if err := g.do(ctx, http.MethodPost, u, nil, &r); err != nil {
		return err
	}
	if r.Status != "success" {
		return &apiError{forge: "GitLab", method: http.MethodPost, url: u, status: r.HTTPStatus, message: r.Message}
	}
	return nil
}

func (g *GitLab) MergeState(ctx context.Context, branch, base string, _ bool) (PullState, error) {
	var mrs []gitlabMR
	if err := g.do(ctx, http.MethodGet, g.project+"/merge_requests?source_branch="+url.QueryEscape(branch)+"&state=all", nil, &mrs); err != nil {
		return PullState{}, err
	}
	mrs = slices.DeleteFunc(mrs, func(mr gitlabMR) bool { return !mr.own() })
	if len(mrs) == 0 {
		return PullState{}, nil
	}
	into := slices.IndexFunc(mrs, func(mr gitlabMR) bool { return mr.State == "opened" && mr.TargetBranch == base })
	mr := mrs[max(into, 0)] // else the newest of the project's own: GitLab lists by creation, newest first
	switch mr.State {
	case "merged":
		return PullState{State: MergeMerged, Head: mr.SHA, URL: mr.WebURL}, nil
	case "closed":
		return PullState{State: MergeClosed, URL: mr.WebURL}, nil
	}
	// The list leaves out head_pipeline; only the single merge request carries it.
	var one struct {
		SHA          string `json:"sha"` // the head; a merged results pipeline runs on another commit
		HeadPipeline *struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			WebURL     string `json:"web_url"`
			YAMLErrors string `json:"yaml_errors"`
		} `json:"head_pipeline"`
		MergeWhenPipelineSucceeds bool   `json:"merge_when_pipeline_succeeds"`
		DetailedMergeStatus       string `json:"detailed_merge_status"`
	}
	if err := g.do(ctx, http.MethodGet, g.project+"/merge_requests/"+strconv.Itoa(mr.IID), nil, &one); err != nil {
		return PullState{}, err
	}
	s := PullState{State: MergePending, Head: one.SHA, URL: mr.WebURL, Target: mr.TargetBranch}
	p := one.HeadPipeline
	if p != nil && gitlabRunning(p.Status) {
		s.Running = true
	}
	// The head commit's statuses, which external CI sets, count too.
	var sts []struct {
		Name         string `json:"name"`
		Status       string `json:"status"`
		Description  string `json:"description"` // may be null
		TargetURL    string `json:"target_url"`  // may be null
		AllowFailure bool   `json:"allow_failure"`
	}
	if err := g.do(ctx, http.MethodGet, g.project+"/repository/commits/"+url.PathEscape(one.SHA)+"/statuses?per_page=100", nil, &sts); err != nil {
		return PullState{}, err
	}
	if p != nil && (p.Status == "failed" || p.Status == "canceled") {
		// shortcut: this list is read on every pass of the Review upkeep while
		// the pipeline stays failed, one request; the logs are read once per head.
		s.State = MergeFailed
		var jobs []struct {
			ID            int64  `json:"id"`
			Name          string `json:"name"`
			FailureReason string `json:"failure_reason"`
			WebURL        string `json:"web_url"`
			AllowFailure  bool   `json:"allow_failure"`
		}
		// Canceled jobs too: a canceled pipeline counts as failed, as a cancelled check run does on GitHub.
		if err := g.do(ctx, http.MethodGet, g.project+"/pipelines/"+strconv.FormatInt(p.ID, 10)+"/jobs?scope%5B%5D=failed&scope%5B%5D=canceled&per_page=100", nil, &jobs); err != nil {
			return PullState{}, err
		}
		for _, j := range jobs {
			if !j.AllowFailure { // an allowed failure does not fail the pipeline
				s.Failed = append(s.Failed, Check{Name: j.Name, Description: j.FailureReason, URL: j.WebURL, job: strconv.FormatInt(j.ID, 10)})
			}
		}
	}
	for _, c := range sts {
		// A GitLab job's status targets its /-/jobs/ page; the others are external CI.
		if strings.Contains(c.TargetURL, "/-/jobs/") {
			continue
		}
		switch {
		case gitlabRunning(c.Status):
			s.Running = true
		case c.Status == "failed" || c.Status == "canceled":
			if c.AllowFailure {
				continue
			}
			s.State = MergeFailed
			s.Failed = append(s.Failed, Check{Name: c.Name, Description: c.Description, URL: c.TargetURL})
		}
	}
	if p != nil && (p.Status == "failed" || p.Status == "canceled") && len(s.Failed) == 0 {
		// A failed pipeline without a failed job or status is one check with what GitLab says of it.
		words := "The head pipeline's status is " + p.Status + " without a failed job."
		noLog := text.Coded{Code: "no_log_pipeline", Values: text.Values{"status": p.Status}}
		if p.YAMLErrors != "" {
			words += "\n\nYAML errors: " + p.YAMLErrors
			noLog = text.Coded{Code: "no_log_pipeline_yaml", Values: text.Values{"status": p.Status, "yaml": p.YAMLErrors}}
		}
		s.Failed = append(s.Failed, Check{Name: "pipeline", Description: "pipeline " + p.Status, URL: p.WebURL, text: words, noLog: noLog,
			DescriptionCode: text.Coded{Code: "pipeline_status", Values: text.Values{"status": p.Status}}})
	}
	switch one.DetailedMergeStatus {
	case "", "mergeable":
	case "conflict":
		s.Conflict = true
	default:
		s.MergeStatus = one.DetailedMergeStatus
	}
	if s.State == MergePending && !s.Running && !one.MergeWhenPipelineSucceeds {
		s.Unscheduled, s.UnscheduledCode = "GitLab has no merge of it scheduled", text.Coded{Code: "merge_dropped_gitlab"}
		if one.DetailedMergeStatus != "" {
			s.Unscheduled += "; its merge status is " + one.DetailedMergeStatus
			s.UnscheduledCode = text.Coded{Code: "merge_dropped_gitlab_status", Values: text.Values{"status": one.DetailedMergeStatus}}
		}
	}
	return s, nil
}

// gitlabRunning says whether a pipeline's or a status's state is one that has not finished yet.
func gitlabRunning(state string) bool {
	switch state {
	case "created", "waiting_for_resource", "preparing", "pending", "running":
		return true
	}
	return false
}

func (g *GitLab) CompareURL(start, branch string) string {
	return g.web + "/-/compare/" + start + "..." + branch
}

// CheckLog reads the job's trace, which the token's api scope covers.
func (g *GitLab) CheckLog(ctx context.Context, c Check) (string, error) {
	if c.job == "" {
		return "", nil
	}
	return logTailMessage(ctx, g.HTTP, "GitLab", g.project+"/jobs/"+c.job+"/trace", map[string]string{"PRIVATE-TOKEN": g.token}, gitlabMessage)
}

// do sends one API request with in as its JSON body, when not nil, and
// decodes a 2xx answer into out.
func (g *GitLab) do(ctx context.Context, method, u string, in, out any) error {
	return do(ctx, g.HTTP, "GitLab", method, u, map[string]string{
		"Accept":        "application/json",
		"PRIVATE-TOKEN": g.token,
	}, gitlabMessage, in, out)
}

// gitlabMessage is the message of an error answer: its JSON message, which
// GitLab sends as a string, a list or an object, else its OAuth error, else
// the start of its text.
func gitlabMessage(data []byte) string {
	var r struct {
		Message json.RawMessage `json:"message"`
		Error   string          `json:"error"`
	}
	s := string(data)
	if json.Unmarshal(data, &r) == nil {
		var m string
		switch {
		case json.Unmarshal(r.Message, &m) == nil && m != "":
			return m
		case len(r.Message) > 0 && string(r.Message) != "null":
			s = string(r.Message)
		case r.Error != "":
			return r.Error
		}
	}
	return textStart(s)
}
