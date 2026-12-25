package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/redact"
)

const token = "s3cret-token"

// execCall is one recorded call through the Exec seam.
type execCall struct {
	Env  []string
	Argv []string
}

// recorder returns a Docker whose Exec records every call and answers with
// the errors in fail, by argv index of the call (nil when absent).
func recorder(fail map[int]error) (*Docker, *[]execCall) {
	var calls []execCall
	d := &Docker{
		Project:    "CSR",
		Repository: "https://git.example.com/o/r.git",
		Token:      token,
		Exec: func(_ context.Context, env []string, argv ...string) (string, error) {
			calls = append(calls, execCall{env, argv})
			return atBranch(argv), fail[len(calls)-1]
		},
	}
	shared(d)
	return d, &calls
}

// atBranch is the answer to a push's look at the clone's HEAD (Docker.tip)
// and at the ref it fetched (Docker.fetchFromClone) that lets it go on: the
// branch's commit, tip; "" for any other command.
func atBranch(argv []string) string {
	switch {
	case slices.Contains(argv, "--points-at"):
		return tip + "\n"
	case slices.Contains(argv, fetchedFormat):
		return tip + ":" + argv[len(argv)-1] + "\n"
	}
	return ""
}

const fetchedFormat = "--format=%(objectname):%(refname)"

const tip = "7e1d2c3b4a5968778695a4b3c2d1e0f123456789"

// shared tells d that every clone of these tests, /runs/CSR-1 to
// /runs/CSR-99, is a shared one, so its git looks up no marker; a test of
// the markers asks for itself.
func shared(d *Docker) {
	for i := 1; i < 100; i++ {
		d.knowIsolated(RunsPath+"/CSR-"+strconv.Itoa(i), false, true)
	}
}

// helperArgv is the argv of a helper container running git args.
func helperArgv(labels, env, mounts []string, git ...string) []string {
	argv := []string{"docker", "run", "--rm"}
	argv = append(argv, labels...)
	argv = append(argv, env...)
	argv = append(argv, mounts...)
	argv = append(argv, "--entrypoint", "sh", GitImage, "-c", askpassScript, "sh", "git",
		"-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false", "-c", "gc.pruneExpire=never")
	return append(argv, git...)
}

var (
	projectLabel = []string{"--label", "cinderline.project=CSR"}
	issueLabels  = []string{"--label", "cinderline.project=CSR", "--label", "cinderline.issue=CSR-29"}
	tokenEnv     = []string{"-e", "GIT_TOKEN", "-e", "GIT_TOKEN_HOST=https://git.example.com", "-e", "GIT_ASKPASS=/tmp/askpass", "-e", "GIT_TERMINAL_PROMPT=0"}
	noTokenEnv   = []string{"-e", "GIT_TERMINAL_PROMPT=0"}
	repoMount    = []string{"-v", "cinderline-CSR-repo:/repo"}
	// Only the clone's own folder of the runs volume (CLR-579).
	cloneMounts = []string{"-v", "cinderline-CSR-repo:/repo",
		"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-29,volume-subpath=CSR-29,volume-nocopy,readonly"}
	tokenVar = []string{"GIT_TOKEN=" + token}
)

func TestDockerFetch(t *testing.T) {
	d, calls := recorder(nil)
	if err := d.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []execCall{
		{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-repo"}},
		{nil, []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--network", "none", "-v", "cinderline-CSR-repo:/repo",
			"--entrypoint", "sh", GitImage, "-c", initRepoScript, "sh", "/repo"}},
		{tokenVar, helperArgv(projectLabel, tokenEnv, repoMount,
			"-C", "/repo", "fetch", "--prune", "--quiet", "--no-tags", "--no-write-fetch-head", "https://git.example.com/o/r.git", "+refs/heads/*:refs/heads/*")},
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("calls =\n%q\nwant\n%q", *calls, want)
	}
	tokenOnlyInEnv(t, *calls)
}

func TestDockerPush(t *testing.T) {
	d, calls := recorder(nil)
	if found, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", ""); err != nil || found != nil {
		t.Fatal(found, err)
	}
	want := []execCall{
		// The clone's HEAD is at the branch's commit (CLR-574).
		{nil, agentArgvGit("/runs/CSR-29", "CSR-29",
			"for-each-ref", "--format=%(objectname)", "--points-at", "HEAD", "refs/heads/cinderline/CSR-29")},
		// Only the agent's clone is mounted, read only; the fetch from it has no
		// token and names the commit, not a ref the agent can link elsewhere.
		{nil, helperArgv(issueLabels, noTokenEnv, cloneMounts,
			"-c", "safe.directory=/runs/CSR-29", "-C", "/repo", "fetch", "--quiet", "--no-tags",
			"/runs/CSR-29", "+"+tip+":refs/push/cinderline/CSR-29")},
		// git may skip the ref and exit 0, so it is read back (CLR-602).
		{nil, helperArgv(issueLabels, noTokenEnv, repoMount,
			"-C", "/repo", "for-each-ref", fetchedFormat, "refs/push/cinderline/CSR-29")},
		// The scan: every commit no other remote branch has, with what it adds.
		{nil, helperArgv(issueLabels, noTokenEnv, repoMount,
			"-C", "/repo", "log", "-p", "--text", "--no-color", "--no-textconv", "--no-ext-diff", "--diff-merges=remerge", "--pretty=medium", "--no-decorate",
			"refs/push/cinderline/CSR-29", "--not", "--exclude=refs/heads/cinderline/CSR-29", "--glob=refs/heads/*")},
		// The CI files guard: what the branch changes since it left the base
		// (app decision 2026-11-29-ci-files-push-guard).
		{nil, helperArgv(issueLabels, noTokenEnv, repoMount,
			"-C", "/repo", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z",
			"refs/heads/main...refs/push/cinderline/CSR-29", "--", ".forgejo", ".gitea", ".github", ".gitlab", ".gitlab-ci.yml", "bitbucket-pipelines.yml")},
		{tokenVar, helperArgv(issueLabels, tokenEnv, repoMount,
			"-C", "/repo", "push", "--quiet", "https://git.example.com/o/r.git", "refs/push/cinderline/CSR-29:refs/heads/cinderline/CSR-29")},
		// After the push, the clone's remote-tracking ref is updated so "ahead of
		// the remote" is exact without a fetch (decision 2026-11-07-publish-resilience).
		{nil, agentArgvGit("/runs/CSR-29", "CSR-29",
			"update-ref", "refs/remotes/origin/cinderline/CSR-29", "refs/heads/cinderline/CSR-29")},
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("calls =\n%q\nwant\n%q", *calls, want)
	}
	tokenOnlyInEnv(t, *calls)
}

