package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// fakeLoops replaces the project loop: a loop held with hold has a run in
// flight until it is released, and then, like every loop, runs until it is
// drained or stopped. A stop during the run cuts it.
type fakeLoops struct {
	mu     sync.Mutex
	starts map[string][][]string            // by project key: each loop's environment allowlist
	skills map[string][]config.AllowedSkill // by project key: the last loop's allow_skills
	held   map[string]chan struct{}         // by project key: the next loop's run ends when it is closed
	drop   map[string]bool                  // by project key: the last loop's DiscardTranscripts
	proj   map[string]*run.Project          // by project key: the last loop's project, whose Current is its newest version
	cut    []string                         // the projects whose run a stop cut
	keyOf  map[*cinderline.Client]string    // each loop's client, by its project key
	left   []string                         // the projects that sent a leaving poll, in order
}

func useFakeLoops(t *testing.T) *fakeLoops {
	t.Helper()
	f := &fakeLoops{starts: map[string][][]string{}, skills: map[string][]config.AllowedSkill{}, drop: map[string]bool{}, proj: map[string]*run.Project{}, held: map[string]chan struct{}{}, keyOf: map[*cinderline.Client]string{}}
	old, oldLeave := runLoop, leavePoll
	leavePoll = func(c *cinderline.Client, _ context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.left = append(f.left, f.keyOf[c])
		return nil
	}
	runLoop = func(p *run.Project, ctx context.Context, c *cinderline.Client, drain <-chan struct{}) {
		key := p.Config.Key
		f.mu.Lock()
		f.keyOf[c] = key
		f.starts[key] = append(f.starts[key], p.Env.(*environment.Docker).Allow)
		f.skills[key] = p.AllowSkills
		f.drop[key] = p.DiscardTranscripts
		f.proj[key] = p
		release := f.held[key]
		delete(f.held, key)
		f.mu.Unlock()
		if release != nil {
			select {
			case <-release:
			case <-ctx.Done():
				f.mu.Lock()
				f.cut = append(f.cut, key)
				f.mu.Unlock()
				return
			}
		}
		select {
		case <-ctx.Done():
		case <-drain:
		}
	}
	t.Cleanup(func() { runLoop, leavePoll = old, oldLeave }) // after the daemon's own cleanup, which stops it
	return f
}

// hold gives the next loop of project key a run in flight; closing the channel ends it.
func (f *fakeLoops) hold(key string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{})
	f.held[key] = ch
	return ch
}

// of is the allowlists of project key's loops so far, in order.
func (f *fakeLoops) of(key string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts[key])
}

// current is the newest version of project key's last loop's project (run.Project.Renew).
func (f *fakeLoops) current(key string) *run.Project {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.proj[key].Current()
}

// allow is the environment allowlist of the newest version of key's last loop's project.
func (f *fakeLoops) allow(key string) []string {
	return f.current(key).Env.(*environment.Docker).Allow
}

func (f *fakeLoops) cuts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cut)
}

// leaves is the projects that sent a leaving poll so far, sorted.
func (f *fakeLoops) leaves() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(slices.Values(f.left))
}

func saveConfig(t *testing.T, p config.Paths, allow []string, projects ...config.Project) {
	t.Helper()
	if err := (&config.Config{AllowHosts: allow, Projects: projects}).Save(p.File); err != nil {
		t.Fatal(err)
	}
}

// rolling sets up projects with tokens on a fake loop, A with a run in flight.
func rolling(t *testing.T, keys ...string) (*fakeLoops, config.Paths, []config.Project, chan struct{}) {
	t.Helper()
	keyring.MockInit()
	f := useFakeLoops(t)
	p := paths(t)
	var projects []config.Project
	for _, k := range keys {
		pr := project("https://"+k+".example.com", k)
		setToken(t, p, pr)
		projects = append(projects, pr)
	}
	return f, p, projects, f.hold("A")
}

func last(l [][]string) []string { return l[len(l)-1] }

