package workspace

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// GitImage is the helper's git image, pinned by digest (alpine/git 2.54.0,
// multi-arch index).
const GitImage = "alpine/git:2.54.0@sha256:ac6c828f15d82775d204d3d75112e1d34af8945da80ccf922713c9891ba68e7a"

// Where the volumes are mounted. The repo volume sits at the same path in
// every container, so the alternates of the agents' clones resolve in the
// helper too.
const (
	RepoPath = "/repo"
	RunsPath = "/runs"
)

// askpassScript writes git's askpass into the throwaway container and then
// runs its arguments. The askpass answers with the token from the container's
// environment; Bitbucket needs the username x-token-auth, the other forges
// take any (as today's askpass.sh). It answers only when the address in git's
// question, https://host:port or https://user@host:port, is the repository's
// (GIT_TOKEN_HOST, see tokenFlags): git also asks for a host it was redirected
// to (decision 2026-12-25-git-token-own-host).
const askpassScript = `cat > /tmp/askpass <<'EOF' && chmod 700 /tmp/askpass && exec "$@"
#!/bin/sh
asker=${1#*\'}
asker=${asker%\'*}
host=${asker#*://}
answer=x-token-auth
case "$1" in Password*) answer="$GIT_TOKEN" host=${host#*@} ;; esac
address=$(printf '%s' "${asker%%://*}://$host" | tr A-Z a-z)
address=${address%:443}
if [ "$address" != "$GIT_TOKEN_HOST" ]; then
  printf '%s\n' "$GIT_TOKEN_HOST sent git to $address, which asks for the git token. The token goes only to the repository's own host, so it was not sent. If the repository has moved, change the repository's address in the runner to the new one." >&2
  exit 1
fi
printf '%s\n' "$answer"
EOF
`

// tokenFlags are the docker run flags of a container whose git signs in to
// repository, with askpassScript: the token by name, so its value travels in
// the docker command's environment, and the one address that gets it, written
// as the askpass writes the one that asks: lower case, without the port 443.
func tokenFlags(repository string) []string {
	address := "" // of no repository: matches nothing
	if u, err := url.Parse(repository); err == nil {
		address = strings.TrimSuffix(strings.ToLower((&url.URL{Scheme: u.Scheme, Host: u.Host}).String()), ":443")
	}
	return []string{"-e", "GIT_TOKEN", "-e", "GIT_TOKEN_HOST=" + address, "-e", "GIT_ASKPASS=/tmp/askpass"}
}

// Exec runs argv with env added to the runner's environment and returns its
// standard output. A command that ran and failed returns an error with an
// ExitCode method, as *exec.ExitError. It is the one seam for every docker
// and git command line.
type Exec func(ctx context.Context, env []string, argv ...string) (string, error)

// OutputWait is how long RunCommand, and environment's compose commands, wait
// for the output to close once the command was killed or has exited: a child it left behind may keep it open.
const OutputWait = 5 * time.Second

// RunCommand is the real Exec. Standard error goes only into the error, so
// docker's pull progress never mixes into git's output. A failed command
// returns a *CommandError, as does one whose output stays open for
// OutputWait after it ended.
func RunCommand(ctx context.Context, env []string, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = OutputWait
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &CommandError{Argv: argv, Err: err, Output: tail(redact.String(stdout.String()+stderr.String()), 2000)} // redacted before the cut (CLR-578)
	}
	return stdout.String(), nil
}

// CommandError is a command that failed: its whole argv and error on the
// first line, for the log, and the end of its output, git's or docker's own
// reason, on the lines after.
type CommandError struct {
	Argv   []string
	Err    error
	Output string // the tail of standard output and error
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s: %v\n%s", strings.Join(e.Argv, " "), e.Err, e.Output)
}

func (e *CommandError) Unwrap() error { return e.Err }

// Command is the argv shortened to what it ran: "git fetch" for git in the
// git image, else the leading words, such as "docker volume create".
func (e *CommandError) Command() string {
	if i := slices.Index(e.Argv, GitImage); i > 0 {
		rest := e.Argv[i+1:]
		j := slices.Index(rest, "git")      // the helper's sh -c <askpass> sh git <args>
		if j >= 0 || e.Argv[i-1] == "git" { // or the agent side's --entrypoint git
			for k := j + 1; k < len(rest); k++ {
				switch a := rest[k]; {
				case a == "-C" || a == "-c":
					k++ // and its value
				case !strings.HasPrefix(a, "-"):
					return "git " + a
				}
			}
		}
	}
	n := 0
	for n < len(e.Argv) && (n == 0 || !strings.HasPrefix(e.Argv[n], "-")) {
		n++
	}
	return strings.Join(e.Argv[:n], " ")
}

// OnceVolumes is x, except that it runs each "docker volume create" once:
// a volume it made is there for the rest of the process, unless a "docker
// volume rm" through it removed it. Every use of a volume creates it first,
// so this saves a docker command per use.
func OnceVolumes(x Exec) Exec {
	var mu sync.Mutex
	made := map[string]bool{}
	return func(ctx context.Context, env []string, argv ...string) (string, error) {
		volume := len(argv) > 3 && argv[0] == "docker" && argv[1] == "volume"
		create, name := volume && argv[2] == "create", argv[len(argv)-1]
		mu.Lock()
		done := create && made[name]
		mu.Unlock()
		if done {
			return name + "\n", nil
		}
		out, err := x(ctx, env, argv...)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case create && err == nil:
			made[name] = true
		case volume && argv[2] == "rm":
			for _, n := range argv[3:] {
				delete(made, n)
			}
		}
		return out, err
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// Docker is the Workspace of the Docker environments, with git in containers.
// This file holds the helper side (decision 2026-11-05-runner-rewrite-details
// point 12): the only container that gets the git token, which owns the
// project's clone in the repo volume, fetches into it and pushes from it.
type Docker struct {
	Project    string // project key, in volume names and labels
	Repository string // the configured repository URL, the only remote
	Token      string // the git token; reaches only the helper's environment
	Exec       Exec
	Logger     *slog.Logger // retries of git network calls; nil means slog.Default()

	// repoMu lets one fetch or push write the bare clone at a time: a
	// project's team runs and Project Manager runs share it (CLR-194), and
	// git refuses a ref lock another git holds.
	repoMu sync.Mutex

	// isolated caches, per clone dir, whether the clone's marker says it is
	// isolated (isolatedMarker); a dir not in it is looked up.
	isoMu    sync.Mutex
	isolated map[string]bool
}

// Fetch makes the project's repo volume and bare clone if missing and
// mirrors the remote's branches into it.
func (d *Docker) Fetch(ctx context.Context) error {
	d.repoMu.Lock()
	defer d.repoMu.Unlock()
	labels := d.labels("")
	if err := d.run(ctx, nil, append(append([]string{"docker", "volume", "create"}, labels...), d.volume("repo"))...); err != nil {
		return err
	}
	argv := append(append([]string{"docker", "run", "--rm"}, labels...),
		"--network", "none", "-v", d.volume("repo")+":"+RepoPath, "--entrypoint", "sh", GitImage, "-c", initRepoScript, "sh", RepoPath)
	if err := d.run(ctx, nil, argv...); err != nil {
		return err
	}
	// The URL is given on every fetch and push, never stored as a remote, so
	// a changed repository can't leave the token going to the old one, and
	// no FETCH_HEAD keeps it where the agents read the repo volume.
	return d.helper(ctx, labels, true, "", "-C", RepoPath, "fetch", "--prune", "--quiet", "--no-tags", "--no-write-fetch-head", d.Repository, "+refs/heads/*:refs/heads/*")
}

// InitBase pushes one empty root commit, "Initial commit" by the runner, to
// base when the forge's repository has no branch at all, as the merges, the
// CI files guard and the pull request all need base (decision
// 2026-12-07-empty-repository). It never makes a base in a repository with
// branches. A push refused because someone pushed base meanwhile is fine.
func (d *Docker) InitBase(ctx context.Context, base string) (bool, error) {
	heads, err := d.heads(ctx)
	switch {
	case err != nil:
		return false, err
	case slices.Contains(heads, base):
		return false, nil
	case len(heads) > 0:
		return false, fmt.Errorf("the base branch %s does not exist in the repository; push it, or set another base branch on the project in Cinderline", base)
	}
	if err := d.Fetch(ctx); err != nil { // makes the bare clone the commit is made in
		return false, err
	}
	d.repoMu.Lock()
	defer d.repoMu.Unlock()
	labels := d.labels("")
	tree, err := d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "hash-object", "-t", "tree", "-w", "/dev/null")
	if err != nil {
		return false, err
	}
	commit, err := d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "-c", "user.name="+runnerName, "-c", "user.email="+Email,
		"commit-tree", "-m", "Initial commit", strings.TrimSpace(tree))
	if err != nil {
		return false, err
	}
	// No "+" and no --force: a base someone pushed meanwhile stays.
	err = d.helper(ctx, labels, true, "", "-C", RepoPath, "push", "--quiet", d.Repository, strings.TrimSpace(commit)+":refs/heads/"+base)
	if err == nil {
		return true, nil
	}
	if heads, herr := d.heads(ctx); herr == nil && slices.Contains(heads, base) {
		return false, nil
	}
	return false, fmt.Errorf("the repository is empty and the forge refused the runner's first commit to %s; if %s is protected, push a first commit to it yourself: %w", base, base, err)
}