// CLR-579: the fetch of side branches mounts and names what a push's does.
func TestDockerSaveBranchesMountsOnlyTheClone(t *testing.T) {
	kept := "refs/kept/CSR-29/side/" + tip
	d, calls := scripted([]string{"  " + tip + " refs/heads/side\n", tip + "\n", "", tip + ":" + kept + "\n"}, nil)
	if got, err := d.SaveBranches(context.Background(), "/runs/CSR-29"); err != nil || !slices.Equal(got, []string{kept}) {
		t.Fatalf("SaveBranches = %q, %v", got, err)
	}
	want := execCall{nil, helperArgv(issueLabels, noTokenEnv, cloneMounts,
		"-c", "safe.directory=/runs/CSR-29", "-C", "/repo", "fetch", "--quiet", "--no-tags", "/runs/CSR-29", tip+":"+kept)}
	if got := (*calls)[2]; !reflect.DeepEqual(got, want) {
		t.Errorf("fetch =\n%q\nwant\n%q", got, want)
	}
}

// CLR-194: two runs of a project, the team's and the Project Manager's,
// never write the shared bare repository at once: git would refuse one of
// them a ref lock.
func TestDockerWritesTheRepoOneAtATime(t *testing.T) {
	var inFlight, most atomic.Int32
	d := &Docker{Project: "CSR", Repository: "https://git.example.com/o/r.git", Token: token,
		Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			if slices.Contains(argv, "/repo") && slices.Contains(argv, "-C") {
				n := inFlight.Add(1)
				defer inFlight.Add(-1)
				if n > most.Load() {
					most.Store(n)
				}
				time.Sleep(5 * time.Millisecond)
			}
			return atBranch(argv), nil
		},
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { _ = d.Fetch(context.Background()) })
		wg.Go(func() { _, _ = d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", "") })
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Errorf("%d git commands on the bare repository at once, want 1", most.Load())
	}
}

func TestDockerPushRefusesDirOutsideRuns(t *testing.T) {
	for _, dir := range []string{"/repo", "/runs", "/runs/", "/runs/../repo", "--upload-pack=x", "runs/CSR-29"} {
		d, calls := recorder(nil)
		if _, err := d.Push(context.Background(), dir, "cinderline/CSR-29", "main", ""); err == nil {
			t.Errorf("Push(%q) = nil, want an error", dir)
		}
		if len(*calls) != 0 {
			t.Errorf("Push(%q) ran %q", dir, *calls)
		}
	}
}

func TestDockerStopsAtFirstFailure(t *testing.T) {
	boom := errors.New("boom")
	d, calls := recorder(map[int]error{0: boom})
	if _, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", ""); !errors.Is(err, boom) {
		t.Errorf("Push = %v, want boom", err)
	}
	if len(*calls) != 1 {
		t.Errorf("ran %d commands after a failed fetch, want 1", len(*calls))
	}

	d, calls = recorder(map[int]error{1: boom})
	if err := d.Fetch(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Fetch = %v, want boom", err)
	}
	if len(*calls) != 2 {
		t.Errorf("ran %d commands after a failed init, want 2", len(*calls))
	}
}

func TestAskpassScript(t *testing.T) {
	// The token is read from the environment at run time, never written into the script.
	for _, s := range []string{"x-token-auth", `"$GIT_TOKEN"`, `exec "$@"`} {
		if !strings.Contains(askpassScript, s) {
			t.Errorf("askpassScript lacks %q:\n%s", s, askpassScript)
		}
	}
	if !strings.Contains(GitImage, "@sha256:") {
		t.Errorf("GitImage %q is not pinned by digest", GitImage)
	}
}

func TestRunCommand(t *testing.T) {
	out, err := RunCommand(context.Background(), []string{"GOFLAGS=-count=1"}, "go", "env", "GOFLAGS")
	if err != nil || strings.TrimSpace(out) != "-count=1" {
		t.Fatalf("RunCommand = %q, %v; want the extra environment passed", out, err)
	}
	_, err = RunCommand(context.Background(), nil, "go", "no-such-command")
	if err == nil || !strings.Contains(err.Error(), "go no-such-command") || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("RunCommand error = %v, want the argv and the output's tail", err)
	}
	var ce *CommandError
	if !errors.As(err, &ce) || !strings.Contains(ce.Output, "unknown command") || ce.Command() != "go no-such-command" {
		t.Errorf("RunCommand error = %#v, want a *CommandError with the output", err)
	}
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Errorf("RunCommand error = %v, want its exit code", err)
	}
}

// CLR-578: a secret that lies across the cut of a failed command's output
// leaves no part of itself. It is all digits, which nothing else there holds.
func TestRunCommandRedactsASecretAcrossTheCut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	const secret = "4815162342481516234248151623424815162342"
	redact.Add("git token", secret)
	_, err := RunCommand(t.Context(), nil, "sh", "-c", `echo "$0"; exit 1`, secret+strings.Repeat("x", 1980))
	var ce *CommandError
	if !errors.As(err, &ce) || strings.ContainsAny(ce.Output, "0123456789") || !strings.HasSuffix(ce.Output, "xxx\n") {
		t.Errorf("RunCommand's error leaves part of the secret: %#v", err)
	}
}

// CLR-562: a command whose context ends returns soon, also when a child it
// started lives on and keeps the output open, as curl does under the install
// script's sh.
func TestRunCommandReturnsWhenAChildKeepsTheOutputOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	t.Parallel() // it waits out OutputWait
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := RunCommand(ctx, nil, "sh", "-c", "sleep 30; echo x")
	if took := time.Since(began); err == nil || took > 20*time.Second {
		t.Errorf("RunCommand = %v after %s, want an error soon after its context ended", err, took)
	}
}

