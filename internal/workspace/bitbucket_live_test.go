package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	forges "github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// TestBitbucketLive runs every call the runner makes to Bitbucket against a
// real repository, by hand only (decision 2026-12-27-bitbucket-live-check).
// It is here and not in internal/forge for the runner's own askpass script.
func TestBitbucketLive(t *testing.T) {
	repository, token := os.Getenv("BITBUCKET_TEST_REPOSITORY"), os.Getenv("BITBUCKET_TEST_TOKEN")
	if repository == "" || token == "" {
		t.Skip("set BITBUCKET_TEST_REPOSITORY (the https URL of a test repository) and BITBUCKET_TEST_TOKEN to run the live check")
	}
	ctx := context.Background()
	if end, ok := t.Deadline(); ok { // go test's -timeout kills without cleaning up, so the steps end before it
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end.Add(-2*time.Minute))
		defer cancel()
	}
	if !(&bitbucketLive{out: os.Stdout, repository: repository, token: token, exec: hostHelper(t), api: http.DefaultTransport, poll: 10 * time.Second}).run(ctx) {
		t.Error("the live check failed: see its FAIL lines")
	}
}

// liveMarker is the line of bitbucket-pipelines.yml that says a repository is
// there for this check.
const liveMarker = "# cinderline live check"

// bitbucketLive is one live check.
type bitbucketLive struct {
	out               io.Writer
	repository, token string
	exec              Exec
	api               http.RoundTripper
	poll              time.Duration // between two looks at a build

	answer string // Bitbucket's last answer in this step, "" when it was not asked
	failed bool
}

// RoundTrip keeps the answer for a FAIL line: the forge's errors name only
// the message of a refusal, and nothing of a 200 with unexpected content.
func (c *bitbucketLive) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.api.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	// Without the query: a log's is a signature of the storage it is on.
	c.answer = fmt.Sprintf("%s %s%s: %s %s", r.Method, r.URL.Host, r.URL.Path, resp.Status, body)
	return resp, nil
}

// line prints one line, the only way anything of the check is printed.
func (c *bitbucketLive) line(result, step, text string) {
	s := []rune(strings.Join(strings.Fields(redact.String(text)), " ")) // redacted before the cut (CLR-578)
	if len(s) > 4000 {
		s = append(s[:4000], '…')
	}
	fmt.Fprintf(c.out, "%s  %s: %s\n", result, step, string(s))
}

// step runs one step and prints its line; without what it needs from an
// earlier step it is skipped.
func (c *bitbucketLive) step(name string, needs bool, f func() (string, error)) bool {
	if !needs {
		c.line("SKIP", name, "it needs an earlier step that failed")
		return false
	}
	c.answer = ""
	got, err := f()
	if err == nil {
		c.line("PASS", name, got)
		return true
	}
	c.failed = true
	why := err.Error()
	if ce := (*CommandError)(nil); errors.As(err, &ce) { // its argv holds the whole askpass script
		why = strings.Replace(why, ce.Error(), fmt.Sprintf("git: %v: %s", ce.Err, ce.Output), 1)
	}
	if c.answer != "" {
		why += " | Bitbucket's last answer: " + c.answer
	}
	c.line("FAIL", name, why)
	return false
}

