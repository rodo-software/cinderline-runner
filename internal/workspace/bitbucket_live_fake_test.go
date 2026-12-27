package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/loopback"
)

// The live check's own logic, against a Bitbucket on this machine: its API
// served under the real name, and a bare repository in place of its git. The
// tests have names that -run TestBitbucketLive leaves out.

const (
	liveRepository = "https://bitbucket.org/ws/repo"
	liveToken      = "live-check-secret-token"
)

// fakeBitbucket is that Bitbucket, with one pull request at most.
type fakeBitbucket struct {
	bare   string            // its repository
	refuse map[string]string // by "METHOD /path" below the repository: the message of a 403
	pull   map[string]any    // the pull request; nil: none was opened
	writes int               // requests other than GET
	seen   map[string]bool   // commits whose build was asked for before
}

func (f *fakeBitbucket) git(args ...string) string {
	out, _ := exec.Command("git", append([]string{"-C", f.bare}, args...)...).Output()
	return strings.TrimSpace(string(out))
}

func (f *fakeBitbucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/2.0/repositories/ws/repo")
	call := r.Method + " " + path
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status int, message string) {
		answer(status, map[string]any{"error": map[string]string{"message": message}})
	}
	if r.Header.Get("Authorization") != "Bearer "+liveToken {
		refuse(http.StatusUnauthorized, "no token")
		return
	}
	if r.Method != http.MethodGet {
		f.writes++
	}
	if m, ok := f.refuse[call]; ok && r.Method == http.MethodGet {
		refuse(http.StatusForbidden, m)
		return
	}
	var in map[string]any
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	if call == "POST /pullrequests" && f.pull == nil {
		f.pull = map[string]any{"id": 7, "state": "OPEN", "title": in["title"], "description": in["description"], "source": in["source"], "destination": in["destination"],
			"links": map[string]any{"html": map[string]string{"href": liveRepository + "/pull-requests/7"}}}
	} else if call == "POST /pullrequests" {
		refuse(http.StatusBadRequest, "only one pull request")
		return
	}
	if m, ok := f.refuse[call]; ok { // after it opened one: an answer that says nothing of it
		refuse(http.StatusForbidden, m)
		return
	}
	if f.pull != nil {
		source := f.pull["source"].(map[string]any)
		branch := source["branch"].(map[string]any)["name"].(string)
		source["commit"] = map[string]string{"hash": fmt.Sprintf("%.12s", f.git("rev-parse", "refs/heads/"+branch))}
	}
	hash, isStatuses := strings.CutPrefix(strings.TrimSuffix(path, "/statuses"), "/commit/")
	switch {
	case call == "GET ":
		answer(200, map[string]any{"mainbranch": map[string]string{"name": "main"}})
	case call == "GET /pullrequests":
		values := []any{}
		if f.pull != nil && slices.Contains(r.URL.Query()["state"], f.pull["state"].(string)) {
			values = append(values, f.pull)
		}
		answer(200, map[string]any{"values": values})
	case call == "PUT /pullrequests/7":
		f.pull["title"], f.pull["description"] = in["title"], in["description"]
		answer(200, f.pull)
	case call == "POST /pullrequests/7/decline":
		f.pull["state"] = "DECLINED"
		answer(200, f.pull)
	case call == "POST /pullrequests", call == "GET /pullrequests/7":
		answer(200, f.pull)
	case isStatuses:
		state := "INPROGRESS"
		if f.seen[hash] {
			if state = "SUCCESSFUL"; f.git("ls-tree", "--name-only", hash, "FAIL_CI") != "" {
				state = "FAILED"
			}
		}
		f.seen[hash] = true
		answer(200, map[string]any{"values": []any{map[string]string{"state": state, "name": "Pipeline #12", "url": liveRepository + "/pipelines/results/12"}}})
	case call == "GET /pipelines/12":
		answer(200, map[string]string{"uuid": "{p}"})
	case call == "GET /pipelines/{p}/steps":
		answer(200, map[string]any{"values": []any{map[string]any{"uuid": "{s}", "state": map[string]any{"result": map[string]string{"name": "FAILED"}}}}})
	case call == "GET /pipelines/{p}/steps/{s}/log":
		_, _ = io.WriteString(w, "live check log line\n+ test ! -f FAIL_CI\n")
	default:
		refuse(http.StatusNotFound, "the fake has no "+call)
	}
}