// A failed command names what it ran in a few words: the git subcommand for
// git in the git image, on the helper's side and the agent's.
func TestCommandErrorCommand(t *testing.T) {
	d, calls := recorder(nil)
	if _, _, err := d.Prepare(context.Background(), "cinderline/CSR-29", "main", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", ""); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range *calls {
		got = append(got, (&CommandError{Argv: c.Argv}).Command())
	}
	want := []string{
		"docker volume create", "docker run", "git fetch", // Fetch: init is a script
		"docker volume create", "docker run", "git clone", "git rev-parse", "git checkout", // Prepare
		"git for-each-ref", "git fetch", "git for-each-ref", "git log", "git diff", "git push", "git update-ref", // Push
	}
	if !slices.Equal(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
}

// tokenOnlyInEnv fails when the token shows up anywhere in an argv.
func tokenOnlyInEnv(t *testing.T, calls []execCall) {
	t.Helper()
	for _, c := range calls {
		if strings.Contains(strings.Join(c.Argv, " "), token) {
			t.Errorf("token in argv %q", c.Argv)
		}
	}
}

// exitErr is a command that ran and exited with that code, as *exec.ExitError.
type exitErr int

func (e exitErr) Error() string { return "exit status" }
func (e exitErr) ExitCode() int { return int(e) }

// scripted returns a Docker whose Exec records every call and answers the
// i-th with outs[i] and errs[i].
func scripted(outs []string, errs map[int]error) (*Docker, *[]execCall) {
	var calls []execCall
	d := &Docker{
		Project:    "CSR",
		Repository: "https://git.example.com/o/r.git",
		Token:      token,
		Exec: func(_ context.Context, env []string, argv ...string) (string, error) {
			calls = append(calls, execCall{env, argv})
			i := len(calls) - 1
			out := ""
			if i < len(outs) {
				out = outs[i]
			}
			return out, errs[i]
		},
	}
	shared(d)
	return d, &calls
}

const dir = "/runs/CSR-30"

// agentArgv is the argv of a token-free, networkless git container running
// git in the clone at dir as the agent's user.
func agentArgv(git ...string) []string { return agentArgvGit(dir, "CSR-30", git...) }

// agentArgvGit is like agentArgv but parameterised by dir and the issue
// label: a shared clone's, with the repo volume read-only and only the
// clone's folder of the runs volume.
func agentArgvGit(dir, issue string, git ...string) []string {
	return gitArgv(dir, issue, []string{"-v", "cinderline-CSR-repo:/repo:ro"}, git...)
}

func gitArgv(dir, issue string, repo []string, git ...string) []string {
	argv := []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--label", "cinderline.issue=" + issue,
		"--network", "none", "--user", "1000:1000",
		"-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_NO_LAZY_FETCH=1"}
	argv = append(argv, repo...)
	argv = append(argv, "--mount", "type=volume,src=cinderline-CSR-runs,dst="+dir+",volume-subpath="+filepath.Base(dir)+",volume-nocopy",
		"-w", dir, "--entrypoint", "sh", GitImage, "-c", cleanConfig+`exec "$@"`, "sh", "git",
		"-c", "safe.directory=/repo", "-c", "core.autocrlf=false", "-c", "core.fileMode=true",
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "user.name=cinderline runner", "-c", "user.email="+Email)
	return append(argv, git...)
}

// asAuthor is agent-side argv with "Solo / Coder" as author and committer,
// the -e flags right after the labels.
func asAuthor(argv []string) []string {
	ident := []string{"-e", "GIT_AUTHOR_NAME=Solo / Coder", "-e", "GIT_AUTHOR_EMAIL=" + Email,
		"-e", "GIT_COMMITTER_NAME=Solo / Coder", "-e", "GIT_COMMITTER_EMAIL=" + Email}
	return slices.Concat(argv[:7], ident, argv[7:])
}

// TestEmail: commits carry cinderline-runner@ the runner's host (CLR-196).
func TestEmail(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "localhost"
	}
	if want := "cinderline-runner@" + host; Email != want {
		t.Errorf("Email = %q, want %q", Email, want)
	}
}

func TestIdentity(t *testing.T) {
	want := []string{"GIT_AUTHOR_NAME=Opus 5.5 Solo / Feature Coder", "GIT_AUTHOR_EMAIL=" + Email,
		"GIT_COMMITTER_NAME=Opus 5.5 Solo / Feature Coder", "GIT_COMMITTER_EMAIL=" + Email}
	if got := Identity("Opus 5.5 Solo / Feature Coder"); !reflect.DeepEqual(got, want) {
		t.Errorf("Identity = %q, want %q", got, want)
	}
	if got := Identity(""); got != nil {
		t.Errorf("Identity without an author = %q, want none", got)
	}
}

// fetchCalls are the helper's Fetch, as Prepare and MergeBase start with it.
func fetchCalls() []execCall {
	return []execCall{
		{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-repo"}},
		{nil, []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--network", "none", "-v", "cinderline-CSR-repo:/repo",
			"--entrypoint", "sh", GitImage, "-c", initRepoScript, "sh", "/repo"}},
		{tokenVar, helperArgv(projectLabel, tokenEnv, repoMount,
			"-C", "/repo", "fetch", "--prune", "--quiet", "--no-tags", "--no-write-fetch-head", "https://git.example.com/o/r.git", "+refs/heads/*:refs/heads/*")},
	}
}

func checkCalls(t *testing.T, got []execCall, want []execCall) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("calls =\n%q\nwant\n%q", got, want)
	}
	tokenOnlyInEnv(t, got)
	// Only the helper's fetch and push carry the token.
	for _, c := range got {
		if c.Env != nil && !reflect.DeepEqual(c.Env, tokenVar) {
			t.Errorf("unexpected env %q for %q", c.Env, c.Argv)
		}
	}
}

func TestDockerPrepare(t *testing.T) {
	const base = "0123456789abcdef0123456789abcdef01234567"
	for _, tt := range []struct {
		name   string
		exists error // the reply to the check for the remote branch
		from   string
		last   []execCall
	}{
		{"continues the remote branch", nil, "", []execCall{
			{nil, agentArgv("checkout", "--quiet", "--no-track", "-B", "cinderline/CSR-30", "origin/cinderline/CSR-30")},
		}},
		// CL-771: the base's tip as a full hash, the start the app reads.
		{"starts a new branch from the base", exitErr(1), base, []execCall{
			{nil, agentArgv("rev-parse", "--verify", "--quiet", "origin/main^{commit}")},
			{nil, agentArgv("checkout", "--quiet", "--no-track", "-B", "cinderline/CSR-30", base)},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted([]string{7: base + "\n"}, map[int]error{6: tt.exists})
			got, from, err := d.Prepare(context.Background(), "cinderline/CSR-30", "main", "", false)
			if err != nil || got != dir || from != tt.from {
				t.Fatalf("Prepare = %q, %q, %v; want %q, %q", got, from, err, dir, tt.from)
			}
			want := append(fetchCalls(),
				execCall{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-runs"}},
				// As root, a fresh dir for the clone, owned by the agent's user.
				execCall{nil, []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--label", "cinderline.issue=CSR-30",
					"--network", "none", "-v", "cinderline-CSR-runs:/runs", "--entrypoint", "sh", GitImage,
					"-c", `if [ "$3" ]; then mkdir -p -- "${2%/*}" && : > "$2"; fi && rm -rf -- "$1" && mkdir -- "$1" && chown 1000:1000 -- "$1" && { [ "$3" ] || rm -f -- "$2"; }`,
					"sh", dir, "/runs/.isolated/CSR-30", ""}},
				execCall{nil, agentArgv("clone", "--quiet", "--shared", "--no-checkout", "/repo", ".")},
				execCall{nil, agentArgv("rev-parse", "--verify", "--quiet", "refs/remotes/origin/cinderline/CSR-30")},
			)
			checkCalls(t, *calls, append(want, tt.last...))
		})
	}
}