// run runs the steps and says whether all passed.
func (c *bitbucketLive) run(ctx context.Context) (ok bool) {
	redact.Add("git token", c.token)
	var fg *forges.Bitbucket
	if !c.step("repository and token", true, func() (_ string, err error) {
		if len(c.token) < redact.MinLen {
			return "", errors.New("BITBUCKET_TEST_TOKEN is too short to be a token")
		}
		fg, err = forges.NewBitbucket(c.repository, c.token)
		return c.repository, err
	}) {
		return false
	}
	fg.HTTP.Transport = c

	d := &Docker{Project: "LIVE", Repository: c.repository, Token: c.token, Exec: c.exec, Logger: slog.New(slog.DiscardHandler)}
	git := func(token bool, args ...string) (string, error) {
		out, err := d.helperOutput(ctx, d.labels(""), token, "", append([]string{"-C", RepoPath}, args...)...)
		return strings.TrimSpace(out), err
	}

	var base, start string // the default branch and its commit
	okBase := c.step("the default branch", true, func() (_ string, err error) {
		if base, err = fg.DefaultBranch(ctx); err == nil && base == "" {
			err = errors.New("no default branch in the answer")
		}
		return base, err
	})
	okFetch := c.step("clone and fetch", true, func() (string, error) { return "all branches", d.Fetch(ctx) })
	if !c.step("the repository is there for this check", okBase && okFetch, func() (_ string, err error) {
		if start, err = git(false, "rev-parse", "--verify", "refs/heads/"+base+"^{commit}"); err != nil {
			return "", err
		}
		file, err := git(false, "show", start+":bitbucket-pipelines.yml")
		if err != nil {
			return "", fmt.Errorf("nothing was written: cannot read bitbucket-pipelines.yml on %s: %w", base, err)
		}
		if !slices.ContainsFunc(strings.Split(file, "\n"), func(l string) bool { return strings.TrimSpace(l) == liveMarker }) {
			return "", fmt.Errorf("nothing was written: bitbucket-pipelines.yml on %s has no line %q; use a repository made for this check", base, liveMarker)
		}
		return "it has the marker line", nil
	}) {
		return false
	}

	// With a slash, as the runner's own branches have.
	branch := "live-check/" + time.Now().UTC().Format("20060102-150405")
	opened := map[int]bool{} // by number: whether the pull request is still open
	defer func() {
		c.cleanUp(ctx, d, fg, branch, base, opened)
		ok = !c.failed
	}()

	// push pushes a commit on parent that adds an empty file, and fetches it back.
	push := func(parent, file string) (commit string, err error) {
		if _, err = git(false, "read-tree", parent); err != nil {
			return "", err
		}
		blob, err := git(false, "hash-object", "-t", "blob", "-w", "/dev/null")
		if err != nil {
			return "", err
		}
		if _, err = git(false, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+file); err != nil {
			return "", err
		}
		tree, err := git(false, "write-tree")
		if err != nil {
			return "", err
		}
		if commit, err = git(false, "-c", "user.name="+runnerName, "-c", "user.email="+Email, "commit-tree", "-p", parent, "-m", "Live check: add "+file, tree); err != nil {
			return "", err
		}
		if _, err = git(true, "push", "--quiet", c.repository, commit+":refs/heads/"+branch); err != nil {
			return "", err
		}
		if err = d.Fetch(ctx); err != nil {
			return "", err
		}
		if got, err := git(false, "rev-parse", "--verify", "refs/heads/"+branch); err != nil || got != commit {
			return "", fmt.Errorf("pushed %s, but fetched %q: %v", commit, got, err)
		}
		return commit, nil
	}
	// build waits, as the runner does, until the build of head has ended.
	build := func(head string) (forges.PullState, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		for {
			s, err := fg.MergeState(ctx, branch, base, false)
			// MergeState cannot tell a passed build from one that has not
			// started, so the statuses it read last say that one passed.
			if err != nil || s.Head != "" && strings.HasPrefix(head, s.Head) && !s.Running &&
				(s.State == forges.MergeFailed || strings.Contains(c.answer, `"SUCCESSFUL"`)) {
				return s, err
			}
			if forges.Sleep(ctx, c.poll) != nil {
				return s, fmt.Errorf("no build of %s ended in time; the last state read: %+v", head, s)
			}
		}
	}

	var passing string
	pushed := c.step("push a branch and fetch it", true, func() (_ string, err error) {
		passing, err = push(start, "LIVE_CHECK")
		return branch + " at " + passing, err
	})
	// The second address is for after the check, when the branch is deleted.
	c.step("the compare page", pushed, func() (string, error) {
		return "open it to check: " + fg.CompareURL(start, branch) + " while the check runs, " + fg.CompareURL(start, passing) + " after it", nil
	})

	const title, body = "Live check of the runner", "The second description"
	in := forges.PullRequestInput{Branch: branch, Base: base, Title: title, Body: "The first description"}
	var pr forges.PullRequest
	c.step("open a pull request", pushed, func() (_ string, err error) {
		if pr, err = fg.OpenPullRequest(ctx, in); err != nil {
			return "", err
		}
		if pr.Number == 0 || pr.URL == "" || pr.Target != base || pr.AlreadyOpen {
			err = fmt.Errorf("read %+v, want a new one into %s with a number and a URL", pr, base)
		}
		if pr.Number != 0 {
			opened[pr.Number] = true
		}
		return pr.URL, err
	})
	open := pr.Number != 0 // also when the step failed on what else it read
	c.step("open it again", open, func() (string, error) {
		again, err := fg.OpenPullRequest(ctx, in)
		if err != nil {
			return "", err
		}
		opened[again.Number] = true
		if again.Number != pr.Number || !again.AlreadyOpen {
			return "", fmt.Errorf("read %+v, want #%d as already open", again, pr.Number)
		}
		return fmt.Sprintf("#%d is already open", again.Number), nil
	})
	c.step("find the open pull request", open, func() (string, error) {
		found, ok, err := fg.FindPullRequest(ctx, branch, base)
		if err == nil && (!ok || found.Number != pr.Number) {
			err = fmt.Errorf("found %v %+v, want #%d", ok, found, pr.Number)
		}
		return fmt.Sprintf("#%d", found.Number), err
	})
	c.step("change its description, not its title", open, func() (string, error) {
		if err := fg.SetBody(ctx, pr, body); err != nil {
			return "", err
		}
		var got struct{ Title, Description string }
		err := c.ask(ctx, fg.HTTP, http.MethodGet, fmt.Sprintf("/pullrequests/%d", pr.Number), &got)
		if err == nil && (got.Title != title || got.Description != body) {
			err = fmt.Errorf("read back %+v, want the title %q and the description %q", got, title, body)
		}
		return "both read back", err
	})

	c.step("a head whose build passes", open, func() (string, error) {
		s, err := build(passing)
		if err == nil && s.State != forges.MergePending {
			err = fmt.Errorf("the state is %q with the failed checks %+v, want it pending", s.State, s.Failed)
		}
		return "a build passed, none runs or failed", err
	})
	var failing string
	pushedFailing := c.step("push a commit that fails its build", pushed, func() (_ string, err error) {
		failing, err = push(passing, "FAIL_CI")
		return failing, err
	})
	var check forges.Check
	failed := c.step("a head whose build fails", open && pushedFailing, func() (string, error) {
		s, err := build(failing)
		if err != nil {
			return "", err
		}
		if s.State != forges.MergeFailed || s.Failed[0].Name == "" {
			return "", fmt.Errorf("read %+v, want a failed check with a name", s)
		}
		check = s.Failed[0]
		return fmt.Sprintf("the failed check is %q", check.Name), nil
	})
	c.step("the end of the failed build's log", failed, func() (string, error) {
		log, code, err := forges.Log(ctx, fg, check)
		if err == nil && (code.Code != "" || !strings.Contains(log, "live check log line")) {
			err = fmt.Errorf("the log lacks the line the build prints: %q", tail(log, 1000))
		}
		return fmt.Sprintf("%q", tail(log, 300)), err
	})
	c.step("the state of a declined pull request", open, func() (string, error) {
		if err := c.decline(ctx, fg.HTTP, pr.Number, opened); err != nil {
			return "", err
		}
		s, err := fg.MergeState(ctx, branch, base, false)
		if err == nil && s.State != forges.MergeClosed {
			err = fmt.Errorf("the state is %q, want %q", s.State, forges.MergeClosed)
		}
		return string(s.State), err
	})
	return !c.failed
}

