package client

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// The testdata outputs are what Vibe 3.2.1 printed through vibeShell and
// vibeArgs, run against a fake Mistral API: a turn with one shell call, one
// stopped by --max-turns, and one the API refused with 402.
func vibeOutput(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/vibe-" + name + ".out")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseVibe(t *testing.T) {
	res := parseVibe(vibeOutput(t, "tool"))
	want := Result{
		SessionID: "6879b973-2078-57ce-61a0-0e8c9e802def",
		Report:    "Hello from the fake model.",
		// Input counts the cached tokens; Vibe's cost is left to Cinderline.
		Usage: &Usage{InputTokens: 200, CacheReadTokens: 20, OutputTokens: 17},
		Tools: map[string]int{"file_system.bash": 1},
	}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("parse = %+v, usage %+v; want %+v", res, res.Usage, want)
	}

	res = parseVibe(vibeOutput(t, "turn-limit"))
	if !res.HitTurnLimit || res.HitUsageLimit || res.SessionID != "4bbe0a14-1733-211a-b453-d00fec86eee2" {
		t.Fatalf("turn limit = %+v", res)
	}
	res = parseVibe(vibeOutput(t, "billing"))
	if !res.HitUsageLimit || res.HitTurnLimit || res.SessionID != "437ec46f-6c5f-334e-f237-2c3f1fc57f6e" {
		t.Fatalf("billing refusal = %+v", res)
	}
}