// heads lists the names of the forge's branches.
func (d *Docker) heads(ctx context.Context) ([]string, error) {
	out, err := d.helperOutput(ctx, d.labels(""), true, "", "ls-remote", "--heads", d.Repository)
	var names []string
	for line := range strings.Lines(out) {
		if _, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			names = append(names, strings.TrimPrefix(ref, "refs/heads/"))
		}
	}
	return names, err
}

// initRepoScript makes the bare clone at $1 if missing and removes the
// FETCH_HEAD an older runner's fetch left, which names the forge's URL: an
// agent never gets it (CL decision 2026-11-25-forge-off-limits-for-agents).
// It also removes the locks and temporary object files a killed git left
// (CLR-612): on a left maintenance.lock git skips every later clean-up without
// a word. Only after an hour, as a container that outlived its docker command
// may still use them. No ref's name ends in .lock; one may start with tmp_.
const initRepoScript = `git init --quiet --bare "$1" && rm -f -- "$1/FETCH_HEAD" &&
{ find "$1" -type f -mmin +60 \( -name '*.lock' -o -path "$1/objects/*" -name 'tmp_*' \) -delete || true; }`

// gcConfig is for every git command of the helper (CLR-612). A fetch may start
// git's clean-up of the bare clone: it runs before git exits, as the container
// ends with git and would kill one in the background. It never deletes an
// object: the agents' clones borrow them (clone --shared), also those no ref
// here names any more.
var gcConfig = []string{"-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false", "-c", "gc.pruneExpire=never"}

// Push fetches branch from the agent's clone at dir, the only one mounted,
// read-only and without the token, into the helper's clone, scans the
// branch's commits for secrets, then pushes it from there. No git runs
// inside the agent's clone with the token, so its hooks and config can't
// run with it or redirect it.
// It returns what the scan found; a secret the runner knows stops the push
// with ErrSecret, and CI files changed against base that are not as at
// allowed stop it with a *CIFilesError. Either way the clone stays as it is.
// A push the forge refuses because its branch has commits the clone lacks
// is a *DivergedError (app decision 2026-12-02-diverged-branch-choices).
// A clone whose HEAD is not at branch's commit is an *OffBranchError.
// Its error has the code and values of its sentence (text.Of).
func (d *Docker) Push(ctx context.Context, dir, branch, base, allowed string) ([]Secret, error) {
	return d.coded(branch)(d.push(ctx, dir, branch, base, allowed, branch, "", false))
}

// PushTo is Push onto the branch to, forced with a lease on the commit lease
// when that is set, to carry out a person's choice for a diverged branch
// (app decision 2026-12-02-diverged-branch-choices). Onto the clone's own
// branch it pushes no head whose files hold conflict markers: a
// *DivergedError that lists them. A lease that no longer holds is a
// *DivergedError of the forge's new head.
func (d *Docker) PushTo(ctx context.Context, dir, branch, base, allowed, to, lease string) ([]Secret, error) {
	return d.coded(branch)(d.push(ctx, dir, branch, base, allowed, to, lease, to == branch))
}

// coded gives a push's error the code and values of its sentence.
func (d *Docker) coded(branch string) func([]Secret, error) ([]Secret, error) {
	return func(found []Secret, err error) ([]Secret, error) {
		var ci *CIFilesError
		switch {
		case err == nil:
		case errors.Is(err, ErrSecret):
			err = text.Wrap(err, "secret_in_branch", text.Values{"branch": branch, "found": describe(found)})
		case errors.As(err, &ci):
			err = text.Wrap(err, "ci_files_in_branch", text.Values{"branch": branch, "files": strings.Join(ci.Paths, ", ")})
		default: // git's own words are the error
			err = text.Wrap(err, "push_failed", text.Values{"branch": branch, "error": err.Error()})
		}
		return found, err
	}
}

// push pushes the clone's branch onto to; markers refuses a head with
// conflict markers.
func (d *Docker) push(ctx context.Context, dir, branch, base, allowed, to, lease string, markers bool) ([]Secret, error) {
	if err := checkDir(dir); err != nil {
		return nil, fmt.Errorf("push %s: %w", branch, err)
	}
	if lease != "" && !hash.MatchString(lease) {
		return nil, fmt.Errorf("push %s: the lease %q is not a commit", branch, lease)
	}
	if base == "" {
		return nil, fmt.Errorf("push %s: no base branch to check its CI files against", branch)
	}
	// A push onto another branch, a rescue, saves what branch holds wherever HEAD is.
	tip, err := d.tip(ctx, dir, branch, to == branch)
	if err != nil {
		return nil, err
	}
	labels := d.labels(strings.TrimPrefix(branch, name.Name+"/"))
	scratch := "refs/push/" + branch
	d.repoMu.Lock()
	defer d.repoMu.Unlock()
	if err := d.fetchFromClone(ctx, labels, dir, "+"+tip+":"+scratch); err != nil {
		return nil, err
	}
	// shortcut: the whole log is held in memory, fine for an agent's
	// commits; stream it if a run ever commits hundreds of megabytes.
	log, err := d.helperOutput(ctx, labels, false, "", scanArgs(scratch, branch)...)
	if err != nil {
		return nil, err
	}
	found := scan(log)
	if hasKnown(found) {
		return found, fmt.Errorf("push %s: %w: %s", branch, ErrSecret, describe(found))
	}
	files, err := d.ciFiles(ctx, labels, base, scratch, allowed)
	if err != nil {
		return found, err
	}
	if len(files) > 0 {
		head, err := d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "rev-parse", "--verify", scratch+"^{commit}")
		if err != nil {
			return found, err
		}
		return found, &CIFilesError{Branch: branch, Commit: strings.TrimSpace(head), Paths: files}
	}
	if markers {
		if files, err := d.markers(ctx, labels, scratch); err != nil {
			return found, err
		} else if len(files) > 0 {
			return found, d.refuseMarkers(ctx, labels, branch, scratch)
		}
	}
	// No "+" and no --force: a retry after a push whose answer got lost is
	// "up to date", never a force push (CLR-220). Only a person's choice
	// forces, and only over the forge commit they saw.
	args := []string{"-C", RepoPath, "push", "--quiet"}
	if lease != "" {
		args = append(args, "--force-with-lease=refs/heads/"+to+":"+lease)
	}
	if err := d.helper(ctx, labels, true, "", append(args, d.Repository, scratch+":refs/heads/"+to)...); err != nil {
		if to == branch {
			err = d.diverged(ctx, labels, branch, scratch, err)
		}
		return found, err
	}
	if to != branch {
		return found, nil
	}
	// Record what was pushed in the clone so "ahead of the remote" is exact
	// without a fetch (decision 2026-11-07-publish-resilience); after a hit,
	// the agent squashes its unpushed commits onto it.
	_, err = d.git(ctx, dir, "update-ref", "refs/remotes/origin/"+branch, "refs/heads/"+branch)
	return found, err
}

// OffBranchError is a push refused because the clone's HEAD is not at the
// commit of Branch, the one pushed: the agent left it on the branch On, or
// detached (""), and what the runner committed and reports is there (CLR-574).
type OffBranchError struct{ Branch, On string }

func (e *OffBranchError) Error() string {
	return fmt.Sprintf("the issue's clone is on %s, not %s, so nothing was pushed", cmp.Or(e.On, "a detached HEAD"), e.Branch)
}

// tip is the commit of the clone's branch, as git reads it with only the
// clone's own mounts; with atHead an *OffBranchError unless HEAD is at it.
// It compares commits, not names: on another branch at the same commit, the
// push carries all of HEAD's work.
func (d *Docker) tip(ctx context.Context, dir, branch string, atHead bool) (string, error) {
	args := []string{"for-each-ref", "--format=%(objectname)"}
	if atHead {
		args = append(args, "--points-at", "HEAD")
	}
	out, err := d.git(ctx, dir, append(args, "refs/heads/"+branch)...)
	if err != nil {
		return "", err
	}
	if c := strings.TrimSpace(out); hash.MatchString(c) {
		return c, nil
	}
	if !atHead {
		return "", fmt.Errorf("the issue's clone has no branch %s", branch)
	}
	on, err := d.git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if _, err := ExitedZero(err); err != nil { // exit 1: detached
		return "", err
	}
	return "", &OffBranchError{Branch: branch, On: strings.TrimSpace(on)}
}

// fetchFromClone fetches specs from the agent's clone at dir into the
// helper's clone. The agent writes the clone's .git, so a ref or alternate in
// it may point at another run's clone or branch (CLR-579): the helper mounts
// no other clone, and each spec's source is a commit hash read with the
// clone's own mounts, never a ref name, which could be a link into the repo
// volume, mounted here but not for an entry of a comparison.
// A commit named in the clone's .git/shallow and missing here makes git skip
// its ref and exit 0, so each target is read back: an error unless it holds
// the commit asked for (CLR-602). The caller holds repoMu.
func (d *Docker) fetchFromClone(ctx context.Context, labels []string, dir string, specs ...string) error {
	// The clone belongs to the agent's UID, so git needs it named safe; only
	// that exact path.
	if err := d.helper(ctx, labels, false, dir, append([]string{"-c", "safe.directory=" + dir, "-C", RepoPath, "fetch", "--quiet", "--no-tags", dir}, specs...)...); err != nil {
		return err
	}
	args := []string{"-C", RepoPath, "for-each-ref", "--format=%(objectname):%(refname)"}
	for _, s := range specs {
		_, to, _ := strings.Cut(s, ":")
		args = append(args, to)
	}
	out, err := d.helperOutput(ctx, labels, false, "", args...)
	if err != nil {
		return err
	}
	got := strings.Fields(out)
	for _, s := range specs {
		if s = strings.TrimPrefix(s, "+"); !slices.Contains(got, s) {
			commit, to, _ := strings.Cut(s, ":")
			return fmt.Errorf("git fetched nothing to %s: commit %s of the issue's clone did not arrive, which happens when the clone's .git/shallow names a commit that was never pushed", to, commit)
		}
	}
	return nil
}