// Decision 2026-12-09-reload-in-place: a reload that changes no project's
// loop restarts none, busy or idle, and gives each the new config; an added
// project starts, and the process keeps running.
func TestReloadInPlace(t *testing.T) {
	f, p, pr, release := rolling(t, "A", "B", "C")
	defer close(release)
	saveConfig(t, p, nil, pr[0], pr[1])
	c, done := start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })

	const host = "new.example.com:443"
	saveConfig(t, p, []string{host}, pr...)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "C to start", func() bool { return len(f.of("C")) == 1 })
	for _, k := range []string{"A", "B", "C"} {
		if got := f.allow(k); !slices.Contains(got, host) {
			t.Errorf("%s's allowlist %q, want %s", k, got, host)
		}
	}
	// The run in flight keeps the version it started with.
	if got := last(f.of("A")); slices.Contains(got, host) {
		t.Errorf("A's first version's allowlist %q changed", got)
	}
	if m := status(t, c); m["A"].Draining || m["B"].Draining || m["C"].Draining {
		t.Errorf("status %+v, want none draining", m)
	}
	time.Sleep(50 * time.Millisecond) // a restart would show by now
	if a, b := len(f.of("A")), len(f.of("B")); a != 1 || b != 1 {
		t.Errorf("A started %d and B %d times, want once each", a, b)
	}
	if cut := f.cuts(); len(cut) != 0 {
		t.Errorf("runs cut: %v", cut)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned %v after a reload", err)
	default:
	}
	// CLR-376: the process and its id stay, so no project leaves.
	if l := f.leaves(); len(l) != 0 {
		t.Errorf("leaving polls of %v after a reload", l)
	}
}

// Decision 2026-12-09-reload-in-place: a change of one project's repository
// drains that project's loop only: it starts again with the new repository
// once its run has finished, and the others keep their loops and take jobs.
func TestRepositoryChangeDrainsOnlyThatProject(t *testing.T) {
	f, p, pr, release := rolling(t, "A", "B")
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	moved := pr[0]
	moved.Repository = "https://git.example.com/moved"
	saveConfig(t, p, nil, moved, pr[1])
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if m := status(t, c); !m["A"].Draining || m["B"].Draining {
		t.Errorf("status %+v, want only A draining", m)
	}
	close(release)
	waitFor(t, "A to restart", func() bool { return len(f.of("A")) == 2 })
	if got := f.current("A").Config.Repository; got != moved.Repository {
		t.Errorf("A's repository after its restart %q, want %q", got, moved.Repository)
	}
	waitFor(t, "A not draining", func() bool { return !status(t, c)["A"].Draining })
	if n := len(f.of("B")); n != 1 {
		t.Errorf("B started %d times, want once", n)
	}
	if cut := f.cuts(); len(cut) != 0 {
		t.Errorf("runs cut: %v", cut)
	}
}

// CLR-469: the forge a loop took over from the app and saved in config.json
// is the project's own forge on a reload: a change of another setting keeps
// the loop, while a change of the forge itself still drains it.
func TestTakenForgeKeepsLoopOnReload(t *testing.T) {
	f, p, pr, release := rolling(t, "A", "B")
	defer close(release)
	// A repository of the shape Forgejo names, so the takeover's save passes its check.
	pr[0].Repository = "https://git.example.com/owner/a"
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	// What the loop's first poll did: took forgejo over from the app and
	// saved it in config.json, while its own config keeps Forge "".
	if err := f.current("A").TakeForge("forgejo"); err != nil {
		t.Fatal(err)
	}
	taken := pr[0]
	taken.Forge = "forgejo"
	const host = "new.example.com:443"
	saveConfig(t, p, []string{host}, taken, pr[1])
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "A to take the new settings", func() bool { return slices.Contains(f.allow("A"), host) })
	time.Sleep(50 * time.Millisecond) // a restart would show by now
	if a, b := len(f.of("A")), len(f.of("B")); a != 1 || b != 1 {
		t.Errorf("A started %d and B %d times, want once each", a, b)
	}
	if m := status(t, c); m["A"].Draining || m["B"].Draining {
		t.Errorf("status %+v, want none draining", m)
	}
	// A forge the config really changes still drains the loop.
	changed := taken
	changed.Forge = "gitlab"
	saveConfig(t, p, []string{host}, changed, pr[1])
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if m := status(t, c); !m["A"].Draining {
		t.Errorf("status %+v, want A draining after the forge change", m)
	}
}