func TestParseVibeEdges(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		check     func(Result) bool
	}{
		{"usage limit code", `{"type":"vibe_export","outcome":"infrastructure_failure","error":{"code":"usage_limit"}}`, func(r Result) bool { return r.HitUsageLimit }},
		// A 429 after Vibe's retries is no usage limit, as Claude's plain 429.
		{"rate limit", `{"type":"vibe_export","outcome":"infrastructure_failure","error":{"code":"rate_limit"}}`, func(r Result) bool { return !r.HitUsageLimit && r.Usage == nil }},
		{"subagents add up", `{"type":"vibe_export","usage":[{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2},{"input_tokens":5,"output_tokens":1}]}`,
			func(r Result) bool {
				return reflect.DeepEqual(r.Usage, &Usage{InputTokens: 11, CacheReadTokens: 4, OutputTokens: 3})
			}},
		{"discarded draft", `{"type":"message","role":"assistant","content":[{"type":"text","text":"Kept."}]}` + "\n" +
			`{"type":"message","role":"assistant","content":[{"type":"text","text":"Draft."}],"outcome":{"type":"discarded","cause":"retry"}}`,
			func(r Result) bool { return r.Report == "Kept." }},
		{"blocks joined", `{"type":"message","role":"assistant","content":[{"type":"text","text":"One."},{"type":"image"},{"type":"text","text":"Two."}]}`,
			func(r Result) bool { return r.Report == "One.\n\nTwo." }},
		{"no export", `{"type":"message","role":"user","sessionId":"s-1","content":[{"type":"text","text":"Do it."}]}` + "\nError: boom",
			func(r Result) bool { return r.SessionID == "s-1" && r.Report == "" && r.Usage == nil }},
	} {
		if r := parseVibe(tc.out); !tc.check(r) {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}

// A call lasts what Vibe measured, ending as its effect line arrives.
func TestTimeVibe(t *testing.T) {
	var cs calls
	at := time.Unix(1000, 0)
	for _, line := range strings.Split(vibeOutput(t, "tool"), "\n") {
		if strings.HasPrefix(line, "{") {
			timeVibe(&cs, at, line)
		}
	}
	secs, cmds := cs.report(at.Add(-time.Minute), at)
	if secs == nil || *secs != 1 || len(cmds) != 0 {
		t.Fatalf("seconds %v, commands %+v", secs, cmds)
	}
	cs = calls{}
	timeVibe(&cs, at, `{"type":"effect","id":"e1","detail":{"toolName":"file_system.bash","input":{"command":"make test"}},"createdAt":1000,"updatedAt":46000}`)
	if secs, cmds := cs.report(at.Add(-time.Minute), at); *secs != 45 || len(cmds) != 1 || cmds[0].Text != "make test" {
		t.Fatalf("seconds %v, commands %+v", *secs, cmds)
	}
}

func TestVibeArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		turn Turn
		want []string
	}{
		{"fresh", Turn{Token: "t", MaxTurns: 8, Model: "devstral-latest"}, []string{"-p", "--output", "streaming", "--auto-approve", "--trust", "--max-turns", "8", "--model", "devstral-latest"}},
		// A resumed session keeps its model: Vibe refuses --model there.
		{"resumed", Turn{Token: "t", MaxTurns: 8, Model: "devstral-latest", SessionID: "s-1"}, []string{"-p", "--output", "streaming", "--auto-approve", "--trust", "--max-turns", "8", "--resume", "s-1"}},
		// A worker skips the repository's AGENTS.md and .vibe config.
		{"worker", Turn{}, []string{"-p", "--output", "streaming", "--auto-approve"}},
	} {
		if got := vibeArgs(tc.turn); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestVibeEnv(t *testing.T) {
	base := []string{"VIBE_HOME=/state/vibe", "PYTHONPYCACHEPREFIX=/state/vibe/pycache", "MISTRAL_API_KEY=k",
		"VIBE_ENABLE_TELEMETRY=false", "VIBE_EXPERIMENTS__ENABLE=false", "VIBE_ENABLE_UPDATE_CHECKS=false", "VIBE_ENABLE_AUTO_UPDATE=false"}
	turn := Turn{Token: "tok", Model: "devstral-latest", Library: "/lib", Skills: []SkillMount{
		{Name: "pony", Path: "sub", SkillContents: tools.SkillContents{Skills: []string{"a"}}},
		{Name: "hooks"},
	}}
	want := slices.Concat(base, []string{
		`VIBE_MODELS=[{"alias":"devstral-latest","name":"devstral-latest","provider":"mistral"}]`,
		`VIBE_SKILL_PATHS=["` + workspace.LibrarySkillsPath + `/skills","` + workspace.SkillsPath + `/pony/sub/skills"]`,
		`VIBE_MCP_SERVERS=[{"auth":{"api_key_env":"CINDERLINE_TOKEN","type":"static"},"name":"cinderline","transport":"streamable-http","url":"https://cs.example/mcp"}]`,
		"CINDERLINE_TOKEN=tok",
	})
	if got := vibeEnv("k", turn, "https://cs.example/mcp"); !slices.Equal(got, want) {
		t.Errorf("env =\n%q\nwant\n%q", got, want)
	}
	// A worker gets no MCP server or token; a resumed turn defines no model.
	if got := vibeEnv("k", Turn{Model: "devstral-latest", SessionID: "s-1"}, "https://cs.example/mcp"); !slices.Equal(got, base) {
		t.Errorf("worker env = %q", got)
	}
}

// Run: the turn goes through vibeShell on the volume's Vibe with the
// state volume, Mistral's API only, and the export's facts in its result.
func TestVibeRun(t *testing.T) {
	out := vibeOutput(t, "tool")
	env := &environment.Fake{Runs: []environment.RunReply{{Output: out}}}
	var docker [][]string
	c := &CLI{
		Name: "vibe", Project: "CSR", Env: env, Credential: "mk", MCPURL: "https://cs.example/mcp", Tools: geminiTools(),
		Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			docker = append(docker, argv)
			return "", nil
		},
	}
	turn := Turn{Dir: "/runs/CSR-7", Prompt: "do it", MaxTurns: 5, MaxMinutes: 30, Model: "devstral-latest", Author: "Dev / Coder", Token: "tok"}
	res, err := c.Run(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	s := turnSpec(env.Calls()[0])
	want := environment.Spec{
		Issue:   "CSR-7",
		Dir:     "/runs/CSR-7",
		Mounts:  []string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-vibe:/state", "-v", "tools:/opt/cinderline:ro"},
		Env:     slices.Concat([]string{"DISABLE_AUTOUPDATER=1"}, vibeEnv("mk", turn, "https://cs.example/mcp"), wantIdentity),
		Cmd:     append([]string{"sh", "-c", vibeShell, "/opt/cinderline/vibe/python/bin/vibe"}, vibeArgs(turn)...),
		Stdin:   "do it",
		Timeout: 30 * time.Minute,
		Allow:   []string{"api.mistral.ai:443", "chat.mistral.ai:443"},
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("Spec =\n%+v\nwant\n%+v", s, want)
	}
	if res.SessionID != "6879b973-2078-57ce-61a0-0e8c9e802def" || res.Report != "Hello from the fake model." || res.Usage == nil || res.CommandSeconds == nil {
		t.Errorf("Result = %+v", res)
	}
	if len(docker) != 2 || !slices.Contains(docker[1], "chown 1000:1000 /s && cd /s && mkdir -p vibe && chown 1000:1000 vibe") {
		t.Errorf("state volume preparation = %q", docker)
	}

	// The turn limit and the billing refusal come back as the runner's
	// errors with the session kept, Vibe's exit code 3 or 2 notwithstanding.
	for name, wantHit := range map[string]func(Result) bool{"turn-limit": func(r Result) bool { return r.HitTurnLimit }, "billing": func(r Result) bool { return r.HitUsageLimit }} {
		c.Env = &environment.Fake{Runs: []environment.RunReply{{Output: vibeOutput(t, name), Err: errors.New("exit status 3")}}}
		if res, err := c.Run(context.Background(), turn); err == nil || !wantHit(res) || res.SessionID == "" {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

// The catalog Vibe fetches, read as Vibe reads it: models with function
// calling, served by Mistral, open to the account; the recommended first.
func TestVibeIDs(t *testing.T) {
	body := `{"models":[
		{"id":"mistral-medium-3.5","label":"M","capabilities":{"function_calling":true}},
		{"id":"mistral-large-4-0","label":"L","recommended":true,"capabilities":{"function_calling":true},"provider":"mistral"},
		{"id":"voxtral","label":"V","capabilities":{"function_calling":false}},
		{"id":"team-only","label":"T","capabilities":{"function_calling":true},"requires":{"plan":"team"}},
		{"id":"other","label":"O","capabilities":{"function_calling":true},"provider":"openai"},
		{"label":"no id","capabilities":{"function_calling":true}}]}`
	ids, err := vibeIDs(strings.NewReader(body))
	if err != nil || !slices.Equal(ids, []string{"mistral-large-4-0", "mistral-medium-3.5"}) {
		t.Fatalf("ids %q, %v", ids, err)
	}
	if ids, err := vibeIDs(strings.NewReader(`{"models":[]}`)); err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("empty catalog: %q, %v", ids, err)
	}
	if _, err := vibeIDs(strings.NewReader(`{"data":[]}`)); err == nil {
		t.Fatal("not a catalog accepted")
	}
}
