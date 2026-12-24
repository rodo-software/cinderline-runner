// Package forge defines Forge, the git host of a project's repository
// (pull requests and merges), its implementations GitHub (GitHub and
// GitHub Enterprise), GitLab (gitlab.com and self-managed) and Forgejo
// (Forgejo and Gitea), Bitbucket (Bitbucket Cloud), and Fake, its in-memory
// stand-in for tests.
package forge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// Forge talks to the host of one repository.
type Forge interface {
	DefaultBranch(ctx context.Context) (string, error)
	// OpenPullRequest opens a pull request for in.Branch, or returns the open
	// one FindPullRequest finds for it, unchanged and with AlreadyOpen.
	OpenPullRequest(ctx context.Context, in PullRequestInput) (PullRequest, error)
	// SetBody replaces the body of the open pull request pr and nothing else.
	SetBody(ctx context.Context, pr PullRequest, body string) error
	// FindPullRequest returns the open pull request of branch; found is
	// false when none is open, so a pull request a person closed is not
	// opened again. A branch can have one open per target: the one into base
	// goes first (decision 2026-12-24-pull-request-with-another-target).
	FindPullRequest(ctx context.Context, branch, base string) (pr PullRequest, found bool, err error)
	// RequestMerge asks the forge to merge pr once its checks pass, or merges
	// it now when it can. ErrNoAutoMerge: the forge merges nothing by itself.
	// now is true only when the runner, after ErrNoAutoMerge, saw the checks
	// of pr.Head pass: only then may GitHub merge at once, and only that
	// commit (decision 2026-12-04-github-merge-right-after-push); other
	// forges ignore it.
	RequestMerge(ctx context.Context, pr PullRequest, now bool) error
	// CancelMerge cancels the merge scheduled on the open pull request pr
	// and nothing else: pr stays open. Nothing scheduled is success.
	CancelMerge(ctx context.Context, pr PullRequest) error
	// MergeState is where the newest pull request of branch stands, in any
	// state, but an open one into base goes first; State "" when the branch
	// has none. By branch: the runner keeps no pull request numbers (0091).
	// merge is true only for a merge check: then GitHub also reads an open
	// pull request's merge answer, one more request the upkeep does not pay
	// (decision 2026-12-20-merge-check-findings); the other forges have it
	// already and ignore it.
	MergeState(ctx context.Context, branch, base string, merge bool) (PullState, error)
	// CheckLog is the end of the log of a check MergeState named, at most
	// logBytes; "" and no error, or a *NoLog saying why, when the forge has
	// no log of it the runner can read. The runner reads it through Log.
	CheckLog(ctx context.Context, c Check) (string, error)
	// CompareURL is the forge's web page that compares the commit start
	// with branch, for people (app decision 2026-12-13-agent-comparisons).
	// It asks the forge nothing.
	CompareURL(start, branch string) string
}

// ErrNoAutoMerge is RequestMerge's answer when the forge will not merge the
// pull request by itself: GitHub on a base branch without protection, and
// GitHub that could merge it now when not asked now, as its checks may not
// have started. It is no refusal: the runner waits for the checks and asks
// again, now (decisions 2026-12-04-github-merge-without-protection,
// 2026-12-04-github-merge-right-after-push).
var ErrNoAutoMerge = errors.New("the forge does not merge the pull request by itself: the runner waits for its checks")

// PullRequestInput is what a new pull request is opened with.
type PullRequestInput struct {
	Branch string
	Base   string
	Title  string
	Body   string
}

// PullRequest identifies a pull request on the forge.
type PullRequest struct {
	Number int
	URL    string
	Target string // the branch it merges into; "" when the forge names none
	// AlreadyOpen: OpenPullRequest found it instead of opening it, so it does
	// not have the body it was given. FindPullRequest leaves it false.
	AlreadyOpen bool
	// Head is the commit whose checks the runner saw pass, set only for a
	// RequestMerge with now; no forge fills it.
	Head string
}

// MergeState is where a pull request stands.
type MergeState string

