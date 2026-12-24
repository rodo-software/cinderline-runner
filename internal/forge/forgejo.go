package forge

import (
	"context"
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

var _ Forge = (*Forgejo)(nil)

// Forgejo is the Forge of a repository on Forgejo or Gitea, which share
// this API. Its token stays in this process: it is sent only to the
// repository's own API host and never put in an error or a log line.
type Forgejo struct {
	HTTP *http.Client // set by NewForgejo; replace it before first use, e.g. in tests

	repo  string // REST base of the repository: https://<host>/api/v1/repos/<owner>/<repo>
	web   string // the repository's page: https://<host>/<owner>/<repo>
	token string
	sleep func(context.Context, time.Duration) error // between merge attempts; replaced in tests
}

// NewForgejo returns the Forge of repository, given as https://host/o/r,
// with or without .git. Its API is https://<host>/api/v1 on any host, with
// the repository's port.
func NewForgejo(repository, token string) (*Forgejo, error) {
	host, path, err := parseRepository(repository)
	if err != nil {
		return nil, err
	}
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || strings.Trim(owner, ".") == "" || strings.Trim(repo, ".") == "" || strings.Contains(repo, "/") {
		return nil, fmt.Errorf("repository URL %q does not name a Forgejo owner/repository", repository)
	}
	return &Forgejo{
		HTTP:  &http.Client{Timeout: 30 * time.Second},
		repo:  "https://" + host + "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo),
		web:   "https://" + host + "/" + url.PathEscape(owner) + "/" + url.PathEscape(repo),
		token: token,
		sleep: Sleep,
	}, nil
}

// forgejoPull is the part of a Forgejo pull request the runner reads.
type forgejoPull struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	// false also for a draft or while Forgejo still tests the merge, so
	// never read as a conflict; nil when the forge leaves it out.
	Mergeable *bool `json:"mergeable"`
	Head      struct {
		Ref   string `json:"ref"`
		SHA   string `json:"sha"`
		Label string `json:"label"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (p forgejoPull) pullRequest() PullRequest {
	return PullRequest{Number: p.Number, URL: p.HTMLURL, Target: p.Base.Ref}
}

func (f *Forgejo) DefaultBranch(ctx context.Context) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := f.do(ctx, http.MethodGet, f.repo, nil, &r)
	return r.DefaultBranch, err
}

func (f *Forgejo) OpenPullRequest(ctx context.Context, in PullRequestInput) (PullRequest, error) {
	var pr forgejoPull
	err := f.do(ctx, http.MethodPost, f.repo+"/pulls", map[string]string{
		"head": in.Branch, "base": in.Base, "title": in.Title, "body": in.Body,
	}, &pr)
	// Forgejo answers 409 when the branch already has an open pull request.
	if status(err) == http.StatusConflict {
		if found, ok, ferr := f.FindPullRequest(ctx, in.Branch, in.Base); ferr == nil && ok {
			found.AlreadyOpen = true
			return found, nil
		}
	}
	if err != nil {
		return PullRequest{}, err
	}
	return pr.pullRequest(), nil
}

func (f *Forgejo) SetBody(ctx context.Context, pr PullRequest, body string) error {
	return f.do(ctx, http.MethodPatch, f.repo+"/pulls/"+strconv.Itoa(pr.Number), map[string]string{"body": body}, nil)
}

func (f *Forgejo) FindPullRequest(ctx context.Context, branch, base string) (PullRequest, bool, error) {
	pr, err := f.find(ctx, "?state=open&sort=recentupdate&limit="+strconv.Itoa(forgejoPageSize), branch, base, false)
	return pr.pullRequest(), pr.Head.Label != "", err
}

// RequestMerge asks Forgejo to squash-merge the pull request and delete
// its branch once its checks succeed. Forgejo answers 405 while it is still
// checking a new pull request's mergeability, so a 405 is tried again every
// 5 seconds, 12 times in all; other refusals are not. NotMergeable tells the
// last such 405 from a refusal. A 409 saying the pull
// request is already scheduled to auto merge is the merge already asked for:
// the schedule outlives a failed CI run and merges the new head once its
// checks pass (CLR-342). Gitea answers with the same words.
func (f *Forgejo) RequestMerge(ctx context.Context, pr PullRequest, _ bool) error {
	for attempt := 1; ; attempt++ {
		err := f.do(ctx, http.MethodPost, f.repo+"/pulls/"+strconv.Itoa(pr.Number)+"/merge", map[string]any{
			"Do":                        "squash",
			"merge_when_checks_succeed": true,
			"delete_branch_after_merge": true,
		}, nil)
		if alreadyScheduled(err) {
			return nil
		}
		if status(err) != http.StatusMethodNotAllowed || attempt == 12 {
			return err
		}
		if err := f.sleep(ctx, 5*time.Second); err != nil {
			return err
		}
	}
}

// alreadyScheduled is whether err is Forgejo's 409 for a pull request that
// is already scheduled to merge. Other 409s, such as a changed head, stay
// refusals.
func alreadyScheduled(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == http.StatusConflict && strings.Contains(e.message, "already scheduled to auto merge")
}

// CancelMerge removes the scheduled auto merge. The caller found pr just
// now, so a 404 says none is scheduled, as Forgejo's and Gitea's source has
// it (read 2026-12-22).
func (f *Forgejo) CancelMerge(ctx context.Context, pr PullRequest) error {
	err := f.do(ctx, http.MethodDelete, f.repo+"/pulls/"+strconv.Itoa(pr.Number)+"/merge", nil, nil)
	if status(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// MergeState reads the open pull request of branch first: the list is by
// last update, so a closed older one someone commented on would otherwise
// hide the newer open one (CLR-239). Only when none is open does it read
// the list in any state, and take the newest there (CLR-512).
func (f *Forgejo) MergeState(ctx context.Context, branch, base string, _ bool) (PullState, error) {
	pr, err := f.find(ctx, "?state=open&sort=recentupdate&limit="+strconv.Itoa(forgejoPageSize), branch, base, false)
	if err == nil && pr.Head.Label == "" {
		pr, err = f.find(ctx, "?state=all&sort=recentupdate&limit="+strconv.Itoa(forgejoPageSize), branch, base, true)
	}
	switch {
	case err != nil:
		return PullState{}, err
	case pr.Head.Label == "": // none found
		return PullState{}, nil
	case pr.Merged:
		return PullState{State: MergeMerged, Head: pr.Head.SHA, URL: pr.HTMLURL}, nil
	case pr.State == "closed":
		return PullState{State: MergeClosed, Head: pr.Head.SHA, URL: pr.HTMLURL}, nil
	}
	// The combined status lists the newest status of each context; the
	// statuses endpoint lists every one ever set, so a context that failed
	// and then passed would still look failed there. It is paged, and in
	// Gitea and Forgejo up to 17 its state is of the page asked for only, as
	// their source has it (read 2026-12-24, CLR-608).
	// shortcut: at most 10 pages, 500 checks.
	s := PullState{State: MergePending, Head: pr.Head.SHA, URL: pr.HTMLURL, Target: pr.Base.Ref, Unmergeable: pr.Mergeable != nil && !*pr.Mergeable}
	combined := "" // the failed combined state of a page
	for page := 1; page <= 10; page++ {
		var status struct {
			State    string `json:"state"`
			Statuses []struct {
				Status      string `json:"status"` // pending, success, error, failure or warning
				Context     string `json:"context"`
				Description string `json:"description"`
				TargetURL   string `json:"target_url"`
			} `json:"statuses"`
		}
		u := f.repo + "/commits/" + url.PathEscape(pr.Head.SHA) + "/status?limit=" + strconv.Itoa(forgejoPageSize) + "&page=" + strconv.Itoa(page)
		if err := f.do(ctx, http.MethodGet, u, nil, &status); err != nil {
			return PullState{}, err
		}
		if status.State == "failure" || status.State == "error" {
			combined = status.State
		}
		for _, st := range status.Statuses {
			switch st.Status {
			case "pending":
				s.Running = true
			case "failure", "error":
				s.Failed = append(s.Failed, Check{Name: st.Context, Description: st.Description, URL: st.TargetURL, head: pr.Head.SHA})
			}
		}
		if len(status.Statuses) < forgejoPageSize {
			break
		}
	}
	if len(s.Failed) > 0 || combined != "" {
		s.State = MergeFailed
	}
	if s.State == MergeFailed && len(s.Failed) == 0 { // never failed with nothing to say (CLR-244)
		s.Failed = []Check{{Name: "combined status", Description: "The head's combined commit status is " + combined + " without a failed status.", head: pr.Head.SHA,
			DescriptionCode: text.Coded{Code: "combined_status", Values: text.Values{"state": combined}}}}
	}
	return s, nil
}

// forgejoJob is the part of a Forgejo Actions job the runner reads.
type forgejoJob struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
}

func (f *Forgejo) CompareURL(start, branch string) string {
	return f.web + "/compare/" + start + "..." + branch
}

// CheckLog reads the log of the Forgejo Actions job a failed status links
// to: among the head's runs, the one whose page starts the status's target
// URL, <run page>/jobs/<n>; of its jobs, the one with that page, else the
// n-th. Another CI's status links no run. An instance without the Actions
// API answers 404, as Forgejo 15.0.11 does for the jobs.
//
// A real Forgejo 15.0.11 links a status to a path without its host,
// /<owner>/<repo>/actions/runs/919/jobs/0 (CLR-343), so both the link and
// a run's page are taken on the repository's host. The rest was checked
// against the API description of codeberg.org (Forgejo 17.0.0 development
// build) on 2026-11-19, not a run: whether a job's html_url is the status's
// target URL is not known, so the n-th job is the fallback.
func (f *Forgejo) CheckLog(ctx context.Context, c Check) (string, error) {
	if c.head == "" || c.URL == "" {
		return "", &NoLog{"the status links no page"}
	}
	var runs struct {
		Runs []struct {
			ID      int64  `json:"id"`
			HTMLURL string `json:"html_url"`
		} `json:"workflow_runs"`
	}
	if err := f.do(ctx, http.MethodGet, f.repo+"/actions/runs?head_sha="+url.QueryEscape(c.head), nil, &runs); err != nil {
		return "", err
	}
	target := f.page(c.URL)
	for _, run := range runs.Runs {
		n, ok := strings.CutPrefix(target, f.page(run.HTMLURL)+"/jobs/")
		index, err := strconv.Atoi(n)
		if run.HTMLURL == "" || !ok || err != nil || index < 0 {
			continue
		}
		var jobs []forgejoJob // a bare list, unlike the runs
		if err := f.do(ctx, http.MethodGet, f.repo+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/jobs", nil, &jobs); err != nil {
			return "", err
		}
		i := slices.IndexFunc(jobs, func(j forgejoJob) bool { return f.page(j.HTMLURL) == target })
		if i < 0 && index < len(jobs) {
			i = index
		}
		if i < 0 {
			return "", &NoLog{fmt.Sprintf("run %s has %d jobs, none at %s", run.HTMLURL, len(jobs), target)}
		}
		log, err := logTail(ctx, f.HTTP, "Forgejo", f.repo+"/actions/jobs/"+strconv.FormatInt(jobs[i].ID, 10)+"/logs", f.auth())
		if err == nil && strings.TrimSpace(log) == "" {
			return "", &NoLog{fmt.Sprintf("job %d of run %s has an empty log", jobs[i].ID, run.HTMLURL)}
		}
		return log, err
	}
	first := ""
	if len(runs.Runs) > 0 {
		first = " (the first at " + runs.Runs[0].HTMLURL + ")"
	}
	return "", &NoLog{fmt.Sprintf("none of the %d runs of head %s%s has a page that the status's link %s starts with, followed by /jobs/<n>", len(runs.Runs), c.head, first, c.URL)}
}

// page is the web page u names, a full URL or a path on the repository's
// host, without a trailing slash; u itself when it is no URL.
func (f *Forgejo) page(u string) string {
	base, _ := url.Parse(f.repo) // NewForgejo built it
	ref, err := url.Parse(u)
	if err != nil {
		return u
	}
	return strings.TrimSuffix(base.ResolveReference(ref).String(), "/")
}

// forgejoPageSize is the page size used when listing pull requests and
// checks, Forgejo's default maximum, and forgejoPages the most pages find
// reads.
const (
	forgejoPageSize = 50
	forgejoPages    = 3
)

// find is the pull request of branch into base in the list query names, else
// its first one, or with newest the one with the highest number, whatever
// its target, on all the pages it may read,
// matched by head.label, which survives branch deletion (decision
// 2026-11-07-publish-resilience), or the zero pull request (empty Head.Label).
// Forgejo's and Gitea's GET pulls/{base}/{head} returns any one of the pull
// requests of a branch, not the newest, and only Forgejo filters the list
// by head, so the list it is.
//
// shortcut: the forgejoPages pages of the most recently updated pull
// requests only, as this runs per Review issue every review_after; a pull
// request of the branch updated before 150 others is not found. Use the
// list's head filter once Gitea has one.
func (f *Forgejo) find(ctx context.Context, query, branch, base string, newest bool) (forgejoPull, error) {
	var found forgejoPull
	for page := 1; page <= forgejoPages; page++ {
		u := f.repo + "/pulls" + query + "&page=" + strconv.Itoa(page)
		var prs []forgejoPull
		if err := f.do(ctx, http.MethodGet, u, nil, &prs); err != nil {
			return forgejoPull{}, err
		}
		for _, pr := range prs {
			if pr.Head.Label != branch {
				continue
			}
			if !newest && pr.Base.Ref == base {
				return pr, nil
			}
			if found.Head.Label == "" || newest && pr.Number > found.Number {
				found = pr
			}
		}
		if len(prs) < forgejoPageSize {
			break
		}
	}
	return found, nil
}

// do sends one API request with in as its JSON body, when not nil, and
// decodes a 2xx answer into out, when not nil.
func (f *Forgejo) do(ctx context.Context, method, u string, in, out any) error {
	h := f.auth()
	h["Accept"] = "application/json"
	return do(ctx, f.HTTP, "Forgejo", method, u, h, githubMessage, in, out) // same error shape as GitHub: {"message": "..."}
}

// auth is the header that authenticates a request.
func (f *Forgejo) auth() map[string]string {
	return map[string]string{"Authorization": "token " + f.token}
}
