package client

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// A turn without a token whose step says repository_instructions loads the
// repository's instruction files as a turn with one does, and gets no
// Cinderline MCP server or token (decision 2026-12-22-bare-entries). What the
// other turns get, byte for byte, is in TestConnectionsGolden.
func TestRepositoryInstructionsWithoutAToken(t *testing.T) {
	for _, tt := range []struct {
		client string
		mark   string // what tells whether the files load
		hides  bool   // mark hides them; false: it loads them
	}{
		{"claude", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", true},
		{"codex", "project_doc_max_bytes=0", true},
		{"opencode", "OPENCODE_DISABLE_PROJECT_CONFIG=1", true},
		{"gemini", `"context":{"fileName":["AGENTS.md","GEMINI.md"]}`, false},
		{"vibe", "--trust", false},
		{"agy", "", false}, // always loads them
	} {
		t.Run(tt.client, func(t *testing.T) {
			spec := func(token string, instructions bool) []string {
				env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
				c := &CLI{Name: tt.client, Project: "CSR", Env: env, Credential: "model-key", MCPURL: "https://cs.example/mcp", Exec: noSignIn}
				// A resumed turn: a fresh Claude turn draws a random session ID.
				_, _ = c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Prompt: "the prompt", SessionID: "0198c5a0-0000-7000-8000-000000000001",
					MaxTurns: 30, Model: "the-model", Token: token, RepositoryInstructions: instructions})
				s := env.Calls()[0].Args[0].(environment.Spec)
				return append(append([]string{s.Stdin}, s.Cmd...), s.Env...)
			}
			loads := func(spec []string) bool {
				return strings.Contains(strings.Join(spec, "\n"), tt.mark) != tt.hides
			}
			worker, bare, agent := spec("", false), spec("", true), spec("scoped-token", false)
			if !loads(agent) || !loads(bare) {
				t.Errorf("loads the repository's files: with a token %v, with the field %v; want both\n%q", loads(agent), loads(bare), bare)
			}
			if tt.client == "agy" {
				if !reflect.DeepEqual(bare, worker) {
					t.Errorf("the field changes the turn:\n%q\nwant\n%q", bare, worker)
				}
			} else if loads(worker) {
				t.Errorf("a turn with neither loads the repository's files: %q", worker)
			}
			if s := strings.Join(bare, "\n"); strings.Contains(s, "cs.example") || strings.Contains(s, tokenVar) {
				t.Errorf("a turn without a token gets Cinderline's MCP server or a token: %q", bare)
			}
			if got := spec("scoped-token", true); !reflect.DeepEqual(got, agent) {
				t.Errorf("the field changes a turn with a token:\n%q\nwant\n%q", got, agent)
			}
		})
	}
}
