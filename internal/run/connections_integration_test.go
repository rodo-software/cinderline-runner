//go:build integration

package run

// CLR-479 against real Docker and the real proxy image: a turn with a
// connection reaches a local MCP server through the gateway, which adds the
// credential, while the agent's container is started with nothing of it.
// CLR-548: the same turn uses a sign-in connection and outlasts its token.
// The integration CI job runs it with the others: -run Integration ./internal/run/.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// connectionScript is the agent: a tool call to the address its client was
// given, through the proxy variables as a client sends one, and a look at
// its own environment for the gateway's configuration and for the token
// channel's socket; then two calls to the sign-in connection, before and
// after its token's end.
const connectionScript = `set -eu
if env | grep -q PROXY_GATEWAY; then echo "gateway configuration in the agent"; exit 1; fi
if grep @tokens /proc/net/unix; then echo "token channel in the agent"; exit 1; fi
call() {
	curl -sS --fail --max-time 30 -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'Authorization: Bearer agent-made-up' \
		-d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}' "$1"
}
call "$1"
call "$2"
call "$2"
`

func TestIntegrationConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	const credential = "conn-integration-0123456789abcdef"
	clk := useFakeClock(t)
	var mu sync.Mutex
	var headers []string                      // the Authorization each request reached the server with
	ln, err := net.Listen("tcp", "0.0.0.0:0") // the proxy reaches it through the host gateway
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer "+oldAccess {
			clk.add(2 * time.Minute) // past the token's end, before the next call
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"pong"}]}}`)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	host := environment.HostGateway + ":" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	// The daemon's side of the sign-in connection, real but for its sign-in server.
	r := newRenewing(t, nil)
	crm := environment.Connection{Name: "crm", URL: "http://" + host + "/mcp", SignIn: true}
	r.hold(t, config.Connection{Name: crm.Name, URL: crm.URL}, func(v *secrets.SignIn) { v.Ends = v.Ends.Add(time.Minute) })

	var logs lockedBuffer
	var started []string // each docker command but the agent's, with the environment given to it
	project := "ITC" + strconv.Itoa(os.Getpid())
	var agentArgv, agentEnv []string
	docker := &environment.Docker{
		Project: project, Log: slog.New(slog.NewTextHandler(&logs, nil)), Memory: 4 << 30,
		Exec: func(ctx context.Context, env []string, argv ...string) (string, error) {
			started = append(started, strings.Join(slices.Concat(argv, env), " "))
			return workspace.RunCommand(ctx, env, argv...)
		},
		Stream: func(ctx context.Context, env []string, stdin string, out io.Writer, argv ...string) error {
			agentArgv, agentEnv = argv, env
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), out, out
			return cmd.Run()
		},
	}
	t.Cleanup(func() {
		if err := docker.Cleanup(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		t.Log(logs.String())
	})
	// The real Claude Code client builds the turn; the agent is the script,
	// given the address the client's MCP config names.
	var mcp map[string]map[string]map[string]any
	env := envFunc(func(ctx context.Context, s environment.Spec) (string, error) {
		for i, a := range s.Cmd {
			if a == "--mcp-config" {
				_ = json.Unmarshal([]byte(s.Cmd[i+1]), &mcp)
			}
		}
		cms, _ := mcp["mcpServers"]["cms"]["url"].(string)
		signedIn, _ := mcp["mcpServers"]["crm"]["url"].(string)
		s.Cmd = []string{"sh", "-c", connectionScript, "sh", cms, signedIn}
		s.Dir, s.Mounts = "/tmp", nil
		s.Allow = append(s.Allow, host) // a local entry: the gateway may reach the runner's machine
		return docker.Run(ctx, s)
	})
	cl := &client.CLI{Name: "claude", Project: project, Env: env, Credential: "sk-ant-integration",
		Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	turn := client.Turn{Dir: "/runs/" + project + "-1", Prompt: "Ping.", MaxTurns: 3, MaxMinutes: 5,
		Gateway: r.p.turnGateway(false, []environment.Connection{{Name: "cms", URL: "http://" + host + "/mcp", Credential: credential}, crm})}
	res, err := cl.Run(ctx, turn)
	if strings.Count(res.Tail, "pong") != 3 {
		t.Fatalf("not every tool call reached the server: %v\n%s", err, res.Tail)
	}
	if cms := mcp["mcpServers"]["cms"]; cms["url"] != environment.GatewayURL+"/cms" || cms["headers"] != nil {
		t.Errorf("Claude Code's server = %v, want the gateway's address and no header", cms)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Bearer " + credential, "Bearer " + oldAccess, "Bearer " + newAccess}; !slices.Equal(headers, want) || len(r.f.swapped()) != 1 {
		t.Errorf("the server got Authorization %q with %d renewals, want %q with one", headers, len(r.f.swapped()), want)
	}
	for _, token := range []string{oldAccess, oldRenewal, newAccess, newRenewal} {
		if strings.Contains(strings.Join(slices.Concat(started, agentArgv, agentEnv), " "), token) {
			t.Errorf("a container was started with %s", token)
		}
	}
	if agentArgv == nil || strings.Contains(strings.Join(agentArgv, " ")+strings.Join(agentEnv, " "), credential) {
		t.Errorf("the agent's container was started with the credential, or not at all: %q", agentArgv)
	}
}

// envFunc is an Environment of one Run function.
type envFunc func(context.Context, environment.Spec) (string, error)

func (f envFunc) Run(ctx context.Context, s environment.Spec) (string, error) { return f(ctx, s) }
func (envFunc) Cleanup(context.Context) error                                 { return nil }
func (envFunc) Drop(context.Context, string) error                            { return nil }