func TestDockerPrepareRefusesBadBranch(t *testing.T) {
	for _, branch := range []string{"CSR-30", "cinderline/", "cinderline/../repo", "cinderline/-x", "cinderline/a/b", "cinderline/a b"} {
		d, calls := scripted(nil, nil)
		if _, _, err := d.Prepare(context.Background(), branch, "main", "", false); err == nil {
			t.Errorf("Prepare(%q) = nil error", branch)
		}
		if len(*calls) != 0 {
			t.Errorf("Prepare(%q) ran %q", branch, *calls)
		}
	}
}

// CLR-411: Refresh fetches, then brings the clone up in one container as the
// agent's user, without token or network, with only the clone's own folder
// of the runs volume: three containers fewer than Prepare's fresh clone.
func TestDockerRefresh(t *testing.T) {
	d, calls := scripted(nil, nil)
	got, err := d.Refresh(context.Background(), "cinderline/CSR-30", "main")
	if err != nil || got != dir {
		t.Fatalf("Refresh = %q, %v; want %q", got, err, dir)
	}
	refresh := slices.Concat([]string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--label", "cinderline.issue=CSR-30",
		"--network", "none", "--user", "1000:1000"}, gitConfigEnv(),
		[]string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-30,volume-subpath=CSR-30,volume-nocopy",
			"-w", dir, "--entrypoint", "sh", GitImage, "-c", refreshScript, "sh", "cinderline/CSR-30", "main"})
	want := append(fetchCalls(),
		execCall{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-runs"}},
		execCall{nil, refresh},
	)
	checkCalls(t, *calls, want)
	for _, bad := range []string{"CSR-30", "cinderline/../repo"} {
		if _, err := d.Refresh(context.Background(), bad, "main"); err == nil {
			t.Errorf("Refresh(%q) = nil error", bad)
		}
	}
}

// dockerRuns counts the containers w's Docker starts.
func dockerRuns(w *gitWorld) *int {
	n, x := new(int), w.d.Exec
	w.d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if argv[1] == "run" {
			*n++
		}
		return x(ctx, env, argv...)
	}
	return n
}