// liveCheck runs the live check on f, whose main has the Pipelines file.
// git changes a git command's result, nil for none.
func liveCheck(ctx context.Context, t *testing.T, f *fakeBitbucket, pipelines string, git func(env, argv []string) error) (ok bool, out string) {
	t.Helper()
	x := hostHelper(t) // skips without git
	dir := t.TempDir()
	f.bare, f.seen = filepath.Join(dir, "bare.git"), map[string]bool{}
	sh(t, dir, `git init --quiet -b main src && cd src && printf '%s\n' "$1" > bitbucket-pipelines.yml && git add . && git commit --quiet -m c && cd .. && git clone --quiet --bare src bare.git`, pipelines)

	srv := loopback.Serve(t, "api.bitbucket.org", f)
	loopback.Route(t, "api.bitbucket.org:443", srv)
	var b bytes.Buffer
	c := &bitbucketLive{out: &b, repository: liveRepository, token: liveToken, api: loopback.Transport(), poll: time.Millisecond,
		exec: func(ctx context.Context, env []string, argv ...string) (string, error) {
			if git != nil {
				if err := git(env, argv); err != nil {
					return "", err
				}
			}
			argv = slices.Clone(argv)
			for i, a := range argv {
				if a == liveRepository {
					argv[i] = f.bare
				}
			}
			return x(ctx, env, argv...)
		}}
	ok = c.run(ctx)
	out = b.String()
	if strings.Contains(out, liveToken) {
		t.Errorf("the token is printed:\n%s", out)
	}
	if heads := f.git("for-each-ref", "--format=%(refname:short)", "refs/heads"); heads != "main" {
		t.Errorf("branches left: %q, want only main", heads)
	}
	if f.pull != nil && f.pull["state"] != "DECLINED" {
		t.Errorf("the pull request is left %v", f.pull["state"])
	}
	return ok, out
}