// cleanUp declines the check's pull requests and deletes its branch.
func (c *bitbucketLive) cleanUp(ctx context.Context, d *Docker, fg *forges.Bitbucket, branch, base string, opened map[int]bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	c.step("no pull request is left open", true, func() (_ string, err error) {
		if len(opened) == 0 { // one may be open whose answer got lost
			pr, found, err := fg.FindPullRequest(ctx, branch, base)
			if err != nil {
				return "", err
			}
			opened[pr.Number] = found
		}
		for _, n := range slices.Sorted(maps.Keys(opened)) {
			if opened[n] {
				err = errors.Join(err, c.decline(ctx, fg.HTTP, n, opened))
			}
		}
		return "all are declined", err
	})
	c.step("the branch is deleted", true, func() (string, error) {
		heads, err := d.heads(ctx)
		if err == nil && slices.Contains(heads, branch) {
			err = d.helper(ctx, d.labels(""), true, "", "-C", RepoPath, "push", "--quiet", c.repository, ":refs/heads/"+branch)
		}
		if err != nil {
			return "", fmt.Errorf("delete %s yourself if it is there: %w", branch, err)
		}
		return branch, nil
	})
}

func (c *bitbucketLive) decline(ctx context.Context, hc *http.Client, number int, opened map[int]bool) error {
	err := c.ask(ctx, hc, http.MethodPost, fmt.Sprintf("/pullrequests/%d/decline", number), nil)
	if err != nil {
		return fmt.Errorf("decline #%d yourself if it is open: %w", number, err)
	}
	opened[number] = false
	return nil
}

// ask sends a request the runner itself never makes to the repository's API.
func (c *bitbucketLive) ask(ctx context.Context, hc *http.Client, method, path string, out any) error {
	u, err := url.Parse(c.repository)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.bitbucket.org/2.0/repositories/"+strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s %s answered %s", method, path, resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