// Decision 2026-12-09-reload-in-place: a run in flight keeps the memory and
// endpoint of the version it started with; the loop's next runs take the
// new ones, the endpoint with the client that holds it.
func TestRunInFlightKeepsMemoryAndEndpoint(t *testing.T) {
	f, p, pr, release := rolling(t, "A")
	defer close(release)
	if _, err := secrets.New(p.State).Set(pr[0], secrets.OpenAIKey, "sk-test-key-of-some-length"); err != nil {
		t.Fatal(err)
	}
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	first := f.current("A")
	changed := pr[0]
	changed.Memory, changed.OpenAIBaseURL = "8g", "https://llm.example.com/v1"
	saveConfig(t, p, nil, changed)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	next := f.current("A")
	if next == first || len(f.of("A")) != 1 || status(t, c)["A"].Draining {
		t.Fatalf("A not renewed in place: %d loops, draining %v", len(f.of("A")), status(t, c)["A"].Draining)
	}
	memory := func(p *run.Project) int64 { return p.Env.(*environment.Docker).Memory }
	baseURL := func(p *run.Project) string { return p.Clients["codex"].(*client.CLI).BaseURL }
	if memory(first) != pr[0].MemoryLimit() || baseURL(first) != "" {
		t.Errorf("the run's version: memory %d, base URL %q; want the old ones", memory(first), baseURL(first))
	}
	if memory(next) != changed.MemoryLimit() || baseURL(next) != changed.OpenAIBaseURL {
		t.Errorf("the next runs' version: memory %d, base URL %q; want %d, %q", memory(next), baseURL(next), changed.MemoryLimit(), changed.OpenAIBaseURL)
	}
}

