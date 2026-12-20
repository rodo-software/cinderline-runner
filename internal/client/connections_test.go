package client

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/connections")

// The connections of a turn (CLR-479): each of the six clients gets every
// one as an MCP server of its name at the gateway's address, with no header
// and no secret, for an agent with a Cinderline token and a worker without
// one alike. A turn without connections gets byte for byte the
// configuration it got before connections: the *.golden files without
// "-connections" were written by the code before them.
//
//	go test ./internal/client/ -run TestConnectionsGolden -update
func TestConnectionsGolden(t *testing.T) {
	const credential = "conn-credential-0123456789"
	gateway := &environment.Gateway{Connections: []environment.Connection{
		{Name: "cms", URL: "https://cms.example/mcp", Credential: credential},
		{Name: "wiki-2", URL: "https://wiki.example/mcp", Header: "X-Key"},
	}}
	for _, name := range []string{"claude", "codex", "gemini", "opencode", "vibe", "agy"} {
		for _, token := range []string{"", "scoped-token"} {
			for _, gw := range []*environment.Gateway{nil, gateway} {
				file := name + map[bool]string{true: "-agent", false: "-worker"}[token != ""]
				if gw != nil {
					file += "-connections"
				}
				t.Run(file, func(t *testing.T) {
					env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
					c := &CLI{Name: name, Project: "CSR", Env: env, Credential: "model-key", MCPURL: "https://cs.example/mcp",
						Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
					// A resumed turn: a fresh Claude turn draws a random session ID.
					turn := Turn{Dir: "/runs/CSR-7", Prompt: "the prompt", SessionID: "0198c5a0-0000-7000-8000-000000000001", MaxTurns: 30, Model: "the-model", Token: token}
					turn.Gateway = gw
					_, _ = c.Run(context.Background(), turn)
					s := env.Calls()[0].Args[0].(environment.Spec)
					if s.Gateway != gw {
						t.Errorf("spec's gateway = %+v, want the turn's", s.Gateway)
					}
					got, _ := json.MarshalIndent(map[string][]string{"cmd": s.Cmd, "env": s.Env, "mounts": s.Mounts}, "", "  ")
					got = append(got, '\n')
					if strings.Contains(string(got), credential) {
						t.Errorf("the credential reaches the agent's container:\n%s", got)
					}
					path := filepath.Join("testdata", "connections", file+".golden")
					if *update {
						if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, got, 0o644); err != nil {
							t.Fatal(err)
						}
						return
					}
					want, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if string(got) != string(want) {
						t.Errorf("%s differs:\n%s\nwant\n%s", path, got, want)
					}
				})
			}
		}
	}
}