const (
	MergePending MergeState = "pending" // open, without failed checks
	MergeMerged  MergeState = "merged"
	MergeClosed  MergeState = "closed" // closed without merging
	MergeFailed  MergeState = "failed" // open, with failed checks on its head
)

// PullState is where the newest pull request of a branch stands.
type PullState struct {
	State MergeState
	Head  string // its head commit; Bitbucket names it by a short hash
	URL   string // the pull request's page
	// With MergePending or MergeFailed: the branch it merges into; "" when
	// the forge names none.
	Target string
	// With MergeFailed: Running says a check of the head has not finished,
	// and Failed are the head's failed checks, without their logs.
	Running bool
	Failed  []Check
	// With MergePending and no check running: the forge's words when it has
	// no merge of the open pull request scheduled; "" when one is scheduled
	// or the forge cannot tell (Forgejo, Bitbucket). UnscheduledCode is the
	// code and values of the reason the runner makes of it.
	Unscheduled     string
	UnscheduledCode text.Coded
	// With MergePending or MergeFailed, for a merge check only: what the
	// forge itself says about merging it (app decision
	// 2026-12-20-merge-check-notes). Conflict: it conflicts with its base;
	// Unmergeable: it cannot be merged as it is, for a reason the forge does
	// not name; MergeStatus: the forge's merge status in its own word when
	// it stands in the way, "" when it does not or is not computed yet.
	// GitHub fills them only with MergeState's merge; Bitbucket never.
	Conflict, Unmergeable bool
	MergeStatus           string
}

// Check is a CI check that failed on a pull request's head. Its texts are
// the forge's, untrusted.
type Check struct {
	Name, Description, URL string
	// DescriptionCode is the code and values of a Description the runner
	// wrote itself; none for the forge's own.
	DescriptionCode text.Coded

	job  string // the forge's ID of the job whose log CheckLog reads; "": none
	head string // the head commit, for Forgejo, which finds the job by it
	text string // the forge's own words on the failure beyond Description, which Log sends without a log; "": none
	// noLog is the code and values of Log's text without a log when text
	// is the runner's own words; none: text is the forge's.
	noLog text.Coded
}

// Log is what the runner sends as the log of the failed check c, never ""
// (CLR-244): the agent cannot reach the forge, so this is all it gets. It
// is the end of the check's CI log, read a second time when the first read
// fails; without one, the forge's own words on the failure (its text, else
// Description), after a line saying why there is no log. err is the read's
// failure, or the *NoLog saying why the forge has none, for the runner's
// own log. URLs are left in: the app client strips them from every text of
// a check. code is the code and values of the text without a log.
func Log(ctx context.Context, f Forge, c Check) (log string, code text.Coded, err error) {
	var none *NoLog
	log, err = f.CheckLog(ctx, c)
	if err != nil && !errors.As(err, &none) && ctx.Err() == nil {
		log, err = f.CheckLog(ctx, c)
	}
	if err == nil && strings.TrimSpace(log) != "" {
		return log, text.Coded{}, nil
	}
	words := cmp.Or(strings.TrimSpace(c.text), strings.TrimSpace(c.Description))
	why := "No log of this check can be read through the forge's API; its full log, if any, is with the CI that reported it."
	switch {
	case err != nil && !errors.As(err, &none) && words == "":
		why = "Reading this check's log failed: " + shortError(err)
		code = text.Coded{Code: "log_failed_failed_only", Values: text.Values{"error": shortError(err)}}
	case err != nil && !errors.As(err, &none):
		why = "Reading this check's log failed: " + shortError(err)
		code = text.Coded{Code: "log_failed", Values: text.Values{"error": shortError(err), "text": words}}
	case c.noLog.Code != "":
		code = c.noLog
	case words == "":
		code = text.Coded{Code: "no_log_failed_only"}
	default:
		code = text.Coded{Code: "no_log", Values: text.Values{"text": words}}
	}
	return why + "\n\n" + cmp.Or(words, "The forge says only that this check failed."), code, err
}

// NoLog is CheckLog's answer when the forge answered but has no log of the
// check, with why, so that a miss can be told from the runner's log
// (CLR-343). Log sends it as no log, not as a failed read.
type NoLog struct{ Why string }