// refreshed calls Refresh on w's clone and returns the containers it started.
func refreshed(t *testing.T, w *gitWorld, runs *int) int {
	t.Helper()
	*runs = 0
	if got, err := w.d.Refresh(context.Background(), w.branch, "main"); err != nil || got != w.dir {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	return *runs
}

// fresh fails t unless w's clone is as a fresh one at the forge's main:
// on w.branch at its head, nothing untracked, ignored or changed, no tag or
// stash, and no other branch than one where the remote's is (as the one a
// fresh clone makes for the repository's HEAD).
func fresh(t *testing.T, w *gitWorld) {
	t.Helper()
	if head, want := repoGit(t, w.clone, "rev-parse", "HEAD"), repoGit(t, w.other, "rev-parse", "origin/main"); head != want {
		t.Errorf("head = %s, want main's %s", head, want)
	}
	if b := repoGit(t, w.clone, "symbolic-ref", "--short", "HEAD"); b != w.branch {
		t.Errorf("branch = %s, want %s", b, w.branch)
	}
	if st := repoGit(t, w.clone, "status", "--porcelain", "--ignored"); st != "" {
		t.Errorf("status = %q, want nothing", st)
	}
	for _, ref := range strings.Fields(repoGit(t, w.clone, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/tags", "refs/stash")) {
		b, ok := strings.CutPrefix(ref, "refs/heads/")
		if ok && (b == w.branch || repoGit(t, w.clone, "rev-parse", ref) == repoGit(t, w.clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+b+"^{commit}")) {
			continue
		}
		t.Errorf("stale ref %s", ref)
	}
}

// CLR-411: the second Refresh of a manager's clone reuses it, starting
// fewer containers than the first, which found none and cloned afresh;
// what an earlier turn left behind is gone, and the base's new head is in.
func TestDockerRefreshReusesAHealthyClone(t *testing.T) {
	w := newGitWorld(t)
	runs := dockerRuns(w)
	if err := os.RemoveAll(w.clone); err != nil {
		t.Fatal(err)
	}
	first := refreshed(t, w, runs)
	fresh(t, w)
	keep := filepath.Join(w.clone, ".git", "kept") // only a reused clone still has it
	if err := os.WriteFile(keep, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// An earlier turn left a commit, a stash, a branch, a tag and files:
	// changed, untracked, ignored and a nested repository.
	commitFiles(t, w.clone, map[string]string{"local": "l"})
	if err := os.WriteFile(filepath.Join(w.clone, "README"), []byte("stashed"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.clone, "stash")
	repoGit(t, w.clone, "branch", "stale")
	repoGit(t, w.clone, "tag", "v1")
	repoGit(t, w.clone, "init", "--quiet", "nested")
	for p, content := range map[string]string{"README": "changed", "untracked": "u", ".gitignore": "build/\n", "build/out": "o"} {
		full := filepath.Join(w.clone, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The base moves on.
	commitFiles(t, w.other, map[string]string{"new": "n"})
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	repoGit(t, w.other, "fetch", "--quiet")

	second := refreshed(t, w, runs)
	if second >= first {
		t.Errorf("containers: %d on the second run, %d on the first; want fewer", second, first)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("clone not reused: %v", err)
	}
	fresh(t, w)
}

// CLR-411: a clone that is not a git repository is replaced by a fresh one.
func TestDockerRefreshClonesAfreshABrokenClone(t *testing.T) {
	w := newGitWorld(t)
	if err := os.WriteFile(filepath.Join(w.clone, "junk"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(w.clone, ".git")); err != nil {
		t.Fatal(err)
	}
	repoGit(t, w.other, "fetch", "--quiet")
	if got, err := w.d.Refresh(context.Background(), w.branch, "main"); err != nil || got != w.dir {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(w.clone, "junk")); !os.IsNotExist(err) {
		t.Errorf("junk kept: %v", err)
	}
	fresh(t, w)
}

// lockCalls are clearLocks' calls: it looks for a container still on the
// clone, then removes the locks with only the clone's folder mounted.
func lockCalls() []execCall {
	return []execCall{
		{nil, []string{"docker", "ps", "--quiet", "--filter", "label=cinderline.project=CSR", "--filter", "label=cinderline.issue=CSR-30", "--filter", "volume=cinderline-CSR-runs"}},
		{nil, []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--label", "cinderline.issue=CSR-30", "--network", "none", "--user", "1000:1000",
			"--mount", "type=volume,src=cinderline-CSR-runs,dst=" + dir + ",volume-subpath=CSR-30,volume-nocopy",
			"-w", dir, "--entrypoint", "sh", GitImage, "-c", locksScript, "sh"}},
	}
}

func TestDockerCommit(t *testing.T) {
	for _, tt := range []struct {
		name    string
		staged  error // the reply to diff --cached --quiet
		want    bool
		commits bool
	}{
		{"something to commit", exitErr(1), true, true},
		{"nothing to commit", nil, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted(nil, map[int]error{5: tt.staged})
			got, err := d.Commit(context.Background(), dir, "Solo / Coder", "CSR-30: -m a title")
			if err != nil || got != tt.want {
				t.Fatalf("Commit = %v, %v; want %v", got, err, tt.want)
			}
			want := append(lockCalls(),
				execCall{nil, agentArgv("diff", "-z", "--name-only", "--diff-filter=U", "--ignore-submodules=dirty")},
				execCall{nil, agentArgv("ls-files", "-t", "-s", "-o", "--exclude-standard", "-z")},
				execCall{nil, agentArgv("add", "--all")},
				execCall{nil, agentArgv("diff", "--cached", "--quiet")},
			)
			if tt.commits {
				want = append(want, execCall{nil, asAuthor(agentArgv("commit", "--quiet", "--no-verify", "-m", "CSR-30: -m a title"))})
			}
			checkCalls(t, *calls, want)
		})
	}
}

func TestDockerMergeBase(t *testing.T) {
	merge := execCall{nil, asAuthor(agentArgv("merge", "--quiet", "--no-edit", "origin/main"))}
	fetch := execCall{nil, agentArgv("fetch", "--quiet", "--prune", "--no-tags", "--recurse-submodules=no", "/repo", "+refs/heads/*:refs/remotes/origin/*")}

	d, calls := scripted(nil, nil)
	conflicts, err := d.MergeBase(context.Background(), dir, "main", "Solo / Coder", false)
	if err != nil || conflicts != nil {
		t.Fatalf("MergeBase = %q, %v; want merged", conflicts, err)
	}
	checkCalls(t, *calls, append(fetchCalls(), fetch, merge))

	d, calls = scripted([]string{5: "a.go\x00dir/b c.go\x00"}, map[int]error{4: exitErr(1)})
	conflicts, err = d.MergeBase(context.Background(), dir, "main", "Solo / Coder", false)
	if err != nil || !reflect.DeepEqual(conflicts, []string{"a.go", "dir/b c.go"}) {
		t.Fatalf("MergeBase = %q, %v; want the two conflicts", conflicts, err)
	}
	checkCalls(t, *calls, append(fetchCalls(), fetch, merge,
		execCall{nil, agentArgv("diff", "-z", "--name-only", "--diff-filter=U", "--ignore-submodules=dirty")},
		execCall{nil, agentArgv("merge", "--abort")},
	))

	// A failed merge without conflicts is an error, not "merged".
	d, _ = scripted(nil, map[int]error{4: exitErr(1)})
	if _, err := d.MergeBase(context.Background(), dir, "main", "Solo / Coder", false); err == nil {
		t.Error("MergeBase = nil error for a failed merge without conflicts")
	}
}

func TestDockerIsAncestor(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	for _, tt := range []struct {
		a, b     string
		reply    error
		wantArgs []string
		want     bool
	}{
		{"main", "HEAD", nil, []string{"refs/remotes/origin/main", "HEAD"}, true},
		{"HEAD", "main", exitErr(1), []string{"HEAD", "refs/remotes/origin/main"}, false},
		{sha, "HEAD", nil, []string{sha, "HEAD"}, true},
	} {
		d, calls := scripted(nil, map[int]error{0: tt.reply})
		got, err := d.IsAncestor(context.Background(), dir, tt.a, tt.b)
		if err != nil || got != tt.want {
			t.Errorf("IsAncestor(%s, %s) = %v, %v; want %v", tt.a, tt.b, got, err, tt.want)
		}
		checkCalls(t, *calls, []execCall{{nil, agentArgv(append([]string{"merge-base", "--is-ancestor"}, tt.wantArgs...)...)}})
	}

	// Any other failure is an error, not "no".
	d, _ := scripted(nil, map[int]error{0: exitErr(128)})
	if _, err := d.IsAncestor(context.Background(), dir, "main", "HEAD"); err == nil {
		t.Error("IsAncestor = nil error on exit 128")
	}
}

func TestDockerSameTree(t *testing.T) {
	for _, tt := range []struct {
		reply error
		want  bool
	}{{nil, true}, {exitErr(1), false}} {
		d, calls := scripted(nil, map[int]error{0: tt.reply})
		if got, err := d.SameTree(context.Background(), dir, "main"); err != nil || got != tt.want {
			t.Errorf("SameTree = %v, %v; want %v", got, err, tt.want)
		}
		checkCalls(t, *calls, []execCall{{nil, agentArgv("diff-tree", "--quiet", "refs/remotes/origin/main", "HEAD")}})
	}
	d, _ := scripted(nil, map[int]error{0: exitErr(128)})
	if _, err := d.SameTree(context.Background(), dir, "main"); err == nil {
		t.Error("SameTree = nil error on exit 128")
	}
}

func TestDockerInBase(t *testing.T) {
	fetch := execCall{nil, agentArgv("fetch", "--quiet", "--prune", "--no-tags", "--recurse-submodules=no", "/repo", "+refs/heads/*:refs/remotes/origin/*")}
	mergeTree := execCall{nil, agentArgv("merge-tree", "--write-tree", "HEAD", "refs/remotes/origin/main")}
	tree := execCall{nil, agentArgv("rev-parse", "refs/remotes/origin/main^{tree}")}
	for _, tt := range []struct {
		merged, base string
		want         bool
	}{{"t1\n", "t1\n", true}, {"t2\n", "t1\n", false}} {
		d, calls := scripted([]string{4: tt.merged, 5: tt.base}, nil)
		if got, err := d.InBase(context.Background(), dir, "main"); err != nil || got != tt.want {
			t.Errorf("InBase = %v, %v; want %v", got, err, tt.want)
		}
		checkCalls(t, *calls, append(fetchCalls(), fetch, mergeTree, tree))
	}
	// A conflicting merge is not in the base; any other failure is an error.
	d, calls := scripted(nil, map[int]error{4: exitErr(1)})
	if got, err := d.InBase(context.Background(), dir, "main"); err != nil || got {
		t.Errorf("InBase = %v, %v on a conflict; want false", got, err)
	}
	checkCalls(t, *calls, append(fetchCalls(), fetch, mergeTree))
	d, _ = scripted(nil, map[int]error{4: exitErr(128)})
	if _, err := d.InBase(context.Background(), dir, "main"); err == nil {
		t.Error("InBase = nil error on exit 128")
	}
}

func TestDockerClean(t *testing.T) {
	status := execCall{nil, agentArgv("status", "--porcelain")}
	merging := execCall{nil, agentArgv("rev-parse", "--verify", "--quiet", "MERGE_HEAD")}
	for _, tt := range []struct {
		name  string
		outs  []string
		errs  map[int]error
		calls []execCall
		want  bool
	}{
		{"clean", nil, map[int]error{1: exitErr(1)}, []execCall{status, merging}, true},
		{"changes", []string{"?? x\n"}, nil, []execCall{status}, false},
		{"merge in progress", []string{"", "abc\n"}, nil, []execCall{status, merging}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted(tt.outs, tt.errs)
			got, err := d.Clean(context.Background(), dir)
			if err != nil || got != tt.want {
				t.Fatalf("Clean = %v, %v; want %v", got, err, tt.want)
			}
			checkCalls(t, *calls, tt.calls)
		})
	}
}

func TestDockerConflictMarkers(t *testing.T) {
	grep := execCall{nil, agentArgv("grep", "-q", "-e", "^<<<<<<< ", "-e", "^>>>>>>> ", "--", "a.go", "-b.go")}
	for _, tt := range []struct {
		reply error
		want  bool
	}{{nil, true}, {exitErr(1), false}} {
		d, calls := scripted(nil, map[int]error{0: tt.reply})
		got, err := d.ConflictMarkers(context.Background(), dir, []string{"a.go", "-b.go"})
		if err != nil || got != tt.want {
			t.Errorf("ConflictMarkers = %v, %v; want %v", got, err, tt.want)
		}
		checkCalls(t, *calls, []execCall{grep})
	}

	// No files: git grep would search the whole tree, so nothing runs.
	d, calls := scripted(nil, nil)
	if got, err := d.ConflictMarkers(context.Background(), dir, nil); got || err != nil || len(*calls) != 0 {
		t.Errorf("ConflictMarkers(nil) = %v, %v, ran %q", got, err, *calls)
	}
}

func TestDockerResetHeadLog(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	d, calls := scripted(nil, nil)
	if err := d.Reset(context.Background(), dir, sha); err != nil {
		t.Fatal(err)
	}
	// reset --hard also ends a merge in progress.
	checkCalls(t, *calls, append(lockCalls(),
		execCall{nil, agentArgv("reset", "--quiet", "--hard", sha)},
		execCall{nil, agentArgv("clean", "-ffdq")},
	))
	if err := d.Reset(context.Background(), dir, "--hard"); err == nil {
		t.Error("Reset accepted a commit that is not a hash")
	}

	d, calls = scripted([]string{sha + "\n"}, nil)
	if got, err := d.Head(context.Background(), dir); got != sha || err != nil {
		t.Errorf("Head = %q, %v", got, err)
	}
	checkCalls(t, *calls, []execCall{{nil, agentArgv("rev-parse", "HEAD")}})

	d, calls = scripted([]string{"abc1234 CSR-30: x\n"}, nil)
	if got, err := d.Log(context.Background(), dir, "main"); got != "abc1234 CSR-30: x" || err != nil {
		t.Errorf("Log = %q, %v", got, err)
	}
	checkCalls(t, *calls, []execCall{{nil, agentArgv("log", "--oneline", "refs/remotes/origin/main..HEAD")}})
}

func TestDockerStranded(t *testing.T) {
	// Clones with unpushed commits are listed, whichever branch they are
	// on; a detached HEAD has no branch, so its name is empty (CLR-458).
	d, calls := scripted([]string{"", "/runs/CSR-5\tcinderline/CSR-5\n/runs/CSR-8\tcinderline/CSR-8\n/runs/CSR-9\tfix-login\n/runs/CSR-10\t\n"}, nil)
	clones, err := d.Stranded(context.Background())
	if err != nil || !reflect.DeepEqual(clones, []Clone{
		{Dir: "/runs/CSR-5", Branch: "cinderline/CSR-5"},
		{Dir: "/runs/CSR-8", Branch: "cinderline/CSR-8"},
		{Dir: "/runs/CSR-9", Branch: "fix-login"},
		{Dir: "/runs/CSR-10", Branch: ""},
	}) {
		t.Fatalf("Stranded = %v, %v", clones, err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(*calls))
	}
	// First call: create the runs volume.
	wantVolume := execCall{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-runs"}}
	if !reflect.DeepEqual((*calls)[0], wantVolume) {
		t.Errorf("volume create =\n%q\nwant\n%q", (*calls)[0], wantVolume)
	}
	// Second call: the container with the shell script.
	run := (*calls)[1]
	if run.Env != nil {
		t.Errorf("env = %q, want nil", run.Env)
	}
	if len(run.Argv) < 3 {
		t.Fatalf("argv too short")
	}
	if run.Argv[0] != "docker" || run.Argv[1] != "run" || run.Argv[2] != "--rm" {
		t.Errorf("argv starts with %q, want docker run --rm", run.Argv[0:3])
	}
	// Check key docker flags.
	joined := strings.Join(run.Argv, " ")
	if !strings.Contains(joined, "--network none") {
		t.Error("missing --network none")
	}
	if !strings.Contains(joined, "--user 1000:1000") {
		t.Error("missing --user")
	}
	if !strings.Contains(joined, "GIT_CONFIG_NOSYSTEM=1") {
		t.Error("missing GIT_CONFIG_NOSYSTEM")
	}
	if !strings.Contains(joined, "GIT_NO_LAZY_FETCH=1") {
		t.Error("missing GIT_NO_LAZY_FETCH")
	}
	if !strings.Contains(joined, "GIT_CONFIG_COUNT=7") {
		t.Error("missing GIT_CONFIG_COUNT")
	}
	if !strings.Contains(joined, "GIT_CONFIG_KEY_0=safe.directory") {
		t.Error("missing safe.directory config key")
	}
	if !strings.Contains(joined, "GIT_CONFIG_VALUE_0=/repo") {
		t.Error("missing safe.directory=/repo")
	}
	if !strings.Contains(joined, "GIT_CONFIG_KEY_3=core.hooksPath") {
		t.Error("missing core.hooksPath config key")
	}
	if !strings.Contains(joined, "GIT_CONFIG_VALUE_3=/dev/null") {
		t.Error("missing core.hooksPath=/dev/null")
	}
	if !strings.Contains(joined, "cinderline-CSR-repo:/repo:ro") {
		t.Error("missing repo volume")
	}
	if !strings.Contains(joined, "cinderline-CSR-runs:/runs") {
		t.Error("missing runs volume")
	}
	if !strings.Contains(joined, "--entrypoint sh") {
		t.Error("missing --entrypoint sh")
	}
	// Check the script contains expected patterns.
	if !strings.Contains(joined, "/runs/*/") {
		t.Error("script missing /runs/*/ loop")
	}
	if !strings.Contains(joined, "symbolic-ref") {
		t.Error("script missing symbolic-ref")
	}
	if !strings.Contains(joined, "branch -r --contains") {
		t.Error("script missing branch -r --contains")
	}
	if strings.Contains(joined, "cinderline/*)") {
		t.Error("script still filters on cinderline/* branches; every clone with unpushed work must be listed (CLR-458)")
	}
	if !strings.Contains(joined, `-e "$d/.git"`) {
		t.Error("script missing the .git check that skips folders that are no clone")
	}
	if !strings.Contains(joined, "printf") {
		t.Error("script missing printf")
	}
	if !strings.Contains(joined, "${d%/}") {
		t.Error("script missing ${d%/}")
	}

	// Empty output returns nil, nil.
	d, _ = scripted([]string{"", ""}, nil)
	clones, err = d.Stranded(context.Background())
	if err != nil || clones != nil {
		t.Errorf("Stranded on empty output = %v, %v; want nil, nil", clones, err)
	}

	// Volume create failure is an error.
	boom := errors.New("volume boom")
	d, _ = scripted(nil, map[int]error{0: boom})
	if _, err := d.Stranded(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Stranded on volume create failure = %v, want boom", err)
	}

	// Docker run failure is an error.
	d, _ = scripted(nil, map[int]error{1: boom})
	if _, err := d.Stranded(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Stranded on docker run failure = %v, want boom", err)
	}
}

func TestDockerAgentRefusesDirOutsideRuns(t *testing.T) {
	for _, bad := range []string{"/repo", "/runs", "/runs/../repo", "/runs/a/b", "--x"} {
		d, calls := scripted(nil, nil)
		if _, err := d.Head(context.Background(), bad); err == nil {
			t.Errorf("Head(%q) = nil error", bad)
		}
		if len(*calls) != 0 {
			t.Errorf("Head(%q) ran %q", bad, *calls)
		}
	}
}

// CLR-207: an agent's or check's container gets only its issue's folder of
// the runs volume, at the clone's path, so the alternates into /repo still
// resolve, and an isolated clone no /repo; anything but a clone directly under RunsPath is refused, as the
// dir goes into a --mount option list.
func TestCloneMountsOnlyTheIssuesFolder(t *testing.T) {
	got, err := CloneMounts("CSR", "/runs/CSR-7", false)
	want := []string{
		"-v", "cinderline-CSR-repo:/repo:ro",
		"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("CloneMounts = %q, %v; want %q", got, err, want)
	}
	// CLR-432: an isolated clone has no alternates, so no repo volume.
	if got, err := CloneMounts("CSR", "/runs/CSR-7", true); err != nil || !reflect.DeepEqual(got, want[2:]) {
		t.Errorf("isolated CloneMounts = %q, %v; want %q", got, err, want[2:])
	}
	for _, bad := range []string{"/runs", "/repo", "/runs/../repo", "/runs/a/b", "/runs/a,readonly=false", "/x,y/CSR-7", "", "--x"} {
		if got, err := CloneMounts("CSR", bad, false); err == nil {
			t.Errorf("CloneMounts(%q) = %q, want an error", bad, got)
		}
	}
}

// Behind fetches once, then lists in one container without token or network.
func TestDockerBehind(t *testing.T) {
	d, calls := scripted([]string{"", "", "", "cinderline/CSR-5\ncinderline/CSR-8\n"}, nil)
	got, err := d.Behind(context.Background(), "main")
	if err != nil || !reflect.DeepEqual(got, []string{"cinderline/CSR-5", "cinderline/CSR-8"}) {
		t.Fatalf("Behind = %v, %v", got, err)
	}
	want := append(append([]string{"docker", "run", "--rm"}, projectLabel...),
		"--network", "none", "-v", "cinderline-CSR-repo:/repo:ro",
		"--entrypoint", "sh", GitImage, "-c", behindScript, "sh", "refs/heads/main", "cinderline")
	if len(*calls) != 4 || (*calls)[3].Env != nil || !reflect.DeepEqual((*calls)[3].Argv, want) {
		t.Errorf("calls = %q\nwant the fetch's three, then\n%q", *calls, want)
	}

	boom := errors.New("no base")
	d, _ = scripted(nil, map[int]error{3: boom})
	if _, err := d.Behind(context.Background(), "main"); !errors.Is(err, boom) {
		t.Errorf("Behind on a failed list = %v, want boom", err)
	}
}

// runsShellCalls are runsShell's calls: the runs volume, then script as root.
func runsShellCalls(issue, script string, args ...string) []execCall {
	labels := projectLabel
	if issue != "" {
		labels = []string{"--label", "cinderline.project=CSR", "--label", "cinderline.issue=" + issue}
	}
	argv := append([]string{"docker", "run", "--rm"}, labels...)
	argv = append(argv, "--network", "none", "-v", "cinderline-CSR-runs:/runs", "--entrypoint", "sh", GitImage, "-c", script, "sh")
	return []execCall{
		{nil, []string{"docker", "volume", "create", "--label", "cinderline.project=CSR", "cinderline-CSR-runs"}},
		{nil, append(argv, args...)},
	}
}

func TestDockerExists(t *testing.T) {
	for _, tt := range []struct {
		name string
		errs map[int]error
		want bool
	}{
		{"a clone", nil, true},
		{"gone", map[int]error{1: exitErr(1)}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted(nil, tt.errs)
			got, err := d.Exists(context.Background(), dir)
			if err != nil || got != tt.want {
				t.Fatalf("Exists = %v, %v; want %v", got, err, tt.want)
			}
			checkCalls(t, *calls, runsShellCalls("CSR-30", `test -d "$1/.git"`, dir))
		})
	}
	if _, err := (&Docker{}).Exists(context.Background(), "/etc"); err == nil {
		t.Fatal("Exists accepted a dir outside the runs volume")
	}
}

// Folder keeps a folder that is there when asked to, and otherwise makes
// it empty, as root, for the agent's user, with no git (CLR-480).
func TestDockerFolder(t *testing.T) {
	empty := execCall{nil, []string{"docker", "run", "--rm", "--label", "cinderline.project=CSR", "--label", "cinderline.issue=CSR-30",
		"--network", "none", "-v", "cinderline-CSR-runs:/runs", "--entrypoint", "sh", GitImage,
		"-c", `if [ "$3" ]; then mkdir -p -- "${2%/*}" && : > "$2"; fi && rm -rf -- "$1" && mkdir -- "$1" && chown 1000:1000 -- "$1" && { [ "$3" ] || rm -f -- "$2"; }`,
		"sh", dir, "/runs/.isolated/CSR-30", ""}}
	test := runsShellCalls("CSR-30", `test -d "$1"`, dir)
	for _, tt := range []struct {
		name       string
		keep, kept bool
		errs       map[int]error
		calls      []execCall
	}{
		{"kept", true, true, nil, test},
		{"gone, made", true, false, map[int]error{1: exitErr(1)}, append(test, empty)},
		{"fresh", false, false, nil, append(test[:1:1], empty)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted(nil, tt.errs)
			kept, err := d.Folder(context.Background(), dir, tt.keep)
			if err != nil || kept != tt.kept {
				t.Fatalf("Folder = %v, %v; want %v", kept, err, tt.kept)
			}
			checkCalls(t, *calls, tt.calls)
		})
	}
	if _, err := (&Docker{}).Folder(context.Background(), "/runs/../etc", false); err == nil {
		t.Fatal("Folder accepted a dir outside the runs volume")
	}
}

// List names every folder under the runs volume that is an issue's.
func TestDockerList(t *testing.T) {
	d, calls := scripted([]string{"", "/runs/CSR-1\n/runs/CSR-2\n/runs/lost+found\n"}, nil)
	dirs, err := d.List(context.Background())
	if err != nil || !slices.Equal(dirs, []string{"/runs/CSR-1", "/runs/CSR-2"}) {
		t.Fatalf("List = %v, %v", dirs, err)
	}
	checkCalls(t, *calls, runsShellCalls("", `for d in /runs/*/; do [ -d "$d" ] && echo "${d%/}"; done; true`))
}

func TestDockerRemove(t *testing.T) {
	d, calls := scripted(nil, nil)
	if err := d.Remove(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	checkCalls(t, *calls, runsShellCalls("CSR-30", `rm -rf -- "$1" && rm -f -- "$2"`, dir, "/runs/.isolated/CSR-30"))
	if err := d.Remove(context.Background(), "/runs/../etc"); err == nil {
		t.Fatal("Remove accepted a dir outside the runs volume")
	}
}

func TestDockerFree(t *testing.T) {
	d, calls := scripted([]string{"", "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 100 60 40 60% /runs\n"}, nil)
	got, err := d.Free(context.Background())
	if err != nil || got != 40*1024 {
		t.Fatalf("Free = %d, %v; want %d", got, err, 40*1024)
	}
	checkCalls(t, *calls, runsShellCalls("", `df -Pk "$1"`, "/runs"))
	if _, err := ParseDF("nonsense"); err == nil {
		t.Fatal("ParseDF accepted nonsense")
	}
}

func TestDockerFastForward(t *testing.T) {
	status := execCall{nil, agentArgv("status", "--porcelain")}
	merging := execCall{nil, agentArgv("rev-parse", "--verify", "--quiet", "MERGE_HEAD")}
	fetch := execCall{nil, agentArgv("fetch", "--quiet", "--prune", "--no-tags", "--recurse-submodules=no", "/repo", "+refs/heads/*:refs/remotes/origin/*")}
	remote := execCall{nil, agentArgv("rev-parse", "--verify", "--quiet", "refs/remotes/origin/cinderline/CSR-30")}
	merge := execCall{nil, agentArgv("merge", "--quiet", "--ff-only", "origin/cinderline/CSR-30")}
	clean := append([]execCall{status, merging}, fetchCalls()...)
	for _, tt := range []struct {
		name  string
		outs  []string
		errs  map[int]error
		calls []execCall
		ok    bool
	}{
		{"fast-forwarded", nil, map[int]error{1: exitErr(1)}, append(clean, fetch, remote, merge), true},
		{"remote branch gone", nil, map[int]error{1: exitErr(1), 6: exitErr(1)}, append(clean, fetch, remote), true},
		{"diverged", nil, map[int]error{1: exitErr(1), 7: exitErr(128)}, append(clean, fetch, remote, merge), false},
		{"not clean", []string{"?? x\n"}, nil, []execCall{status}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, calls := scripted(tt.outs, tt.errs)
			err := d.FastForward(context.Background(), dir, "cinderline/CSR-30", false)
			if (err == nil) != tt.ok {
				t.Fatalf("FastForward = %v, want ok %v", err, tt.ok)
			}
			checkCalls(t, *calls, tt.calls)
		})
	}
}

// A volume is created once per process, and again after it was removed.
func TestOnceVolumes(t *testing.T) {
	var ran []string
	x := OnceVolumes(func(_ context.Context, _ []string, argv ...string) (string, error) {
		ran = append(ran, strings.Join(argv, " "))
		return "", nil
	})
	for _, argv := range [][]string{
		{"docker", "volume", "create", "--label", "l", "v1"},
		{"docker", "volume", "create", "--label", "l", "v1"},
		{"docker", "volume", "create", "v2"},
		{"docker", "volume", "rm", "--force", "v1"},
		{"docker", "volume", "create", "--label", "l", "v1"},
		{"docker", "run", "x"},
	} {
		if _, err := x(context.Background(), nil, argv...); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"docker volume create --label l v1", "docker volume create v2", "docker volume rm --force v1", "docker volume create --label l v1", "docker run x"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q", ran)
	}
}
