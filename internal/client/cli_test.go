package client

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// realSessions are session IDs in the shape of each client's recorded output;
// Vibe's is no UUID of any version.
var realSessions = map[string]string{
	"claude":   "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10",
	"codex":    "019a5c3e-0000-7000-8000-000000000001",
	"gemini":   "02fc2568-0a78-4896-974d-8ce6cf77f85d",
	"agy":      "ad97e160-0427-4106-8879-166e0936a3ea",
	"vibe":     "437ec46f-6c5f-334e-f237-2c3f1fc57f6e",
	"opencode": "ses_e4e31bb00ffeDTtaaRXCNF5InN",
}

// A session ID no client made, as a hook or MCP server prints one, is not the
// turn's: the note would keep it, to resume and to delete by (CLR-559).
func TestRunRefusesForeignSession(t *testing.T) {
	line := map[string]string{
		"claude":   `{"type":"result","session_id":%q}`,
		"codex":    `{"type":"thread.started","thread_id":%q}`,
		"gemini":   `{"type":"init","session_id":%q}`,
		"agy":      `{"event":"result","result":{"conversation_id":%q}}`,
		"vibe":     `{"type":"vibe_export","session_id":%q}`,
		"opencode": `{"type":"text","sessionID":%q}`,
	}
	run := func(client, out, resumed string) string {
		t.Helper()
		c := &CLI{Name: client, Project: "CSR", Credential: "k", Env: &environment.Fake{Runs: []environment.RunReply{{Output: out}}}, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
		res, _ := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", SessionID: resumed})
		return res.SessionID
	}
	for client := range kinds {
		id := realSessions[client]
		if got := run(client, fmt.Sprintf(line[client], id), ""); got != id {
			t.Errorf("%s: session %q, want its own %q", client, got, id)
		}
		for _, bad := range []string{"credentials", "projects", "sessions"} {
			out := fmt.Sprintf(line[client], bad)
			if got := run(client, out, ""); got != "" {
				t.Errorf("%s: a fresh turn's session is %q, want none", client, got)
			}
			if got := run(client, out, id); got != id {
				t.Errorf("%s: a resumed turn's session is %q, want %q", client, got, id)
			}
		}
	}
	// Claude Code's last session counts, so a hook's line after it must not hide it.
	id := realSessions["claude"]
	if got := run("claude", fmt.Sprintf(line["claude"], id)+"\n"+`{"session_id":"credentials"}`, ""); got != id {
		t.Errorf("claude: a hook's line after the result: session %q, want %q", got, id)
	}
}

// DeleteSession searches the state volumes the clients write to
// (StateVolume), and only those that exist: mounting a missing one would
// create it.
func TestDeleteSession(t *testing.T) {
	volumes := "cinderline-CSR-state-opencode\ncinderline-CSR-state-claude\ncinderline-CSR-state-claude-old\n"
	var got [][]string
	x := func(_ context.Context, _ []string, argv ...string) (string, error) {
		got = append(got, argv)
		if argv[1] == "volume" {
			return volumes, nil
		}
		return "", nil
	}
	if err := DeleteSession(context.Background(), x, "CSR", "CSR-7", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSession(context.Background(), x, "CSR", "CSR-7", ""); err != nil {
		t.Fatal(err)
	}
	ls := []string{"docker", "volume", "ls", "--quiet", "--filter", "name=cinderline-CSR-state-"}
	prefix := []string{"docker", "run", "--rm", "--network", "none",
		"-v", StateVolume("CSR", "claude") + ":/s/claude", "-v", StateVolume("CSR", "opencode") + ":/s/opencode",
		"--entrypoint", "sh", workspace.GitImage, "-c"}
	want := [][]string{
		ls,
		slices.Concat(prefix, []string{`rm -rf -- /s/*/own/"$1" && find /s -mindepth 2 \( -name "-runs-$1" -o -name "*$2*" \) -prune -exec rm -rf -- {} +`, "sh", "CSR-7", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}),
		ls,
		slices.Concat(prefix, []string{`rm -rf -- /s/*/own/"$1" && find /s -mindepth 2 -name "-runs-$1" -prune -exec rm -rf -- {} +`, "sh", "CSR-7", ""}),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv =\n%q\nwant\n%q", got, want)
	}
	// A session that no client made never reaches find, and the issue's own
	// folder still goes (CLR-559).
	for _, bad := range []string{"credentials", "projects", "sessions", "*", "short", "abcd1234", "abcd/1234", "ses_", "ses_e4e31bb00ffe", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a1", "x5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10\n"} {
		got = nil
		if err := DeleteSession(context.Background(), x, "CSR", "CSR-7", bad); err != nil || !reflect.DeepEqual(got, want[2:]) {
			t.Errorf("DeleteSession(%q): err %v, argv =\n%q\nwant\n%q", bad, err, got, want[2:])
		}
	}
	// Every client's real session ID does.
	for client, id := range realSessions {
		got = nil
		if err := DeleteSession(context.Background(), x, "CSR", "CSR-7", id); err != nil || len(got) != 2 || !slices.Contains(got[1], id) || !strings.Contains(strings.Join(got[1], " "), `-name "*$2*"`) {
			t.Errorf("%s: DeleteSession(%q): err %v, argv = %q", client, id, err, got)
		}
	}
	got = nil
	for _, ref := range []string{"../x", "*", ""} {
		if err := DeleteSession(context.Background(), x, "CSR", ref, ""); err == nil || got != nil {
			t.Errorf("DeleteSession(ref %q): err %v, argv = %q", ref, err, got)
		}
	}
	// No state volume yet: nothing to search, and no container that would make one.
	got, volumes = nil, ""
	if err := DeleteSession(context.Background(), x, "CSR", "CSR-7", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"); err != nil || len(got) != 1 {
		t.Errorf("without volumes: err %v, commands %q, want only the volume ls", err, got)
	}
}

// A client the runner does not know runs nothing.
func TestUnknownClient(t *testing.T) {
	c := &CLI{Name: "nope"}
	if _, err := c.Run(context.Background(), Turn{}); err == nil {
		t.Error("Run succeeded")
	}
}

// A turn with its run's tools mount uses it, not the CLI's: a run keeps
// its CLIs while new ones go live (CLR-317).
func TestTurnTools(t *testing.T) {
	cli := tools.Mount{Args: []string{"-v", "old:/opt/cinderline:ro"}, Env: []string{"OLD=1"}}
	run := tools.Mount{Args: []string{"-v", "new:/opt/cinderline:ro"}, Env: []string{"NEW=1"}}
	env := &environment.Fake{Runs: make([]environment.RunReply, 2)}
	c := &CLI{
		Name: "claude", Project: "CSR", Env: env, Tools: cli,
		Exec: func(context.Context, []string, ...string) (string, error) { return "", nil },
	}
	_, _ = c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Tools: &run})
	_, _ = c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"})
	calls := env.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d turns", len(calls))
	}
	for i, want := range []string{"new", "old"} {
		s := calls[i].Args[0].(environment.Spec)
		if !slices.Contains(s.Mounts, want+":/opt/cinderline:ro") || !slices.Contains(s.Env, strings.ToUpper(want)+"=1") {
			t.Fatalf("turn %d: mounts %q env %q, want %s", i, s.Mounts, s.Env, want)
		}
	}
}