func (e *NoLog) Error() string { return "the forge has no log of this check: " + e.Why }

// shortError is err without the request's URL when it is a forge's answer.
func shortError(err error) string {
	var e *apiError
	if errors.As(err, &e) {
		return fmt.Sprintf("%s answered %d: %s", e.forge, e.status, e.message)
	}
	return err.Error()
}

// Refusal is the forge's own words when it refused a request, for the reason
// the runner sends the app (CLR-245), with the forge, status and message as
// the reason's values; "" when the error is not a refusal the agent could
// act on.
func Refusal(err error) (string, text.Values) {
	var e *apiError
	if errors.As(err, &e) && e.status < 500 {
		return shortError(err), text.Values{"forge": e.forge, "status": e.status, "message": e.message}
	}
	return "", nil
}

// NotMergeable says whether err is the 405 with which Forgejo and Gitea
// refuse a merge only because the pull request is not in a mergeable state:
// it conflicts with its base, or its mergeability check still runs or
// failed (Forgejo's source, read 2026-12-22). No refusal of the merge as
// such, unlike their other 405s, which have other words (CLR-552).
func NotMergeable(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.forge == "Forgejo" && e.status == http.StatusMethodNotAllowed && strings.Contains(strings.ToLower(e.message), "try again later")
}

// Permanent says whether err is the forge's 401, 403 or 404, an answer that
// does not change between two tries seconds apart (CLR-366); a 403 that
// says a rate limit stands is not one of these: the answer changes after
// Retry-After or when the quota resets (CLR-466).
func Permanent(err error) bool {
	if rateLimited(err) {
		return false
	}
	s := status(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound
}

// rateLimited reports whether err is a 403 whose answer changes with time:
// it says the quota is spent (X-RateLimit-Remaining: 0, GitHub's primary
// rate limit) or names when to try again (Retry-After, its secondary rate
// limit) (CLR-466), or only its message says so: GitHub documents a
// secondary-limit 403 with neither header (CLR-511).
func rateLimited(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == http.StatusForbidden && (e.retryAfter != "" || strings.TrimSpace(e.rateRemaining) == "0" ||
		strings.Contains(strings.ToLower(e.message), "rate limit"))
}

// logBytes is how much of the end of a check's log CheckLog reads: enough
// for the 4,000 characters the app takes, in any UTF-8.
const logBytes = 16 << 10

// New returns the Forge of repository on a forge of kind, as a project names
// it; "" tells the kind from the repository's host, Forgejo for a host of
// its own.
func New(kind, repository, token string) (Forge, error) {
	kind, err := Kind(kind, repository)
	if err != nil {
		return nil, err
	}
	var f Forge
	switch kind {
	case "github":
		f, err = NewGitHub(repository, token)
	case "gitlab":
		f, err = NewGitLab(repository, token)
	case "forgejo":
		f, err = NewForgejo(repository, token)
	case "bitbucket":
		f, err = NewBitbucket(repository, token)
	default:
		return nil, fmt.Errorf("unsupported forge kind %q", kind)
	}
	if err != nil {
		return nil, err // not f: it holds a nil *GitHub, which is not == nil (CLR-510)
	}
	return f, nil
}

// Kind is kind, or when it is empty the forge told from the repository's
// host: github.com, gitlab.com and bitbucket.org are theirs, any other host
// is forgejo.
func Kind(kind, repository string) (string, error) {
	if kind != "" {
		return kind, nil
	}
	host, _, err := parseRepository(repository)
	if err != nil {
		return "", err
	}
	return cmp.Or(map[string]string{"github.com": "github", "gitlab.com": "gitlab", "bitbucket.org": "bitbucket"}[host], "forgejo"), nil
}

// readWaits are the waits between the tries of a forge read; a variable so tests need not wait.
var readWaits = []time.Duration{2 * time.Second, 8 * time.Second}

// send sends req. A GET that got no answer, a 5xx or a 429 is tried again
// after readWaits (CSR-181); any other request is sent once: Publish
// retries the writes itself.
func send(hc *http.Client, req *http.Request) (*http.Response, error) {
	for i := 0; ; i++ {
		resp, err := hc.Do(req)
		// An err with a status is a refused redirect (sameHost): an answer.
		retry := err != nil && status(err) == 0 || err == nil && (resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests)
		if !retry || req.Method != http.MethodGet || i == len(readWaits) || req.Context().Err() != nil {
			return resp, err
		}
		if resp != nil {
			resp.Body.Close()
		}
		if err := Sleep(req.Context(), readWaits[i]); err != nil {
			return nil, err
		}
	}
}

// Sleep waits d, or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// apiError is a non-2xx answer of a forge's API, or GitHub's GraphQL errors in a 200.
type apiError struct {
	forge, method, url string
	status             int
	message            string
	retryAfter         string // the answer's Retry-After header, "" when it has none
	rateRemaining      string // its X-RateLimit-Remaining header, "" when it has none
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s answered %s %s with %d: %s", e.forge, e.method, e.url, e.status, e.message)
}

// status is the HTTP status of err when it is a forge's non-2xx answer, else 0.
func status(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

// do sends one request to the API of the forge named forge, with header
// (its authentication and Accept) and in as its JSON body, when not nil,
// and decodes a 2xx answer into out, when not nil. message reads the
// message of an error answer.
func do(ctx context.Context, hc *http.Client, forge, method, u string, header map[string]string, message func([]byte) string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", name.Name+"-runner")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := send(hc, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &apiError{forge: forge, method: method, url: u, status: resp.StatusCode, message: message(data),
			retryAfter: resp.Header.Get("Retry-After"), rateRemaining: resp.Header.Get("X-RateLimit-Remaining")}
	}
	if out == nil {
		return nil // Forgejo's merge answers an empty 200
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s answered %s %s with %d and unreadable JSON: %w", forge, method, u, resp.StatusCode, err)
	}
	return nil
}