// wantLines checks the result of each step of out, in order.
func wantLines(t *testing.T, out string, want ...string) {
	t.Helper()
	var got []string
	for line := range strings.Lines(out) {
		result, _, _ := strings.Cut(line, ": ")
		got = append(got, result)
	}
	if !slices.Equal(got, want) {
		t.Errorf("lines:\n%s\nwant:\n%s\noutput:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), out)
	}
}

const pipelinesFile = liveMarker + "\nimage: alpine:3"

func TestLiveCheckPasses(t *testing.T) {
	f := &fakeBitbucket{}
	ok, out := liveCheck(context.Background(), t, f, pipelinesFile, nil)
	if !ok {
		t.Error("the check failed")
	}
	wantLines(t, out,
		"PASS  repository and token",
		"PASS  the default branch",
		"PASS  clone and fetch",
		"PASS  the repository is there for this check",
		"PASS  push a branch and fetch it",
		"PASS  the compare page",
		"PASS  open a pull request",
		"PASS  open it again",
		"PASS  find the open pull request",
		"PASS  change its description, not its title",
		"PASS  a head whose build passes",
		"PASS  push a commit that fails its build",
		"PASS  a head whose build fails",
		"PASS  the end of the failed build's log",
		"PASS  the state of a declined pull request",
		"PASS  no pull request is left open",
		"PASS  the branch is deleted",
	)
	for _, want := range []string{`the failed check is "Pipeline #12"`, "+ test ! -f FAIL_CI", liveRepository + "/branches/compare/live-check%2F"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestLiveCheckStopsWithoutTheMarker(t *testing.T) {
	for name, file := range map[string]string{"another file": "image: alpine:3", "only part of a line": "x " + liveMarker} {
		t.Run(name, func(t *testing.T) {
			f := &fakeBitbucket{}
			pushes := 0
			ok, out := liveCheck(context.Background(), t, f, file, func(_, argv []string) error {
				if slices.Contains(argv, "push") {
					pushes++
				}
				return nil
			})
			if ok || f.writes != 0 || pushes != 0 {
				t.Errorf("ok %v after %d writes and %d pushes, want a failure before any", ok, f.writes, pushes)
			}
			wantLines(t, out, "PASS  repository and token", "PASS  the default branch", "PASS  clone and fetch", "FAIL  the repository is there for this check")
		})
	}
}

// A refused call fails its step only, with Bitbucket's answer, here one that
// repeats the token; the steps after it run and the check cleans up.
func TestLiveCheckGoesOnAfterAFail(t *testing.T) {
	f := &fakeBitbucket{refuse: map[string]string{
		"PUT /pullrequests/7": "no write for Bearer " + liveToken,
		"GET /pipelines/12":   "no pipelines scope",
	}}
	ok, out := liveCheck(context.Background(), t, f, pipelinesFile, nil)
	if ok {
		t.Error("the check passed")
	}
	wantLines(t, out,
		"PASS  repository and token",
		"PASS  the default branch",
		"PASS  clone and fetch",
		"PASS  the repository is there for this check",
		"PASS  push a branch and fetch it",
		"PASS  the compare page",
		"PASS  open a pull request",
		"PASS  open it again",
		"PASS  find the open pull request",
		"FAIL  change its description, not its title",
		"PASS  a head whose build passes",
		"PASS  push a commit that fails its build",
		"PASS  a head whose build fails",
		"FAIL  the end of the failed build's log",
		"PASS  the state of a declined pull request",
		"PASS  no pull request is left open",
		"PASS  the branch is deleted",
	)
	for _, want := range []string{"403 Forbidden", "no write for Bearer [redacted git token]", "no pipelines scope"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// Bitbucket opened the pull request but its answer says otherwise: what needs
// it is skipped, and the clean-up finds and declines it.
func TestLiveCheckCleansUpAnUnknownPullRequest(t *testing.T) {
	f := &fakeBitbucket{refuse: map[string]string{"POST /pullrequests": "try later"}}
	ok, out := liveCheck(context.Background(), t, f, pipelinesFile, nil)
	if ok || f.pull == nil {
		t.Errorf("ok %v with the pull request %v, want a failure after one was opened", ok, f.pull)
	}
	for _, want := range []string{"FAIL  open a pull request: ", "SKIP  a head whose build passes: ", "PASS  push a commit that fails its build: ", "PASS  no pull request is left open: "} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A git failure that shows the token is redacted too.
func TestLiveCheckRedactsGit(t *testing.T) {
	ok, out := liveCheck(context.Background(), t, &fakeBitbucket{}, pipelinesFile, func(env, argv []string) error {
		if slices.Contains(argv, "push") {
			return &CommandError{Argv: argv, Err: fmt.Errorf("exit status 128"), Output: "fatal: refused " + strings.Join(env, " ")}
		}
		return nil
	})
	if ok || !strings.Contains(out, "FAIL  push a branch and fetch it: git: exit status 128: fatal: refused GIT_TOKEN=[redacted git token]") {
		t.Errorf("ok %v, output:\n%s", ok, out)
	}
}

// The time runs out during a build: the clean-up still has time of its own.
func TestLiveCheckCleansUpWhenTheTimeIsUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pushes := 0
	f := &fakeBitbucket{}
	ok, out := liveCheck(ctx, t, f, pipelinesFile, func(_, argv []string) error {
		if slices.Contains(argv, "push") {
			if pushes++; pushes == 2 { // the failing commit's
				cancel()
			}
		}
		return nil
	})
	if ok || f.pull == nil || !strings.Contains(out, "FAIL  push a commit that fails its build: ") || !strings.Contains(out, "PASS  the branch is deleted: ") {
		t.Errorf("ok %v with the pull request %v, output:\n%s", ok, f.pull, out)
	}
}