// CLR-213: two reloads during one run restart nothing, and the loop has the newer config.
func TestTwoReloadsDuringOneRun(t *testing.T) {
	f, p, pr, release := rolling(t, "A")
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	for _, h := range []string{"one.example.com:443", "two.example.com:443"} {
		saveConfig(t, p, []string{h}, pr...)
		if err := c.Reload(ctxT(t)); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	if got := f.allow("A"); len(f.of("A")) != 1 || !slices.Contains(got, "two.example.com:443") || slices.Contains(got, "one.example.com:443") {
		t.Errorf("A's loops %d, allowlist %q; want one, with only the newest host", len(f.of("A")), got)
	}
}

// CLR-213: a config that fails to load restarts nothing and reaches the command.
func TestRollingReloadBrokenConfig(t *testing.T) {
	f, p, pr, release := rolling(t, "A", "B")
	defer close(release)
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	if err := os.WriteFile(p.File, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Reload(ctxT(t)); err == nil {
		t.Fatal("Reload of a broken config gave no error")
	}
	time.Sleep(50 * time.Millisecond) // a restart would show by now
	if a, b := len(f.of("A")), len(f.of("B")); a != 1 || b != 1 {
		t.Errorf("A started %d and B %d times, want once each", a, b)
	}
	if m := status(t, c); len(m) != 2 || m["A"].Draining || m["B"].Draining {
		t.Errorf("status %+v, want the two projects, none draining", m)
	}
}

// CLR-213: a project the new config removes finishes its run, shows as
// draining meanwhile, and then ends without starting again.
func TestRollingReloadRemovedProject(t *testing.T) {
	f, p, pr, release := rolling(t, "A", "B")
	saveConfig(t, p, nil, pr...)
	c, _ := start(t, p)
	waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
	saveConfig(t, p, nil, pr[1])
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if m := status(t, c); len(m) != 2 || !m["A"].Draining {
		t.Errorf("status %+v, want B and A draining", m)
	}
	close(release)
	waitFor(t, "A to leave the status", func() bool { _, ok := status(t, c)["A"]; return !ok })
	if n := len(f.of("A")); n != 1 || len(f.cuts()) != 0 {
		t.Errorf("A started %d times, cut %v; want once and not cut", n, f.cuts())
	}
	// CLR-376: A, removed, leaves once its loop has ended; B stays.
	waitFor(t, "A to leave", func() bool { return len(f.leaves()) > 0 })
	if l := f.leaves(); !slices.Equal(l, []string{"A"}) {
		t.Errorf("leaving polls of %v, want A only", l)
	}
}

// CLR-376: a renamed project's loop under its new ID keeps the runner
// token, so the old loop's end sends no leaving poll; a stop then does.
func TestRenamedProjectDoesNotLeave(t *testing.T) {
	f, p, pr, release := rolling(t, "A")
	close(release)
	saveConfig(t, p, nil, pr...)
	// Before the daemon runs, which reads the mock keychain: that has no lock.
	renamed := project(pr[0].URL, "A2")
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, err := secrets.New(p.State).Set(renamed, k, "tok-A"); err != nil {
			t.Fatal(err)
		}
	}
	c, done := start(t, p)
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	saveConfig(t, p, nil, renamed)
	if err := c.Reload(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "A to end and A2 to start", func() bool { _, ok := status(t, c)["A"]; return !ok && len(f.of("A2")) == 1 })
	if l := f.leaves(); len(l) != 0 {
		t.Errorf("leaving polls of %v after a rename", l)
	}
	if err := c.Stop(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	<-done
	if l := f.leaves(); !slices.Equal(l, []string{"A2"}) {
		t.Errorf("leaving polls of %v after the stop, want A2", l)
	}
}

// CLR-213: a drain during a rolling reload waits for the run and ends the
// process without restarting the project; a stop cuts the run and ends it.
func TestDrainOrStopDuringRollingReload(t *testing.T) {
	for _, drain := range []bool{true, false} {
		f, p, pr, release := rolling(t, "A", "B")
		saveConfig(t, p, nil, pr...)
		c, done := start(t, p)
		waitFor(t, "A and B to start", func() bool { return len(f.of("A")) == 1 && len(f.of("B")) == 1 })
		moved := pr[0]
		moved.Repository = "https://git.example.com/moved"
		saveConfig(t, p, []string{"new.example.com:443"}, moved, pr[1])
		if err := c.Reload(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "A to drain and B to renew", func() bool {
			return status(t, c)["A"].Draining && slices.Contains(f.allow("B"), "new.example.com:443")
		})
		if drain {
			if err := c.Drain(ctxT(t)); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatalf("drain: Run returned %v while A's run was in flight", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
		} else if err := c.Stop(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("drain %v: Run = %v, want nil", drain, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("drain %v: Run did not return", drain)
		}
		if n := len(f.of("A")); n != 1 {
			t.Errorf("drain %v: A started %d times, want once", drain, n)
		}
		if cut := f.cuts(); drain != (len(cut) == 0) {
			t.Errorf("drain %v: runs cut %v", drain, cut)
		}
		if !drain {
			close(release)
		}
		// CLR-376: a clean stop, drained or not, leaves for every project, once.
		if l := f.leaves(); !slices.Equal(l, []string{"A", "B"}) {
			t.Errorf("drain %v: leaving polls of %v, want A and B", drain, l)
		}
	}
}

// lockedKeychain makes every keychain call fail as a locked one does, stores
// pr's tokens and a key for each client, and returns lock, which takes the fallback file away so that no secret can be
// read, and unlock, which puts it back: the file stands in for what the
// keychain holds, as the mock keychain cannot change under a running daemon.
func lockedKeychain(t *testing.T, p config.Paths, pr config.Project) (lock, unlock func()) {
	t.Helper()
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	every := retryEvery
	t.Cleanup(func() { retryEvery = every }) // after the daemon's, registered later
	retryEvery = 20 * time.Millisecond
	setToken(t, p, pr)
	for _, k := range secrets.ModelCredentials { // else its clients stay unbuilt, and Docker turning fine restarts it
		if _, err := secrets.New(p.State).Set(pr, k, "key-of-"+string(k)); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(p.State, "secrets.json")
	move := func(from, to string) func() {
		return func() {
			t.Helper()
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
		}
	}
	return move(file, file+".locked"), move(file+".locked", file)
}

// CLR-564: a project whose token the keychain could not give at the start
// says why, and starts without a reload once it can, with its error gone.
func TestProjectStartsOnceTheKeychainAnswers(t *testing.T) {
	f := useFakeLoops(t)
	p := paths(t)
	pr := project("https://A.example.com", "A")
	lock, unlock := lockedKeychain(t, p, pr)
	saveConfig(t, p, nil, pr, project("https://other.example.com", "A")) // the second A never runs
	lock()
	c, _ := start(t, p)
	var st localapi.Status
	var err error
	waitFor(t, "the reason", func() bool {
		st, err = c.Status(ctxT(t))
		return err == nil && len(st.Projects) == 2 && st.Projects[0].LastError != ""
	})
	if !strings.Contains(st.Projects[0].LastError, "IsLocked") || strings.Contains(st.Projects[0].LastError, "not found") {
		t.Fatalf("status %+v; want the keychain's own error", st.Projects)
	}
	time.Sleep(5 * retryEvery)
	if raw, _ := os.ReadFile(p.Log); strings.Count(string(raw), `"msg":"project not started"`) != 1 {
		t.Errorf("want the reason logged once, not at every retry:\n%s", raw)
	}
	unlock()
	waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
	waitFor(t, "the error to go", func() bool {
		st, err = c.Status(ctxT(t))
		return err == nil && st.Projects[0].LastError == ""
	})
	time.Sleep(5 * retryEvery)
	if st, err = c.Status(ctxT(t)); err != nil || !strings.Contains(st.Projects[1].LastError, "another project has key A") || len(f.of("A")) != 1 {
		t.Errorf("status %+v, %v, %d starts; want only the first A to run", st.Projects, err, len(f.of("A")))
	}
}

// CLR-564: a reload while the keychain fails drains no loop: it goes on with
// the config it has, takes the new one once the keychain answers, and only
// then restarts for a token that did change meanwhile.
func TestReloadWithAFailingKeychainKeepsTheLoop(t *testing.T) {
	const host = "new.example.com:443"
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("token changed %v", changed), func(t *testing.T) {
			f := useFakeLoops(t)
			p := paths(t)
			pr := project("https://A.example.com", "A")
			lock, unlock := lockedKeychain(t, p, pr)
			saveConfig(t, p, nil, pr)
			c, _ := start(t, p)
			waitFor(t, "A to start", func() bool { return len(f.of("A")) == 1 })
			waitFor(t, "Docker fine", func() bool { return dockerOf(t, c).State == environment.DockerFine })
			if changed {
				if _, err := secrets.New(p.State).Set(pr, secrets.RunnerToken, "tok-new"); err != nil {
					t.Fatal(err)
				}
			}
			lock()
			saveConfig(t, p, []string{host}, pr)
			if err := c.Reload(ctxT(t)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * retryEvery)
			if m := status(t, c)["A"]; m.Draining || m.LastError != "" || len(f.of("A")) != 1 {
				t.Fatalf("status %+v, %d starts while the keychain fails; want the loop to go on", m, len(f.of("A")))
			}
			unlock()
			waitFor(t, "the new config", func() bool { return slices.Contains(f.allow("A"), host) })
			starts := 1
			if changed {
				starts = 2
			}
			waitFor(t, "the loops", func() bool { return len(f.of("A")) == starts && !status(t, c)["A"].Draining })
			time.Sleep(5 * retryEvery)
			if n := len(f.of("A")); n != starts {
				t.Errorf("A started %d times, want %d", n, starts)
			}
		})
	}
}

// CLR-564: a client whose key could not be read is built once it can, in the
// loop that runs, without a reload.
func TestUnbuiltClientIsBuiltOnceTheKeychainAnswers(t *testing.T) {
	f := useFakeLoops(t)
	p := paths(t)
	pr := project("https://A.example.com", "A")
	lockedKeychain(t, p, pr)
	sec := secrets.New(p.State)
	if err := sec.Delete(pr, secrets.OpenAIKey); err == nil {
		t.Fatal("the keychain is not locked")
	}
	saveConfig(t, p, nil, pr)
	c, _ := start(t, p)
	// Docker turning fine starts it again (rebuild), as it runs nothing yet.
	waitFor(t, "the loop after Docker is fine", func() bool { return len(f.of("A")) == 2 && !status(t, c)["A"].Draining })
	if cl := f.current("A").Clients; cl["codex"] != nil || cl["claude"] == nil {
		t.Fatalf("clients %v; want claude and no codex", cl)
	}
	if _, err := sec.Set(pr, secrets.OpenAIKey, "key-of-codex"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "codex", func() bool { return f.current("A").Clients["codex"] != nil })
	if n := len(f.of("A")); n != 2 {
		t.Errorf("A started %d times, want no start for the key", n)
	}
}