// logTail is the last logBytes of the plain-text log at u. It asks for
// only those with a Range request; a server that ignores it sends the whole
// log, which is read to its end and only its end kept. header is the
// forge's authentication, and its Accept when plain text is not right.
func logTail(ctx context.Context, hc *http.Client, forge, u string, header map[string]string) (string, error) {
	return logTailMessage(ctx, hc, forge, u, header, func(data []byte) string { return textStart(string(data)) })
}

// logTailMessage is logTail, reading the error answer's message with message.
func logTailMessage(ctx context.Context, hc *http.Client, forge, u string, header map[string]string, message func([]byte) string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/plain, */*")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", name.Name+"-runner")
	req.Header.Set("Range", fmt.Sprintf("bytes=-%d", logBytes))
	resp, err := send(hc, req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", &apiError{forge: forge, method: http.MethodGet, url: u, status: resp.StatusCode, message: message(data),
			retryAfter: resp.Header.Get("Retry-After"), rateRemaining: resp.Header.Get("X-RateLimit-Remaining")}
	}
	t := &tail{n: logBytes}
	if _, err := io.Copy(t, resp.Body); err != nil {
		return "", err
	}
	// The cut can split a character.
	return strings.ToValidUTF8(string(t.end()), ""), nil
}

// tail is a writer that keeps the last n bytes written to it.
type tail struct {
	b []byte
	n int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2*t.n {
		t.b = append(t.b[:0], t.b[len(t.b)-t.n:]...)
	}
	return len(p), nil
}

func (t *tail) end() []byte { return t.b[max(0, len(t.b)-t.n):] }

// textStart is the start of an error answer's text, for when it names no message.
func textStart(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// parseRepository splits a repository URL, https://host/path with or
// without .git, into its lower-case host, with a port other than 443, and
// its path without slashes around it.
func parseRepository(repository string) (host, path string, err error) {
	u, err := url.Parse(repository)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("repository URL %q is not https://host/owner/repository without a user name", repository)
	}
	host = strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != "443" {
		host += ":" + p
	}
	return host, strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), nil
}