// helper runs git with args in a throwaway helper container with the repo
// volume, and the clone at dir read-only unless dir is "". Only with token
// does the container get the token, by name: its value travels in the docker
// command's environment, never in argv. A command with the token is one that
// needs the network, and is retried on a transient network error.
func (d *Docker) helper(ctx context.Context, labels []string, token bool, dir string, args ...string) error {
	_, err := d.helperOutput(ctx, labels, token, dir, args...)
	return err
}

// helperOutput is helper, returning git's standard output.
func (d *Docker) helperOutput(ctx context.Context, labels []string, token bool, dir string, args ...string) (string, error) {
	argv := append([]string{"docker", "run", "--rm"}, labels...)
	var env []string
	if token {
		argv = append(argv, tokenFlags(d.Repository)...)
		env = []string{"GIT_TOKEN=" + d.Token}
	}
	argv = append(argv, "-e", "GIT_TERMINAL_PROMPT=0", "-v", d.volume("repo")+":"+RepoPath)
	if dir != "" {
		argv = append(argv, "--mount", cloneMount(d.Project, dir)+",readonly")
	}
	argv = append(argv, "--entrypoint", "sh", GitImage, "-c", askpassScript, "sh", "git")
	argv = append(append(argv, gcConfig...), args...)
	if !token {
		return d.Exec(ctx, env, argv...)
	}
	log := cmp.Or(d.Logger, slog.Default())
	return retryNetwork(ctx, log, d.Project, func() (string, error) { return d.Exec(ctx, env, argv...) })
}

func (d *Docker) run(ctx context.Context, env []string, argv ...string) error {
	_, err := d.Exec(ctx, env, argv...)
	return err
}

// runsVolume makes sure the project's runs volume exists.
func (d *Docker) runsVolume(ctx context.Context) error {
	return d.run(ctx, nil, append(append([]string{"docker", "volume", "create"}, d.labels("")...), d.volume("runs"))...)
}

// volume is the name of the project's volume of the given kind.
func (d *Docker) volume(kind string) string { return Volume(d.Project, kind) }

// Volume is the name of a project's volume of the given kind: repo, runs,
// or state for the clients' sessions and config dirs.
func Volume(project, kind string) string {
	return name.Name + "-" + project + "-" + kind
}

// CloneMounts mounts the clone dir (RunsPath/<REF>) of an agent's or a
// check's container, and of the runner's own git in the clone, and the repo volume its alternates point at read-only;
// an isolated clone has no alternates and gets no repo volume (decision
// 2026-12-15-comparison-entries point 7). Only the issue's own folder of
// the runs volume, at the same path, so an agent cannot write another
// issue's clone (CLR-207); volume-subpath needs Docker Engine 26 (decision
// 2026-11-19-docker-26). volume-nocopy, or Docker gives an empty clone
// folder the image's root-owned mount point and git cannot write it (CLR-451).
func CloneMounts(project, dir string, isolated bool) ([]string, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	runs := []string{"--mount", cloneMount(project, dir)}
	if isolated {
		return runs, nil
	}
	return append([]string{"-v", Volume(project, "repo") + ":" + RepoPath + ":ro"}, runs...), nil
}

// cloneMount is the --mount value of only the clone dir of the runs volume.
func cloneMount(project, dir string) string {
	return "type=volume,src=" + Volume(project, "runs") + ",dst=" + dir + ",volume-subpath=" + path.Base(dir) + ",volume-nocopy"
}

func (d *Docker) labels(issue string) []string { return Labels(d.Project, issue) }

// ProjectLabel is the label every container, network and volume the runner
// creates carries; recovery finds stale ones by it (review item 9).
func ProjectLabel(project string) string { return name.Name + ".project=" + project }

// Labels are the --label flags for what the runner creates: the project, and
// the issue when there is one.
func Labels(project, issue string) []string {
	l := []string{"--label", ProjectLabel(project)}
	if issue != "" {
		l = append(l, "--label", name.Name+".issue="+issue)
	}
	return l
}

// The agent side (decision 2026-11-05-runner-rewrite-details point 12): one
// clone per issue at /runs/<REF> in the runs volume, sharing the helper's
// objects through alternates. Its git runs in a container without the token
// and without a network, as the agent's user.

var _ Workspace = (*Docker)(nil)

// AgentUser is the user agent containers and the agent side's git run as,
// so the agent can write everything git writes in its clone (as uid 1000
// in today's runner image).
const AgentUser = "1000:1000"

// gitConfig is the runner's own git configuration passed to every agent-side
// git invocation, on the command line or through GIT_CONFIG_KEY_* env vars.
// The list stays here, so both forms derive from the same source.
var gitConfig = [][2]string{
	{"safe.directory", RepoPath},
	{"core.autocrlf", "false"},
	{"core.fileMode", "true"},
	{"core.hooksPath", "/dev/null"},
	{"core.fsmonitor", "false"}, // also for git in a submodule, which gets the command line's config
	{"user.name", runnerName},
	{"user.email", Email},
}

// runnerName is the name of the runner's own commits.
const runnerName = name.Name + " runner"

// Email is the address of every commit the runner and its agents make:
// cinderline-runner@ the host the runner runs on (CLR-196). A host without a
// name gives localhost, so git always gets an address.
var Email = name.Name + "-runner@" + hostname()

func hostname() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "localhost"
}

var (
	// IssueRef is what an issue ref must look like before it goes into a
	// path or a Docker name.
	IssueRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	hash     = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	commit   = regexp.MustCompile(`^[0-9a-f]{7,64}$`) // a full or abbreviated hash
)

// checkDir refuses anything but a clone directly under the runs volume.
func checkDir(dir string) error {
	if path.Clean(dir) != dir || path.Dir(dir) != RunsPath || !IssueRef.MatchString(path.Base(dir)) {
		return fmt.Errorf("%q is not a clone under %s", dir, RunsPath)
	}
	return nil
}

// Prepare fetches, then makes a fresh clone for branch (always
// cinderline/<REF>), continuing the remote branch if a run pushed one, else
// starting from start, or base's tip when start is "". A clone left from
// before is removed, as today's runner does with old worktrees; a paused run
// keeps its clone by not preparing, and callers commit and push what the old
// clone holds first (CSR-180). With isolate the clone is isolatedClone's.
func (d *Docker) Prepare(ctx context.Context, branch, base, start string, isolate bool) (string, string, error) {
	if start != "" && !commit.MatchString(start) {
		return "", "", fmt.Errorf("prepare: %q is not a commit hash", start)
	}
	dir, err := d.fetchFor(ctx, branch)
	if err != nil {
		return "", "", err
	}
	clone := d.clone
	if isolate {
		clone = d.isolatedClone
	}
	from, err := clone(ctx, dir, branch, base, start)
	if err != nil {
		return "", "", err
	}
	return dir, from, nil
}