// prepares counts the state volume preparations among the docker commands
// of an Exec, safely across goroutines; fail makes the next one fail.
type prepares struct {
	mu   sync.Mutex
	n    int
	fail bool
}

func (p *prepares) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.Contains(argv[len(argv)-1], "chown") {
		if p.fail {
			p.fail = false
			return "", errors.New("docker broke")
		}
		p.n++
	}
	return "", nil
}

func (p *prepares) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

// The state volume is prepared once for the turns of a CLI, not before each.
func TestStatePreparedOnce(t *testing.T) {
	x := &prepares{}
	c := &CLI{Name: "claude", Project: "CSR", Env: &environment.Fake{Runs: make([]environment.RunReply, 2)}, Exec: x.exec}
	for range 2 {
		if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); err != nil {
			t.Fatal(err)
		}
	}
	if x.count() != 1 {
		t.Errorf("prepared %d times, want 1", x.count())
	}
}

// A failed preparation is not remembered: the next turn prepares again.
func TestStatePrepareRetried(t *testing.T) {
	x := &prepares{fail: true}
	env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: x.exec}
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); err == nil {
		t.Fatal("the turn ran on an unprepared state volume")
	}
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); err != nil {
		t.Fatal(err)
	}
	if x.count() != 1 || len(env.Calls()) != 1 {
		t.Errorf("prepared %d times, %d turns ran; want 1 and 1", x.count(), len(env.Calls()))
	}
}

// A failed turn may have failed on its state volume (gone, or not the agent
// user's): the next turn prepares it again, and the one after does not.
func TestStatePreparedAgainAfterFailedTurn(t *testing.T) {
	x := &prepares{}
	env := &environment.Fake{Runs: []environment.RunReply{{}, {Err: errors.New("exit status 1")}, {}, {}}}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: x.exec}
	var errs []error
	for range 4 {
		_, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"})
		errs = append(errs, err)
	}
	if errs[0] != nil || errs[1] == nil || errs[2] != nil || errs[3] != nil {
		t.Fatalf("turn errors = %v", errs)
	}
	if x.count() != 2 {
		t.Errorf("prepared %d times, want 2", x.count())
	}
}

// Lanes run turns on one CLI in parallel (CLR-228): no data race, and they
// prepare the state volume once.
func TestStatePreparedOnceInParallel(t *testing.T) {
	const turns = 20
	x := &prepares{}
	c := &CLI{Name: "claude", Project: "CSR", Env: &environment.Fake{Runs: make([]environment.RunReply, turns)}, Exec: x.exec}
	var wg sync.WaitGroup
	for range turns {
		wg.Go(func() {
			if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if x.count() != 1 {
		t.Errorf("prepared %d times, want 1", x.count())
	}
}

// CLR-279: the turn's OnLine gets the container's output, for its transcript.
func TestTurnOnLine(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Output: "a\nb\n"}}}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: (&prepares{}).exec}
	var got []string
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", OnLine: func(l string) { got = append(got, l) }}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("lines = %q", got)
	}
}