// Refresh fetches, then brings the clone left from before to where Prepare's
// fresh clone would be, in one container: on the same start, without
// untracked or ignored files and without other branches, tags or stash. A
// clone that is missing, not a git repository, or fails to refresh for any
// reason is replaced by a fresh one, as Prepare does. Only for a clone that
// is only read (CLR-411): what it holds is discarded.
func (d *Docker) Refresh(ctx context.Context, branch, base string) (string, error) {
	dir, err := d.fetchFor(ctx, branch)
	if err != nil {
		return "", err
	}
	if err := d.refresh(ctx, dir, branch, base); err != nil {
		cmp.Or(d.Logger, slog.Default()).Info("clone not refreshed, cloning afresh", "project", d.Project, "issue", path.Base(dir), "err", err)
		if _, err := d.clone(ctx, dir, branch, base, ""); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// fetchFor checks branch, fetches and makes the runs volume, and returns
// the dir of branch's clone.
func (d *Docker) fetchFor(ctx context.Context, branch string) (string, error) {
	ref, ok := strings.CutPrefix(branch, name.Name+"/")
	if !ok || !IssueRef.MatchString(ref) {
		return "", fmt.Errorf("prepare: %q is not a branch %s/<REF>", branch, name.Name)
	}
	if err := d.Fetch(ctx); err != nil {
		return "", err
	}
	if err := d.runsVolume(ctx); err != nil {
		return "", err
	}
	return RunsPath + "/" + ref, nil
}

// clone replaces dir with a fresh clone on branch: the remote branch if a
// run pushed one, else a new branch from start, or base's tip when start is
// "", and returns the full hash a new branch started from; "" when it
// continued the remote branch. A start the repository lacks is the coded
// error start_commit_missing, and no clone is left.
func (d *Docker) clone(ctx context.Context, dir, branch, base, start string) (string, error) {
	if err := d.emptyDir(ctx, dir, false); err != nil {
		return "", err
	}
	if _, err := d.git(ctx, dir, "clone", "--quiet", "--shared", "--no-checkout", RepoPath, "."); err != nil {
		return "", err
	}
	from := "origin/" + branch
	if ok, err := d.succeeds(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/"+from); err != nil {
		return "", err
	} else if ok {
		if _, err := d.git(ctx, dir, "checkout", "--quiet", "--no-track", "-B", branch, from); err != nil {
			return "", fmt.Errorf("prepare %s from %s: %w", branch, from, err)
		}
		return "", nil
	}
	from = cmp.Or(start, "origin/"+base)
	out, err := d.git(ctx, dir, "rev-parse", "--verify", "--quiet", from+"^{commit}")
	if found, ferr := ExitedZero(err); !found && ferr == nil && start != "" {
		if err := d.Remove(ctx, dir); err != nil {
			cmp.Or(d.Logger, slog.Default()).Warn("clone without its start commit not removed", "project", d.Project, "issue", path.Base(dir), "err", err)
		}
		return "", startMissing(start)
	}
	if err != nil {
		return "", fmt.Errorf("prepare %s from %s: %w", branch, from, err)
	}
	full := strings.TrimSpace(out)
	if _, err := d.git(ctx, dir, "checkout", "--quiet", "--no-track", "-B", branch, full); err != nil {
		return "", fmt.Errorf("prepare %s from %s: %w", branch, from, err)
	}
	return full, nil
}

// startMissing is the coded error of a start commit the repository lacks.
func startMissing(start string) error {
	return text.Wrap(fmt.Errorf("the repository has no commit %s, the start commit of the comparison", start),
		"start_commit_missing", text.Values{"commit": start})
}

// emptyDir replaces dir with an empty folder the agent's user owns, and
// marks it isolated or not (isolatedMarker). The volume's root belongs to
// root, so root makes it. An isolated clone's marker is made before its
// folder and a shared one's removed after it, so a clone without alternates
// is never left unmarked.
func (d *Docker) emptyDir(ctx context.Context, dir string, isolated bool) error {
	flag := ""
	if isolated {
		flag = "1"
	}
	argv := append(append([]string{"docker", "run", "--rm"}, d.labels(path.Base(dir))...),
		"--network", "none", "-v", d.volume("runs")+":"+RunsPath, "--entrypoint", "sh", GitImage,
		"-c", `if [ "$3" ]; then mkdir -p -- "${2%/*}" && : > "$2"; fi && rm -rf -- "$1" && mkdir -- "$1" && chown `+AgentUser+` -- "$1" && { [ "$3" ] || rm -f -- "$2"; }`,
		"sh", dir, isolatedMarker(dir), flag)
	err := d.run(ctx, nil, argv...)
	d.knowIsolated(dir, isolated, err == nil)
	return err
}

// isolatedMarker is the file that says the clone at dir is isolated
// (decision 2026-12-16-runner-git-in-clones): in the runs volume's root,
// which belongs to root and which no agent's container mounts, so no agent
// can make or remove it. The runner's git in an isolated clone gets no repo
// volume. A clone made before the marker has none and gets it, as before.
func isolatedMarker(dir string) string { return RunsPath + "/.isolated/" + path.Base(dir) }

// knowIsolated caches whether dir is isolated; with known false it forgets
// it, so the next use looks it up.
func (d *Docker) knowIsolated(dir string, isolated, known bool) {
	d.isoMu.Lock()
	defer d.isoMu.Unlock()
	if d.isolated == nil {
		d.isolated = map[string]bool{}
	}
	if known {
		d.isolated[dir] = isolated
	} else {
		delete(d.isolated, dir)
	}
}

// isIsolated reports whether the clone at dir is isolated: from the cache,
// else from its marker, once per dir and process.
func (d *Docker) isIsolated(ctx context.Context, dir string) (bool, error) {
	d.isoMu.Lock()
	isolated, ok := d.isolated[dir]
	d.isoMu.Unlock()
	if ok {
		return isolated, nil
	}
	_, err := d.runsShell(ctx, path.Base(dir), `test -e "$1"`, isolatedMarker(dir))
	isolated, err = ExitedZero(err)
	if err != nil {
		return false, err
	}
	d.knowIsolated(dir, isolated, true)
	return isolated, nil
}

// isolatedClone is clone for an entry of a comparison (decision
// 2026-12-15-comparison-entries point 7): a repository of its own with the
// history of one commit only, so no other run's branch is in it. That is
// the remote branch's head, kept as origin/<branch>, when a run pushed one;
// else the new branch starts from start, or base's tip when start is "",
// which is kept as origin/<base>: to the entry the base is where it
// started, and a clone without unpushed work is not stranded.
func (d *Docker) isolatedClone(ctx context.Context, dir, branch, base, start string) (string, error) {
	labels := d.labels(path.Base(dir))
	head, err := d.repoCommit(ctx, labels, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if head != "" {
		return "", d.checkoutFresh(ctx, dir, branch, head, "refs/remotes/origin/"+branch)
	}
	from := cmp.Or(start, "refs/heads/"+base)
	full, err := d.repoCommit(ctx, labels, from)
	switch {
	case err != nil:
		return "", fmt.Errorf("prepare %s from %s: %w", branch, from, err)
	case full == "" && start != "":
		return "", startMissing(start)
	case full == "":
		return "", fmt.Errorf("prepare %s: the repository has no %s", branch, from)
	}
	return full, d.checkoutFresh(ctx, dir, branch, full, "refs/remotes/origin/"+base)
}

// checkoutFresh makes dir a fresh clone with only commit, under ref, and
// checks branch out on it.
func (d *Docker) checkoutFresh(ctx context.Context, dir, branch, commit, ref string) error {
	if err := d.freshClone(ctx, dir, [2]string{ref, commit}); err != nil {
		return err
	}
	_, err := d.git(ctx, dir, "checkout", "--quiet", "--no-track", "-B", branch, commit)
	return err
}

// freshClone replaces dir with a new, isolated repository that holds only
// refs, each a ref and the full hash of a commit of the helper's clone with
// its history: no alternates and no remote, so no other ref or object of
// the bare clone is in it, and its containers need no repo volume. For an
// entry's clone and the judge's checkout of a comparison.
func (d *Docker) freshClone(ctx context.Context, dir string, refs ...[2]string) error {
	if err := d.emptyDir(ctx, dir, true); err != nil {
		return err
	}
	if _, err := d.git(ctx, dir, "init", "--quiet"); err != nil {
		return err
	}
	commits := make([]string, len(refs))
	for i, r := range refs {
		commits[i] = r[1]
	}
	if err := d.fetchObjects(ctx, dir, commits...); err != nil {
		return err
	}
	for _, r := range refs {
		// No reflog: nothing in the clone names the bare clone.
		if _, err := d.git(ctx, dir, "-c", "core.logAllRefUpdates=false", "update-ref", r[0], r[1]); err != nil {
			return err
		}
	}
	return nil
}

// objectsScript fetches the commits $3... with their history from the bare
// clone at $2 into the objects of the clone at $1, through a throwaway
// repository of its own: no config, ref or attribute of the clone is read
// while the repo volume is mounted. A commit's full hash is fetched whether
// a branch names it or not (git's protocol v2). No gc or maintenance: they
// would see only the throwaway's refs and could prune the clone's objects.
const objectsScript = `dir=$1 repo=$2 && shift 2 && t=$(mktemp -d) && git init --quiet --bare "$t" &&
GIT_OBJECT_DIRECTORY="$dir/.git/objects" git -C "$t" -c gc.auto=0 -c maintenance.auto=false fetch --quiet --no-tags --no-write-fetch-head "$repo" "$@"
s=$?; rm -rf -- "$t"; exit $s`

// fetchObjects runs objectsScript as the agent's user, without token or
// network, with the repo volume read-only and only dir's folder of the runs
// volume (decision 2026-12-16-runner-git-in-clones): the one runner command
// in an isolated clone that needs the repo volume.
func (d *Docker) fetchObjects(ctx context.Context, dir string, commits ...string) error {
	mounts, err := CloneMounts(d.Project, dir, false)
	if err != nil {
		return err
	}
	argv := append([]string{"docker", "run", "--rm"}, d.labels(path.Base(dir))...)
	argv = append(argv, "--network", "none", "--user", AgentUser)
	argv = append(append(append(argv, gitConfigEnv()...), mounts...),
		"--entrypoint", "sh", GitImage, "-c", objectsScript, "sh", dir, RepoPath)
	for i, c := range commits {
		argv = append(argv, "+"+c+":refs/fetched/"+strconv.Itoa(i))
	}
	return d.run(ctx, nil, argv...)
}

// Entry is an entry a judge of a comparison reviews: the neutral branch
// name it gets in the judge's checkout and its real branch.
type Entry struct{ Name, Branch string }

// JudgeStart is the branch a judge's checkout is on: the start commit.
const JudgeStart = "start"

// entryName is what an entry's neutral name must look like before it
// becomes a branch.
var entryName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// entryScript prints, for each branch $3... of the bare clone at $1, one
// commit on $2 with the branch head's files, or "-" when the branch is
// missing. Every commit has the same author, committer, date and message,
// so git tells the entries apart by their files only.
const entryScript = `export GIT_AUTHOR_NAME=Entry GIT_AUTHOR_EMAIL=entry@localhost GIT_AUTHOR_DATE=2000-01-01T00:00:00Z
export GIT_COMMITTER_NAME=Entry GIT_COMMITTER_EMAIL=entry@localhost GIT_COMMITTER_DATE=2000-01-01T00:00:00Z
repo=$1 start=$2
shift 2
for b; do
  if tree=$(git -C "$repo" rev-parse --verify --quiet "refs/heads/$b^{tree}"); then
    git -C "$repo" commit-tree -p "$start" -m Entry "$tree" || exit
  else
    echo -
  fi
done`

// Judge fetches, then makes branch's clone a judge's checkout of a
// comparison (decision 2026-12-15-comparison-entries point 8): a repository
// of its own on JudgeStart at start, with one branch per entry under its
// neutral name, one commit on start with the files of the entry's branch
// head, and nothing else: no other ref, no remote, no alternates, no
// object of the entries' own history. Its containers need no repo volume.
// An entry whose branch the forge lacks is an error that names its neutral
// name only; the log names the branch.
func (d *Docker) Judge(ctx context.Context, branch, start string, entries []Entry) (string, error) {
	if !commit.MatchString(start) {
		return "", fmt.Errorf("judge: %q is not a commit hash", start)
	}
	seen := map[string]bool{JudgeStart: true}
	for _, e := range entries {
		ref, ok := strings.CutPrefix(e.Branch, name.Name+"/")
		if !entryName.MatchString(e.Name) || seen[e.Name] || !ok || !IssueRef.MatchString(ref) {
			return "", fmt.Errorf("judge: entry %q has no neutral name of its own or no run branch", e.Name)
		}
		seen[e.Name] = true
	}
	dir, err := d.fetchFor(ctx, branch)
	if err != nil {
		return "", err
	}
	labels := d.labels(path.Base(dir))
	full, err := d.repoCommit(ctx, labels, start)
	switch {
	case err != nil:
		return "", err
	case full == "":
		return "", startMissing(start)
	}
	argv := append([]string{"docker", "run", "--rm"}, labels...)
	argv = append(argv, "--network", "none", "-v", d.volume("repo")+":"+RepoPath, "--entrypoint", "sh", GitImage, "-c", entryScript, "sh", RepoPath, full)
	for _, e := range entries {
		argv = append(argv, e.Branch)
	}
	d.repoMu.Lock() // it writes the commits' objects into the bare clone
	out, err := d.Exec(ctx, nil, argv...)
	d.repoMu.Unlock()
	log := cmp.Or(d.Logger, slog.Default()).With("project", d.Project, "issue", path.Base(dir))
	if err != nil { // its argv names the real branches, so only the log gets it
		log.Warn("entry commits not made", "err", err)
		return "", errors.New("judge: the entries' commits could not be made")
	}
	commits := strings.Fields(out)
	if len(commits) != len(entries) {
		return "", fmt.Errorf("judge: %d commits made for %d entries", len(commits), len(entries))
	}
	refs := [][2]string{{"refs/heads/" + JudgeStart, full}}
	for i, c := range commits {
		if !hash.MatchString(c) {
			log.Warn("entry branch not on the forge", "entry", entries[i].Name, "branch", entries[i].Branch)
			return "", fmt.Errorf("the forge has no branch for %s, an entry of the comparison", entries[i].Name)
		}
		refs = append(refs, [2]string{"refs/heads/" + entries[i].Name, c})
	}
	if err := d.freshClone(ctx, dir, refs...); err != nil {
		return "", err
	}
	_, err = d.git(ctx, dir, "checkout", "--quiet", JudgeStart)
	return dir, err
}

// repoCommit resolves rev to a full commit hash in the helper's clone,
// without token or network; "": there is no such commit.
func (d *Docker) repoCommit(ctx context.Context, labels []string, rev string) (string, error) {
	out, err := d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if ok, err := ExitedZero(err); !ok {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// refreshScript brings the clone in the working directory to $1, started
// as clone does: from origin/$1 if the remote has it, else origin/$2. The
// last line deletes every branch but $1, every tag and the stash.
const refreshScript = cleanConfig + `git fetch --quiet --prune --no-tags --recurse-submodules=no ` + RepoPath + ` '+refs/heads/*:refs/remotes/origin/*' &&
start="origin/$1" && { git rev-parse --verify --quiet "refs/remotes/$start" >/dev/null || start="origin/$2"; } &&
git checkout --quiet --force --no-track -B "$1" "$start" &&
git reset --quiet --hard &&
git clean -ffdxq &&
git for-each-ref --format='delete %(refname)' refs/heads refs/tags refs/stash | grep -vxF "delete refs/heads/$1" | git update-ref --stdin`

// refresh runs refreshScript as the agent's user, without token or
// network, with only the clone's own folder of the runs volume, as an
// agent's container has: config the agent wrote in the clone (a
// core.worktree, say) can then reach no other issue's clone.
func (d *Docker) refresh(ctx context.Context, dir, branch, base string) error {
	mounts, err := CloneMounts(d.Project, dir, false)
	if err != nil {
		return err
	}
	argv := append([]string{"docker", "run", "--rm"}, d.labels(path.Base(dir))...)
	argv = append(argv, "--network", "none", "--user", AgentUser)
	argv = append(append(append(argv, gitConfigEnv()...), mounts...),
		"-w", dir, "--entrypoint", "sh", GitImage, "-c", refreshScript, "sh", branch, base)
	return d.run(ctx, nil, argv...)
}

// cleanConfig starts every shell script the runner runs git in a clone
// with, ending in && (decision 2026-12-16-runner-git-in-clones): it removes
// from the clone's .git/config, which the agent can write, every key that
// makes git run a command or read other config (cleanKeys), and refuses a
// .git that is no folder or shares another's config (a gitfile, a
// commondir). The image's system and global config are off, so the
// clone's config is then the only one with keys of its own. A folder
// without .git is left to git, as for a clone not made yet. Config of a
// repository nested in the clone is not cleaned: git status and add run
// git in a submodule there, which may run what it plants, in a container
// no stronger than the agent's own (the same mounts, user and no network).
const cleanConfig = `{ if [ -e .git ]; then
  if [ ! -d .git ] || [ -e .git/commondir ]; then echo ".git is not the clone's own repository" >&2; exit 128; fi
  if [ -e .git/config ]; then
    keys=$(git config --file .git/config --name-only --list) || exit 128
    printf '%s\n' "$keys" | grep -iE '` + cleanKeys + `' | sort -u | while IFS= read -r k; do git config --file .git/config --unset-all "$k" || exit; done || exit 128
  fi
fi; } &&
`

// cleanKeys are the config keys cleanConfig removes, as an extended regular
// expression on git's lower-case names: commands git may run (fsmonitor,
// filters, diff and merge drivers, pagers, editors, signing programs,
// credential helpers, config hooks, ssh, askpass, alternate refs), other
// config pulled in (include, includeIf, a worktree's config), and what makes
// a fetch from a path run something (url rewrites, protocols, remote
// programs) or recurse into submodules.
const cleanKeys = `^(include|includeif|alias|credential|filter|gpg|hook|pager|protocol|url|uploadpack|receivepack|difftool|mergetool)\.|` +
	`^core\.(fsmonitor|sshcommand|pager|editor|askpass|gitproxy|alternaterefscommand)$|` +
	`^diff\.external$|^diff\..+\.(command|textconv)$|^merge\..+\.driver$|` +
	`^(commit|tag|push)\.gpgsign$|^sequence\.editor$|^extensions\.worktreeconfig$|` +
	`^remote\..+\.(uploadpack|receivepack|vcs)$|^submodule\.recurse$`

// gitConfigEnv is gitConfig as environment flags for a container that runs
// git from a script, with the image's system and global config ignored and
// lazy fetch off: a missing object in a clone with a promisor remote makes
// git fetch it, running remote.<name>.uploadpack, a command the agent can
// plant (decision 2026-12-16-runner-git-no-lazy-fetch).
func gitConfigEnv() []string {
	env := []string{"-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_NO_LAZY_FETCH=1", "-e", "GIT_CONFIG_COUNT=" + strconv.Itoa(len(gitConfig))}
	for i, kv := range gitConfig {
		env = append(env, "-e", "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+kv[0], "-e", "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+kv[1])
	}
	return env
}

// Identity is the git environment that makes author the author and
// committer of a commit, with the runner's Email, never a person's address
// (CSR-169). An empty author is none.
func Identity(author string) []string {
	if author == "" {
		return nil
	}
	return []string{"GIT_AUTHOR_NAME=" + author, "GIT_AUTHOR_EMAIL=" + Email, "GIT_COMMITTER_NAME=" + author, "GIT_COMMITTER_EMAIL=" + Email}
}

// Commit commits everything in the clone as author, without hooks. A merge
// with unresolved files is undone first: add would mark them as resolved,
// conflict markers and all. A repository inside the clone is committed as
// normal files (nestedAsFiles).
func (d *Docker) Commit(ctx context.Context, dir, author, message string) (bool, error) {
	if err := d.clearLocks(ctx, dir); err != nil {
		return false, err
	}
	if err := d.undoUnresolved(ctx, dir); err != nil {
		return false, err
	}
	if err := d.nestedAsFiles(ctx, dir); err != nil {
		return false, err
	}
	if _, err := d.git(ctx, dir, "add", "--all"); err != nil {
		return false, err
	}
	if same, err := d.succeeds(ctx, dir, "diff", "--cached", "--quiet"); same || err != nil {
		return false, err
	}
	_, err := d.gitAs(ctx, dir, author, "commit", "--quiet", "--no-verify", "-m", message)
	return err == nil, err
}

// locksScript removes git's lock files from the clone in the working
// directory and prints them: the index's, HEAD's and the like in .git itself,
// a ref's next to it. No ref's own name can end in .lock.
const locksScript = `find .git -maxdepth 1 -type f -name '*.lock' -print -exec rm -f -- {} + &&
find .git/refs -type f -name '*.lock' -print -exec rm -f -- {} +`

// clearLocks removes the locks a git that was killed left in the clone, by a
// stopped turn say: every later git that writes there would fail on them
// (CLR-582). The runner has one run or pass at a time on an issue, but a turn's
// container it could not remove may still run and hold a lock that is in use,
// so while a running container of the issue mounts the runs volume the locks stay.
func (d *Docker) clearLocks(ctx context.Context, dir string) error {
	issue := path.Base(dir)
	labels := d.labels(issue)
	log := cmp.Or(d.Logger, slog.Default()).With("project", d.Project, "issue", issue)
	running, err := d.Exec(ctx, nil, "docker", "ps", "--quiet", "--filter", "label="+labels[1], "--filter", "label="+labels[3], "--filter", "volume="+d.volume("runs"))
	if err != nil {
		return err
	}
	if ids := strings.Fields(running); len(ids) > 0 {
		log.Warn("a container still runs on the clone, so git locks in it are left", "containers", ids)
		return nil
	}
	out, err := d.cloneShell(ctx, dir, locksScript)
	if locks := strings.Fields(out); len(locks) > 0 {
		log.Warn("git locks left in the clone removed", "locks", locks)
	}
	return err
}

// cloneShell runs script in the clone as the agent's user, with args as
// $1..., without network and with only the clone's folder mounted.
func (d *Docker) cloneShell(ctx context.Context, dir, script string, args ...string) (string, error) {
	mounts, err := CloneMounts(d.Project, dir, true)
	if err != nil {
		return "", err
	}
	argv := append([]string{"docker", "run", "--rm"}, d.labels(path.Base(dir))...)
	argv = append(append(argv, "--network", "none", "--user", AgentUser), mounts...)
	argv = append(argv, "-w", dir, "--entrypoint", "sh", GitImage, "-c", script, "sh")
	return d.Exec(ctx, nil, append(argv, args...)...)
}

// undoUnresolved aborts a merge in progress that has unmerged files, so the
// next merge meets the conflict again. What the merge left alone keeps its
// uncommitted changes; the partial resolution is lost. Unmerged files of a
// rebase, cherry-pick or stash are an error: undoing those could lose work.
func (d *Docker) undoUnresolved(ctx context.Context, dir string) error {
	files, err := d.unmerged(ctx, dir)
	if len(files) == 0 || err != nil {
		return err
	}
	merging, err := d.merging(ctx, dir)
	if err != nil {
		return err
	}
	if !merging {
		return fmt.Errorf("nothing committed: a rebase, cherry-pick or stash in the clone left unresolved conflicts in %q", files)
	}
	// The abort refuses a file the merge staged and the agent edited after
	// that; staging the edit (--again: only files staged already) lets it go.
	if _, err := d.git(ctx, dir, "update-index", "--add", "--remove", "--again"); err != nil {
		return err
	}
	if _, err := d.git(ctx, dir, "merge", "--abort"); err != nil {
		return err
	}
	cmp.Or(d.Logger, slog.Default()).Warn("unresolved merge undone", "project", d.Project, "issue", path.Base(dir), "conflicts", files)
	return nil
}

// unmerged lists the files with an unresolved conflict. It asks for no
// submodule's own changes: git would run git status in each, with that
// repository's config, which the agent can write.
func (d *Docker) unmerged(ctx context.Context, dir string) ([]string, error) {
	out, err := d.git(ctx, dir, "diff", "-z", "--name-only", "--diff-filter=U", "--ignore-submodules=dirty")
	if out == "" || err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

// merging reports whether a merge is in progress.
func (d *Docker) merging(ctx context.Context, dir string) (bool, error) {
	return d.succeeds(ctx, dir, "rev-parse", "--verify", "--quiet", "MERGE_HEAD")
}

// MergeBase fetches into the helper's clone and from there into the agent's,
// then merges the base as author. A conflicted merge is aborted. An isolated
// clone fetches base's head only.
func (d *Docker) MergeBase(ctx context.Context, dir, base, author string, isolate bool) ([]string, error) {
	if err := d.fetchClone(ctx, dir, base, isolate); err != nil {
		return nil, err
	}
	_, err := d.gitAs(ctx, dir, author, "merge", "--quiet", "--no-edit", "origin/"+base)
	merged, mergeErr := ExitedZero(err)
	if merged || mergeErr != nil {
		return nil, mergeErr
	}
	files, err := d.unmerged(ctx, dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("merge origin/%s failed without conflicts", base)
	}
	if _, err := d.git(ctx, dir, "merge", "--abort"); err != nil {
		return nil, err
	}
	return files, nil
}

// fetchClone fetches into the helper's clone and from there into the
// agent's remote branches. An isolated clone, by isolate or by its marker,
// gets branch's head only, by its hash, so no other branch's ref or object
// enters it (decision 2026-12-15-comparison-entries point 7); none when the
// remote lacks branch. Its objects come through fetchObjects, so the runner's
// git in it needs no repo volume (decision 2026-12-16-runner-git-in-clones).
func (d *Docker) fetchClone(ctx context.Context, dir, branch string, isolate bool) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	marked, err := d.isIsolated(ctx, dir)
	if err != nil {
		return err
	}
	if err := d.Fetch(ctx); err != nil {
		return err
	}
	if isolate || marked {
		head, err := d.repoCommit(ctx, d.labels(path.Base(dir)), "refs/heads/"+branch)
		if head == "" || err != nil {
			return err
		}
		if err := d.fetchObjects(ctx, dir, head); err != nil {
			return err
		}
		_, err = d.git(ctx, dir, "update-ref", "refs/remotes/origin/"+branch, head)
		return err
	}
	// From the path, never the clone's remote, which the agent can change.
	_, err = d.git(ctx, dir, "fetch", "--quiet", "--prune", "--no-tags", "--recurse-submodules=no", RepoPath, "+refs/heads/*:refs/remotes/origin/*")
	return err
}

// InBase fetches like MergeBase, then merges base into HEAD with merge-tree,
// which writes a tree but no commit, and compares that tree with base's.
// A conflicting merge (exit 1) is not in base.
func (d *Docker) InBase(ctx context.Context, dir, base string) (bool, error) {
	if err := d.fetchClone(ctx, dir, base, false); err != nil {
		return false, err
	}
	merged, err := d.git(ctx, dir, "merge-tree", "--write-tree", "HEAD", rev(base))
	if clean, err := ExitedZero(err); !clean || err != nil {
		return false, err
	}
	tree, err := d.git(ctx, dir, "rev-parse", rev(base)+"^{tree}")
	return err == nil && strings.TrimSpace(merged) == strings.TrimSpace(tree), err
}

// IsAncestor reports whether ancestor is an ancestor of descendant.
func (d *Docker) IsAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	return d.succeeds(ctx, dir, "merge-base", "--is-ancestor", rev(ancestor), rev(descendant))
}

// SameTree compares the trees of HEAD and base's remote branch with
// plumbing, so no diff setting of the clone's applies.
func (d *Docker) SameTree(ctx context.Context, dir, base string) (bool, error) {
	return d.succeeds(ctx, dir, "diff-tree", "--quiet", rev(base), "HEAD")
}

// rev is HEAD or a commit as given, and any other name the remote's branch.
func rev(s string) string {
	if s == "HEAD" || hash.MatchString(s) {
		return s
	}
	return "refs/remotes/origin/" + s
}

// Clean reports whether git status shows nothing and no merge is in progress.
func (d *Docker) Clean(ctx context.Context, dir string) (bool, error) {
	if out, err := d.git(ctx, dir, "status", "--porcelain"); out != "" || err != nil {
		return false, err
	}
	merging, err := d.merging(ctx, dir)
	return !merging && err == nil, err
}

// Changed is the head moved since head, or the clone not Clean.
func (d *Docker) Changed(ctx context.Context, dir, head string) (bool, error) {
	now, err := d.Head(ctx, dir)
	if now != head || err != nil {
		return err == nil, err
	}
	clean, err := d.Clean(ctx, dir)
	return !clean && err == nil, err
}

// ConflictMarkers greps files for a line starting with a conflict marker.
func (d *Docker) ConflictMarkers(ctx context.Context, dir string, files []string) (bool, error) {
	if len(files) == 0 {
		return false, nil
	}
	return d.succeeds(ctx, dir, append([]string{"grep", "-q", "-e", "^<<<<<<< ", "-e", "^>>>>>>> ", "--"}, files...)...)
}

// Reset moves the branch back to commit, which also ends a merge in
// progress, and removes untracked files: everything was committed before the
// merge, so they are the resolver's. -ff: a repository it left too, whose
// files the next Commit would otherwise take.
func (d *Docker) Reset(ctx context.Context, dir, commit string) error {
	if !hash.MatchString(commit) {
		return fmt.Errorf("reset: %q is not a commit", commit)
	}
	if err := d.clearLocks(ctx, dir); err != nil { // the resolver may have been stopped
		return err
	}
	if _, err := d.git(ctx, dir, "reset", "--quiet", "--hard", commit); err != nil {
		return err
	}
	_, err := d.git(ctx, dir, "clean", "-ffdq")
	return err
}

// Head returns the commit HEAD is on.
func (d *Docker) Head(ctx context.Context, dir string) (string, error) {
	out, err := d.git(ctx, dir, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// Diff resolves start and counts what HEAD changed since it, as git diff
// --shortstat does with its default rename detection (-M), and its commits
// since it. Plumbing and --numstat, so no diff setting of the clone's and
// no locale applies.
func (d *Docker) Diff(ctx context.Context, dir, start string) (Diff, error) {
	if !commit.MatchString(start) {
		return Diff{}, fmt.Errorf("diff: %q is not a commit hash", start)
	}
	out, err := d.git(ctx, dir, "rev-parse", "--verify", "--quiet", start+"^{commit}")
	if err != nil {
		return Diff{}, err
	}
	df := Diff{Start: strings.TrimSpace(out)}
	if out, err = d.git(ctx, dir, "diff-tree", "-r", "-M", "--numstat", df.Start, "HEAD"); err != nil {
		return Diff{}, err
	}
	for line := range strings.Lines(out) {
		// "<added>\t<deleted>\t<path>", "-" for both of a binary file.
		added, rest, _ := strings.Cut(line, "\t")
		deleted, _, _ := strings.Cut(rest, "\t")
		ins, _ := strconv.Atoi(added)
		del, _ := strconv.Atoi(deleted)
		df.Files, df.Insertions, df.Deletions = df.Files+1, df.Insertions+ins, df.Deletions+del
	}
	if out, err = d.git(ctx, dir, "rev-list", "--count", df.Start+"..HEAD"); err != nil {
		return Diff{}, err
	}
	df.Commits, err = strconv.Atoi(strings.TrimSpace(out))
	return df, err
}

// ChangedFiles brings HEAD's commit into the helper's clone, as a push does,
// and compares it there: base's branch is there as fetched, and no ref,
// config or replacement of the clone's applies.
func (d *Docker) ChangedFiles(ctx context.Context, dir, base string) (string, []string, error) {
	head, err := d.Head(ctx, dir)
	if err != nil {
		return "", nil, err
	}
	if !hash.MatchString(head) {
		return "", nil, fmt.Errorf("changed files: HEAD is %q, not a commit", head)
	}
	issue := path.Base(dir)
	labels := d.labels(issue)
	d.repoMu.Lock()
	defer d.repoMu.Unlock()
	if err := d.fetchFromClone(ctx, labels, dir, "+"+head+":refs/check/"+issue); err != nil {
		return "", nil, err
	}
	out, err := d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "merge-base", "refs/heads/"+base, head)
	if err != nil {
		return "", nil, err
	}
	from := strings.TrimSpace(out)
	// -z: names as they are, unquoted; --no-renames: both sides of a rename.
	out, err = d.helperOutput(ctx, labels, false, "", "-C", RepoPath, "diff-tree", "-r", "-z", "--name-only", "--no-renames", from, head)
	if err != nil || out == "" {
		return from, nil, err
	}
	return from, strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

// Log returns git log --oneline of the commits not on the remote's base.
func (d *Docker) Log(ctx context.Context, dir, base string) (string, error) {
	out, err := d.git(ctx, dir, "log", "--oneline", rev(base)+"..HEAD")
	return strings.TrimSpace(out), err
}

// succeeds runs git and reports whether it exited 0; exit 1 is "no", any
// other failure an error.
func (d *Docker) succeeds(ctx context.Context, dir string, args ...string) (bool, error) {
	_, err := d.git(ctx, dir, args...)
	return ExitedZero(err)
}

// ExitedZero reports whether a command exited 0, from its error: exit 1, as
// of git or test saying no, is false without an error; any other failure
// is the error.
func ExitedZero(err error) (bool, error) {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// git runs git with args in the clone at dir, in a container with no token
// and no network that mounts what the agent's own container does
// (CloneMounts): only the clone's folder, and the repo volume read-only
// unless the clone is isolated (decision 2026-12-16-runner-git-in-clones).
// cleanConfig runs first. The runner's own config is given on the command
// line, which wins over the clone's, and the image's system and global
// config are ignored, so the host's never applies. Hooks are off: the git
// image lacks the project's toolchain, and the agent can write them.
func (d *Docker) git(ctx context.Context, dir string, args ...string) (string, error) {
	return d.gitAs(ctx, dir, "", args...)
}

// gitAs is git with author as the author and committer of what it commits;
// empty leaves gitConfig's. Lazy fetch is off, as in gitConfigEnv.
func (d *Docker) gitAs(ctx context.Context, dir, author string, args ...string) (string, error) {
	if err := checkDir(dir); err != nil {
		return "", err
	}
	isolated, err := d.isIsolated(ctx, dir)
	if err != nil {
		return "", err
	}
	mounts, err := CloneMounts(d.Project, dir, isolated)
	if err != nil {
		return "", err
	}
	argv := append([]string{"docker", "run", "--rm"}, d.labels(path.Base(dir))...)
	for _, kv := range Identity(author) {
		argv = append(argv, "-e", kv)
	}
	argv = append(argv, "--network", "none", "--user", AgentUser,
		"-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_NO_LAZY_FETCH=1")
	argv = append(append(argv, mounts...), "-w", dir, "--entrypoint", "sh", GitImage, "-c", cleanConfig+`exec "$@"`, "sh", "git")
	for _, kv := range gitConfig {
		argv = append(argv, "-c", kv[0]+"="+kv[1])
	}
	return d.Exec(ctx, nil, append(argv, args...)...)
}

// Stranded lists clones whose HEAD has commits that no remote branch has
// (decision 2026-11-07-publish-resilience), whichever branch they are on
// and a detached HEAD too (CLR-458): the branch name, empty when detached.
// A clone that failed before its checkout has an unborn HEAD, on which
// branch --contains fails; rev-list counts no commits in it, so it is not
// listed (CLR-492). A clone git cannot read has no count and is listed.
// That count includes side branches, tags and stashes, so the check on HEAD
// stays: a push never carries those, SaveBranches keeps the side branches
// (Willem, answer A on CLR-492).
// One docker run loops over every directory under /runs, checking with git
// symbolic-ref and branch -r. It runs no cleanConfig, so lazy fetch is off
// in its container (decision 2026-12-16-runner-git-no-lazy-fetch): branch -r
// --contains walks history, and a missing object would otherwise make git
// run a clone's planted remote.<name>.uploadpack.
func (d *Docker) Stranded(ctx context.Context) ([]Clone, error) {
	if err := d.runsVolume(ctx); err != nil {
		return nil, err
	}
	script := `for d in /runs/*/; do
  [ -d "$d" ] || continue
  [ -e "$d/.git" ] || continue
  branch=$(git -C "$d" symbolic-ref --quiet --short HEAD 2>/dev/null)
  n=$(git -C "$d" rev-list --count --all --not --remotes 2>/dev/null); [ "$n" = 0 ] && continue
  if git -C "$d" branch -r --contains HEAD 2>/dev/null | grep -q .; then
    continue
  fi
  printf '%s\t%s\n' "${d%/}" "$branch"
done`
	argv := append([]string{"docker", "run", "--rm"}, d.labels("")...)
	argv = append(argv, "--network", "none", "--user", AgentUser)
	argv = append(append(argv, gitConfigEnv()...),
		"-v", d.volume("repo")+":"+RepoPath+":ro", "-v", d.volume("runs")+":"+RunsPath,
		"--entrypoint", "sh", GitImage, "-c", script)
	out, err := d.Exec(ctx, nil, argv...)
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	// Trim the last newline only: a detached HEAD's line ends in the tab
	// with no branch after it (CLR-458).
	var clones []Clone
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		dir, branch, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("stranded: cannot parse %q", line)
		}
		clones = append(clones, Clone{Dir: dir, Branch: branch})
	}
	return clones, nil
}

// SaveBranches saves each branch as refs/kept/<REF>/<branch>/<commit> in the
// helper's clone, never on the forge (decision
// 2026-12-22-side-branches-saved). The commit is in the name so a later
// clone's branch of the same name replaces nothing. Tags and stashes are not
// saved. Reading the branches needs no commit on HEAD, so a half-made clone,
// which has none, gives none (CLR-492).
func (d *Docker) SaveBranches(ctx context.Context, dir string) ([]string, error) {
	out, err := d.git(ctx, dir, "for-each-ref", "--format=%(HEAD) %(objectname) %(refname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	ref := path.Base(dir)
	var tips [][2]string // commit, ref
	var args []string
	not := []string{"--not", "--remotes"}
	for line := range strings.Lines(out) {
		head, rest := line[:1], strings.Fields(line[1:])
		if len(rest) != 2 {
			return nil, fmt.Errorf("save branches: cannot parse %q", line)
		}
		if head == "*" && rest[1] == "refs/heads/"+name.Name+"/"+ref {
			not = append(not, rest[0]) // the caller's to push, or in the base
			continue
		}
		tips, args = append(tips, [2]string(rest)), append(args, rest[0])
	}
	if len(tips) == 0 {
		return nil, nil
	}
	// Remote branches hold a commit with all of its history, so a branch has
	// unsaved commits only when its last one is unsaved.
	if out, err = d.git(ctx, dir, append(append([]string{"rev-list"}, args...), not...)...); err != nil {
		return nil, err
	}
	unsaved := strings.Fields(out)
	var saved, specs []string
	for _, t := range tips {
		if slices.Contains(unsaved, t[0]) {
			to := "refs/kept/" + ref + "/" + strings.TrimPrefix(t[1], "refs/heads/") + "/" + t[0]
			saved, specs = append(saved, to), append(specs, t[0]+":"+to)
		}
	}
	if len(saved) == 0 {
		return nil, nil
	}
	d.repoMu.Lock()
	defer d.repoMu.Unlock()
	if err := d.fetchFromClone(ctx, d.labels(ref), dir, specs...); err != nil {
		return nil, err
	}
	return saved, nil
}

// behindScript lists the branches under refs/heads/$2/ of the helper's clone
// that are neither merged into $1 nor hold $1's head. A missing $1 fails.
const behindScript = `git -C ` + RepoPath + ` rev-parse --verify --quiet "$1" >/dev/null || exit 3
for b in $(git -C ` + RepoPath + ` for-each-ref --format='%(refname)' "refs/heads/$2/"); do
  git -C ` + RepoPath + ` merge-base --is-ancestor "$b" "$1" && continue
  git -C ` + RepoPath + ` merge-base --is-ancestor "$1" "$b" && continue
  echo "${b#refs/heads/}"
done`

// Behind fetches, then asks the helper's clone in one container without
// token or network, with the repo volume read-only.
func (d *Docker) Behind(ctx context.Context, base string) ([]string, error) {
	if err := d.Fetch(ctx); err != nil {
		return nil, err
	}
	argv := append([]string{"docker", "run", "--rm"}, d.labels("")...)
	argv = append(argv, "--network", "none", "-v", d.volume("repo")+":"+RepoPath+":ro",
		"--entrypoint", "sh", GitImage, "-c", behindScript, "sh", "refs/heads/"+base, name.Name)
	out, err := d.Exec(ctx, nil, argv...)
	return strings.Fields(out), err
}

// Conflicts merges with merge-tree in the helper's clone, which writes
// objects but no commit or ref. The merge reads the branch's .gitattributes,
// as MergeBase's does in a checkout: a bare repository reads none by itself,
// and a file with merge=union would then conflict.
func (d *Docker) Conflicts(ctx context.Context, branch, base string) ([]string, error) {
	if err := d.Fetch(ctx); err != nil {
		return nil, err
	}
	ours := "refs/heads/" + branch
	out, mergeErr := d.helperOutput(ctx, d.labels(""), false, "", "-C", RepoPath, "-c", "attr.tree="+ours,
		"merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", ours, "refs/heads/"+base)
	if clean, err := ExitedZero(mergeErr); clean || err != nil {
		return nil, err
	}
	// The tree, then each file. Exit 1 without files is no conflict: git
	// gives it for a missing branch too.
	_, files, _ := strings.Cut(strings.TrimSuffix(out, "\x00"), "\x00")
	if files == "" {
		return nil, mergeErr
	}
	return strings.Split(files, "\x00"), nil
}

// HighestTicket reads the branches and the base's titles in the helper's
// clone and matches them here, so no key the app sent gets into a command.
func (d *Docker) HighestTicket(ctx context.Context, base string, keys []string) (int64, error) {
	if err := d.Fetch(ctx); err != nil {
		return 0, err
	}
	git := func(args ...string) (string, error) {
		return d.helperOutput(ctx, d.labels(""), false, "", append([]string{"-C", RepoPath}, args...)...)
	}
	branches, err := git("for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/")
	if err != nil || strings.TrimSpace(branches) == "" {
		return 0, err // an empty repository has no base to read either
	}
	titles, err := git("log", "--format=%s", "refs/heads/"+base, "--")
	if err != nil {
		return 0, err
	}
	var quoted []string
	for _, k := range keys {
		quoted = append(quoted, regexp.QuoteMeta(k))
	}
	// The number ends where no letter, digit, - or _ follows: CL-12abc is no ticket.
	ticket, err := regexp.Compile(`^(?:` + strings.Join(quoted, "|") + `)-([0-9]+)(?:[^\p{L}\p{N}_-]|$)`)
	if err != nil {
		return 0, err
	}
	var highest int64
	count := func(s string) {
		if m := ticket.FindStringSubmatch(s); m != nil {
			// Digits that do not fit are no ticket number: the app would refuse the whole poll.
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				highest = max(highest, n)
			}
		}
	}
	for b := range strings.Lines(branches) {
		if ref, ok := strings.CutPrefix(b, name.Name+"/"); ok {
			count(strings.TrimSpace(ref))
		}
	}
	for t := range strings.Lines(titles) {
		count(t)
	}
	return highest, nil
}

// runsShell runs script as root in a throwaway container with the runs
// volume and no network, with args as $1...; root, as the volume's root
// belongs to root.
func (d *Docker) runsShell(ctx context.Context, issue, script string, args ...string) (string, error) {
	labels := d.labels(issue)
	if err := d.runsVolume(ctx); err != nil {
		return "", err
	}
	argv := append([]string{"docker", "run", "--rm"}, labels...)
	argv = append(argv, "--network", "none", "-v", d.volume("runs")+":"+RunsPath, "--entrypoint", "sh", GitImage, "-c", script, "sh")
	return d.Exec(ctx, nil, append(argv, args...)...)
}

// List lists the folders under the runs volume whose name is an issue ref.
func (d *Docker) List(ctx context.Context) ([]string, error) {
	out, err := d.runsShell(ctx, "", `for d in /runs/*/; do [ -d "$d" ] && echo "${d%/}"; done; true`)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, dir := range strings.Fields(out) {
		if checkDir(dir) == nil {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// Exists reports whether dir is a clone, without running git in it.
func (d *Docker) Exists(ctx context.Context, dir string) (bool, error) {
	if err := checkDir(dir); err != nil {
		return false, err
	}
	_, err := d.runsShell(ctx, path.Base(dir), `test -d "$1/.git"`, dir)
	return ExitedZero(err)
}

// Folder checks and makes the folder as root in the runs volume, without git.
func (d *Docker) Folder(ctx context.Context, dir string, keep bool) (bool, error) {
	if err := checkDir(dir); err != nil {
		return false, fmt.Errorf("folder: %w", err)
	}
	if keep {
		_, err := d.runsShell(ctx, path.Base(dir), `test -d "$1"`, dir)
		if kept, err := ExitedZero(err); kept || err != nil {
			return kept, err
		}
	} else if err := d.runsVolume(ctx); err != nil { // with its labels, before emptyDir's mount
		return false, err
	}
	return false, d.emptyDir(ctx, dir, false)
}

// FastForward brings a clean clone up to the remote's branch, which a person
// may have pushed to since the clone's last run. A remote branch that is
// gone leaves the clone as it is; a clone that is not clean, or a branch that
// cannot fast-forward, is an error and the clone stays as it was. An
// isolated clone fetches its own branch only.
func (d *Docker) FastForward(ctx context.Context, dir, branch string, isolate bool) error {
	if clean, err := d.Clean(ctx, dir); err != nil {
		return err
	} else if !clean {
		return errors.New("the clone has uncommitted changes")
	}
	if err := d.fetchClone(ctx, dir, branch, isolate); err != nil {
		return err
	}
	if ok, err := d.succeeds(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); !ok || err != nil {
		return err
	}
	_, err := d.git(ctx, dir, "merge", "--quiet", "--ff-only", "origin/"+branch)
	return err
}

// Remove deletes the clone at dir; one that is gone already is no error.
func (d *Docker) Remove(ctx context.Context, dir string) error {
	if err := checkDir(dir); err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	_, err := d.runsShell(ctx, path.Base(dir), `rm -rf -- "$1" && rm -f -- "$2"`, dir, isolatedMarker(dir))
	d.knowIsolated(dir, false, err == nil)
	return err
}

// Free returns the bytes available on the filesystem that holds the runs
// volume: Docker's, where the state volume is too.
func (d *Docker) Free(ctx context.Context) (int64, error) {
	out, err := d.runsShell(ctx, "", `df -Pk "$1"`, RunsPath)
	if err != nil {
		return 0, err
	}
	return ParseDF(out)
}

// ParseDF reads the available KiB from df -Pk's last line, in bytes.
func ParseDF(out string) (int64, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(lines) < 2 || len(f) < 4 {
		return 0, fmt.Errorf("free space: cannot parse %q", out)
	}
	kb, err := strconv.ParseInt(f[3], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("free space: cannot parse %q", out)
	}
	return kb * 1024, nil
}
