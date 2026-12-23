package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// claudeArgs gives a worker no MCP server at all.
func TestClaudeArgsWorkerHasNoMCPServer(t *testing.T) {
	orch := claudeArgs(Turn{Model: "m", MaxTurns: 5, Token: "tok"}, "s", "https://cs.example/mcp")
	want := []string{
		"-p", "--session-id", "s", "--model", "m", "--max-turns", "5", "--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions",
		"--mcp-config", `{"mcpServers":{"cinderline":{"headers":{"Authorization":"Bearer ${CINDERLINE_TOKEN}"},"type":"http","url":"https://cs.example/mcp"}}}`,
		"--strict-mcp-config",
	}
	if !reflect.DeepEqual(orch, want) {
		t.Errorf("orchestrator args =\n%q\nwant\n%q", orch, want)
	}
	if slices.Contains(orch, "tok") {
		t.Error("the token is in the argv")
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(orch[12]), &cfg); err != nil {
		t.Errorf("MCP config is not JSON: %v", err)
	}

	worker := claudeArgs(Turn{Model: "m", MaxTurns: 5, SessionID: "s"}, "s", "u")
	if !slices.Contains(worker, "--strict-mcp-config") || slices.Contains(worker, "--mcp-config") {
		t.Errorf("worker args %q: want --strict-mcp-config and no --mcp-config", worker)
	}
	if !reflect.DeepEqual(worker[:3], []string{"-p", "--resume", "s"}) {
		t.Errorf("worker args start %q, want a resume", worker[:3])
	}
	if slices.Contains(worker, "--plugin-dir") {
		t.Errorf("worker args %q load a plugin", worker)
	}
}

func TestClaudeArgsDefaultModel(t *testing.T) {
	if a := claudeArgs(Turn{MaxTurns: 5}, "s", "u"); slices.Contains(a, "--model") || slices.Contains(a, "--effort") {
		t.Errorf("args %q pass --model or --effort without one", a)
	}
}

// The slot's effort goes in as --effort (EMBER-132).
func TestClaudeArgsEffort(t *testing.T) {
	a := claudeArgs(Turn{Model: "m", Effort: "xhigh", MaxTurns: 5}, "s", "u")
	if i := slices.Index(a, "--effort"); i < 0 || i+1 >= len(a) || a[i+1] != "xhigh" {
		t.Errorf("args %q do not pass --effort xhigh", a)
	}
}

// agentEnv without project files skips CLAUDE.md
// and AGENTS.md (Claude Code half) and "agentEnv gives the OpenRouter key
// only to OpenCode, and no Anthropic login" (Claude Code half: only the
// Anthropic credential, no other secret).
func TestClaudeEnv(t *testing.T) {
	orch := claudeEnv("sk-ant-api03-k", Turn{Token: "tok"})
	want := []string{
		"CLAUDE_CONFIG_DIR=/state/claude",
		// CSR-63: no telemetry or update checks, which the proxy would refuse and count.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"ANTHROPIC_API_KEY=sk-ant-api03-k",
		"CINDERLINE_TOKEN=tok",
	}
	if !reflect.DeepEqual(orch, want) {
		t.Errorf("orchestrator env = %q, want %q", orch, want)
	}

	worker := claudeEnv("sk-ant-oat01-t", Turn{})
	want = []string{
		"CLAUDE_CONFIG_DIR=/state/claude",
		// CSR-63: no telemetry or update checks, which the proxy would refuse and count.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-t",
		"CLAUDE_CODE_DISABLE_CLAUDE_MDS=1",
	}
	if !reflect.DeepEqual(worker, want) {
		t.Errorf("worker env = %q, want %q", worker, want)
	}
}

// parseRun reads the turn limit from the last JSON line.
func TestParseClaudeTurnLimit(t *testing.T) {
	result := func(subtype string) string {
		return "noise\n" + `{"type":"result","is_error":true,"subtype":"` + subtype + `"}`
	}
	for out, want := range map[string]bool{
		result("error_max_turns"):        true,
		result("error_during_execution"): false,
		"not json at all":                false,
		"":                               false,
	} {
		if got := parseClaude(out).HitTurnLimit; got != want {
			t.Errorf("parseClaude(%q).HitTurnLimit = %v, want %v", out, got, want)
		}
	}
}

// parseRun reads the result of Claude Code JSON output.
func TestParseClaudeResult(t *testing.T) {
	out := "noise\n" + `{"type":"result","subtype":"success","result":" Report. ","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}`
	if got, want := parseClaude(out), (Result{SessionID: "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10", Report: "Report."}); !reflect.DeepEqual(got, want) {
		t.Errorf("parseClaude = %+v, want %+v", got, want)
	}
	if !parseClaude(`{"subtype":"error_max_turns"}`).HitTurnLimit {
		t.Error("a lone error_max_turns line is not the turn limit")
	}
}

// parseRun reads the usage of a Claude Code run from its result.
func TestParseClaudeUsage(t *testing.T) {
	got := parseClaude(`{"type":"result","subtype":"success","total_cost_usd":0.25,"usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":40}}`).Usage
	cost := 0.25
	if want := (&Usage{InputTokens: 10, OutputTokens: 20, CacheReadTokens: 40, CacheWriteTokens: 30, CostUSD: &cost}); !reflect.DeepEqual(got, want) {
		t.Errorf("usage = %+v, want %+v", got, want)
	}
	got = parseClaude(`{"type":"result","subtype":"success","usage":{"output_tokens":5}}`).Usage
	if want := (&Usage{OutputTokens: 5}); !reflect.DeepEqual(got, want) {
		t.Errorf("usage without cost = %+v, want %+v", got, want)
	}
	if got := parseClaude(`{"type":"result","subtype":"success"}`).Usage; got != nil {
		t.Errorf("usage of a result without it = %+v, want nil", got)
	}
}

// The served model is the assistant messages' model, the API's answer's,
// of the most output tokens, a message counted once over its content
// blocks; not the init event's nor modelUsage's, which name the model asked
// for, and never Claude Code's <synthetic> messages (CLR-417).
func TestParseClaudeServedModel(t *testing.T) {
	assistant := func(id, model string, output int) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"model":%q,"content":[{"type":"text","text":"x"}],"usage":{"output_tokens":%d}},"session_id":"s1"}`, id, model, output)
	}
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1","model":"claude-opus-4-5"}`,
		assistant("msg_1", "claude-opus-4-5-20251101", 40),
		assistant("msg_1", "claude-opus-4-5-20251101", 40),  // its next content block
		assistant("msg_2", "claude-haiku-4-5-20251001", 70), // a subagent's
		assistant("msg_3", "claude-opus-4-5-20251101", 50),
		assistant("msg_4", "<synthetic>", 999),
		`{"type":"result","subtype":"success","result":"Done.","usage":{"output_tokens":160},"modelUsage":{"claude-opus-4-5":{"outputTokens":90},"claude-haiku-4-5":{"outputTokens":70}}}`,
	}, "\n")
	if got := parseClaude(out).ServedModel; got != "claude-opus-4-5-20251101" {
		t.Errorf("served model = %q, want claude-opus-4-5-20251101: 90 output tokens over two messages", got)
	}
	none := `{"type":"system","subtype":"init","session_id":"s1","model":"claude-opus-4-5"}` + "\n" +
		`{"type":"result","subtype":"success","result":"Done.","modelUsage":{"claude-opus-4-5":{"outputTokens":9}}}`
	if got := parseClaude(none).ServedModel; got != "" {
		t.Errorf("served model = %q, want none without an assistant message's model", got)
	}
}

// A JSON line after the result event, from a hook or an MCP server on
// stderr, leaves the result its report, usage and limits (CLR-399).
func TestParseClaudeResultBeforeLaterJSON(t *testing.T) {
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}`,
		`{"type":"result","subtype":"error_max_turns","api_error":"usage_limit_reached","result":"Done.","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10","total_cost_usd":1.5,"usage":{"input_tokens":7}}`,
		`{"level":"info","msg":"mcp server shut down","result":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10","usage":{"input_tokens":99}}`,
	}, "\n")
	got := parseClaude(out)
	cost := 1.5
	if want := (&Usage{InputTokens: 7, CostUSD: &cost}); !reflect.DeepEqual(got.Usage, want) {
		t.Errorf("usage = %+v, want %+v", got.Usage, want)
	}
	if got.Report != "Done." || !got.HitTurnLimit || !got.HitUsageLimit || got.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" {
		t.Errorf("parseClaude = %+v", got)
	}
}

// A real 2.1.316 result line (an API error, recorded on 2026-11-06), trimmed
// of fields the runner ignores: is_error does not make it a turn limit.
func TestParseClaudeRecordedError(t *testing.T) {
	out := `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"duration_ms":483,"num_turns":1,"result":"Invalid API key · Fix external API key","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10","total_cost_usd":0,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}`
	got := parseClaude(out)
	if got.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" || got.Report != "Invalid API key · Fix external API key" || got.HitTurnLimit || got.Usage == nil {
		t.Errorf("parseClaude = %+v", got)
	}
}

// Claude Code names a refused sign-in or key in the event itself: the
// authentication_failed error of GCE-1's result (2.1.341) or the 401 of an
// invalid key (recorded above, 2.1.316). An ordinary API error, a 429 rate
// limit included, is not (CLR-424), nor is the is_api_error_message flag
// alone, which the usage-limit message carries too (CLR-434).
func TestParseClaudeSignedOut(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		want      bool
	}{
		{"result authentication_failed", `{"type":"result","subtype":"error_during_execution","error":"authentication_failed","result":"Failed to authenticate: OAuth session expired and could not be refreshed","session_id":"s1"}`, true},
		{"assistant authentication_failed", `{"type":"assistant","error":"authentication_failed","is_api_error_message":true,"message":{"id":"msg_1","model":"<synthetic>","content":[{"type":"text","text":"x"}]},"session_id":"s1"}`, true},
		{"assistant usage limit", `{"type":"assistant","error":"rate_limit","is_api_error_message":true,"message":{"id":"msg_1","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit · resets 3pm (UTC)"}]},"session_id":"s1"}`, false},
		{"result 401", `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key","session_id":"s1"}`, true},
		{"result 403", `{"type":"result","is_error":true,"api_error_status":403,"result":"forbidden","session_id":"s1"}`, true},
		{"ordinary error", `{"type":"result","subtype":"error_during_execution","result":"boom","session_id":"s1"}`, false},
		{"429 rate limit", `{"type":"result","is_error":true,"api_error_status":429,"api_error":"rate_limit_error","session_id":"s1"}`, false},
		{"another type's error", `{"type":"user","error":"authentication_failed","message":{"content":[]},"session_id":"s1"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseClaude(tc.out).SignedOut; got != tc.want {
				t.Errorf("SignedOut = %v, want %v", got, tc.want)
			}
		})
	}
}

// A client that exits 0 on a refused sign-in still fails the turn, with the
// signed_out code (CLR-424).
func TestRunSignedOutExitZero(t *testing.T) {
	out := `{"type":"result","subtype":"error_during_execution","error":"authentication_failed","result":"Failed to authenticate","session_id":"s1"}`
	env := &environment.Fake{Runs: []environment.RunReply{{Output: out}}}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	got, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-1"})
	if !got.SignedOut || err == nil {
		t.Fatalf("Run = %+v, %v; want SignedOut and an error", got, err)
	}
	if want := (text.Coded{Code: "signed_out", Values: text.Values{"client": "claude"}}); !reflect.DeepEqual(text.Of(err), want) {
		t.Errorf("error %q has code %+v, want %+v", err, text.Of(err), want)
	}
}

// wantIdentity is the git identity of a turn by "Dev / Coder", which every
// client puts last in the agent's environment (CSR-169).
var wantIdentity = []string{"GIT_AUTHOR_NAME=Dev / Coder", "GIT_AUTHOR_EMAIL=" + workspace.Email, "GIT_COMMITTER_NAME=Dev / Coder", "GIT_COMMITTER_EMAIL=" + workspace.Email}

// Run: a fresh turn gets a session ID of its own, runs the tools volume's
// claude in the issue's clone with the prompt on stdin, only its own
// credential and token, the state volume prepared for the agent user, and the
// team's time limit; the result comes from the whole output.
func TestClaudeRunFresh(t *testing.T) {
	out := "noise\n" + `{"type":"result","subtype":"success","result":"Done.","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10","usage":{"output_tokens":5}}`
	env := &environment.Fake{Runs: []environment.RunReply{{Output: out}}}
	var docker [][]string
	c := &CLI{
		Name: "claude", Project: "CSR", Env: env, Credential: "sk-ant-api03-k", MCPURL: "https://cs.example/mcp",
		Tools: tools.Mount{Args: []string{"-v", "tools:/opt/cinderline:ro"}, Env: []string{"DISABLE_AUTOUPDATER=1"}},
		Exec: func(ctx context.Context, env []string, argv ...string) (string, error) {
			docker = append(docker, argv)
			return noSignIn(ctx, env, argv...)
		},
	}
	res, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Prompt: "do it", MaxTurns: 5, MaxMinutes: 30, Idle: 10 * time.Minute, Model: "m", Author: "Dev / Coder", Token: "tok", Allow: []string{"pypi.org:443"}, Attachments: "/state/attachments/CSR-7", Outbox: "/state/agent-outbox/CSR-7"})
	if err != nil {
		t.Fatal(err)
	}
	calls := env.Calls()
	if len(calls) != 1 {
		t.Fatalf("Environment calls = %+v", calls)
	}
	s := turnSpec(calls[0])
	session := s.Cmd[3]
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(session) {
		t.Errorf("session ID %q is not a UUID v4", session)
	}
	want := environment.Spec{
		Issue:    "CSR-7",
		Dir:      "/runs/CSR-7",
		Mounts:   []string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-claude:/state", "-v", "tools:/opt/cinderline:ro", "-v", "/state/attachments/CSR-7:/attachments:ro", "-v", "/state/agent-outbox/CSR-7:/outbox"},
		Env:      slices.Concat([]string{"DISABLE_AUTOUPDATER=1"}, claudeEnv("sk-ant-api03-k", Turn{Token: "tok"}), wantIdentity),
		Cmd:      append([]string{"/opt/cinderline/bin/claude"}, claudeArgs(Turn{Model: "m", MaxTurns: 5, Token: "tok"}, session, "https://cs.example/mcp")...),
		Stdin:    "do it",
		Timeout:  30 * time.Minute,
		Idle:     10 * time.Minute,
		Allow:    []string{"api.anthropic.com:443"},
		AppAllow: []string{"pypi.org:443"},
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("Spec =\n%+v\nwant\n%+v", s, want)
	}
	if res.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" || res.Report != "Done." || res.Tail != environment.Tail(out) || res.Usage == nil {
		t.Errorf("Result = %+v", res)
	}
	if len(docker) != 3 || !slices.Contains(docker[0], "volume") || !slices.Contains(docker[1], "chown 1000:1000 /s && cd /s && mkdir -p claude && chown 1000:1000 claude") {
		t.Errorf("state volume preparation = %q", docker)
	}
}

// CLR-432: an isolated turn's container gets its clone without the repo
// volume.
func TestIsolatedTurnMountsNoRepo(t *testing.T) {
	env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Tools: listMount,
		Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Isolated: true, MaxTurns: 1}); err != nil {
		t.Fatal(err)
	}
	want := []string{"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-claude:/state", "-v", "tools:" + tools.Path + ":ro"}
	if got := turnSpec(env.Calls()[0]).Mounts; !slices.Equal(got, want) {
		t.Errorf("mounts\n got %q\nwant %q", got, want)
	}
}

// Decision 2026-11-30-runner-wide-credentials: a turn on the runner's
// sign-in gets the runner's sign-in file over the one on its own state
// volume, and no key; its model list too. A turn on anything else never
// gets it.
func TestClaudeRunnerLoginMount(t *testing.T) {
	const signIn = "type=volume,src=cinderline-signin-claude,dst=/state/claude/.credentials.json,volume-subpath=claude/.credentials.json"
	for _, runner := range []bool{true, false} {
		env := &environment.Fake{Runs: make([]environment.RunReply, 1)}
		c := &CLI{Name: "claude", Project: "CSR", Env: env, RunnerLogin: runner, Tools: listMount,
			Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
		if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", MaxTurns: 1}); err != nil {
			t.Fatal(err)
		}
		s := turnSpec(env.Calls()[0])
		mounts := []string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-claude:/state"}
		if runner {
			mounts = append(mounts, "--mount", signIn)
		}
		if want := append(mounts, "-v", "tools:"+tools.Path+":ro"); !slices.Equal(s.Mounts, want) {
			t.Errorf("runner's sign-in %v: mounts\n got %q\nwant %q", runner, s.Mounts, want)
		}
		if slices.ContainsFunc(s.Env, func(e string) bool {
			return strings.HasPrefix(e, "ANTHROPIC_API_KEY") || strings.HasPrefix(e, "CLAUDE_CODE_OAUTH_TOKEN")
		}) {
			t.Errorf("runner's sign-in %v: a key in %q", runner, s.Env)
		}
		x := &listExec{out: claudeInit}
		c.Exec = x.exec
		if _, _, err := c.Models(context.Background(), "img:1", 1<<30); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(x.argv, " "), "--mount "+signIn+" "); got != runner {
			t.Errorf("runner's sign-in %v: model list argv %q", runner, x.argv)
		}
	}
}

// Run: a resumed turn keeps its session; the turn limit and a failure of the
// container are errors with the parsed result (CSR-21).
func TestClaudeRunErrors(t *testing.T) {
	limit := `{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"s1"}`
	boom := errors.New("exit status 1")
	for _, tt := range []struct {
		name  string
		reply environment.RunReply
		check func(Result, error) bool
	}{
		{"turn limit", environment.RunReply{Output: limit}, func(r Result, err error) bool {
			want := text.Coded{Code: "turn_limit", Values: text.Values{"client": "claude"}}
			return err != nil && r.HitTurnLimit && r.SessionID == "s1" && reflect.DeepEqual(text.Of(err), want) && err.Error() == "claude: stopped at the turn limit"
		}},
		{"turn limit with an exit code", environment.RunReply{Output: limit, Err: boom}, func(r Result, err error) bool {
			return errors.Is(err, boom) && r.HitTurnLimit
		}},
		{"no output", environment.RunReply{Err: environment.ErrTimeout}, func(r Result, err error) bool {
			return errors.Is(err, environment.ErrTimeout) && r.SessionID == "s1" && !r.HitTurnLimit
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := &environment.Fake{Runs: []environment.RunReply{tt.reply}}
			c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
			res, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", SessionID: "s1", MaxTurns: 5})
			if !tt.check(res, err) {
				t.Errorf("Run = %+v, %v", res, err)
			}
			if cmd := env.Calls()[0].Args[0].(environment.Spec).Cmd; !reflect.DeepEqual(cmd[1:4], []string{"-p", "--resume", "s1"}) {
				t.Errorf("Cmd = %q, want a resume of s1", cmd)
			}
		})
	}
}

// A fresh turn whose container failed before Claude Code printed anything
// made no session: the ID the runner picked is not reported.
func TestClaudeRunThatNeverStartedHasNoSession(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Err: errors.New("no such image")}}}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	if res, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", MaxTurns: 5}); err == nil || res.SessionID != "" {
		t.Errorf("Run = %+v, %v; want an error and no session", res, err)
	}
}

func TestClaudeRunStateVolumeFails(t *testing.T) {
	env := &environment.Fake{}
	boom := errors.New("docker broke")
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", boom }}
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); !errors.Is(err, boom) {
		t.Errorf("Run err = %v, want %v", err, boom)
	}
	if len(env.Calls()) != 0 {
		t.Error("the turn ran without its state volume")
	}
}

// CLR-207: a turn mounts only its own clone of the runs volume, so a dir
// that is not a clone directly under /runs is refused before any docker
// command runs.
func TestClaudeRunRefusesDirOutsideRuns(t *testing.T) {
	for _, bad := range []string{"", "/runs", "/repo/CSR-7", "/runs/CSR-7/sub", "/runs/a,readonly=false"} {
		env := &environment.Fake{}
		var ran [][]string
		c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			ran = append(ran, argv)
			return "", nil
		}}
		if _, err := c.Run(context.Background(), Turn{Dir: bad}); err == nil || len(ran) != 0 || len(env.Calls()) != 0 {
			t.Errorf("Run(%q) = %v after %q and %d turns; want an error and nothing run", bad, err, ran, len(env.Calls()))
		}
	}
}

// A stream-json turn stopped before its result event ends with a message
// line: the session is kept for a resume, and there is no report or usage.
func TestParseClaudeStoppedStream(t *testing.T) {
	out := `{"type":"system","subtype":"init","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}` + "\n" + `{"type":"assistant","message":{"usage":{"output_tokens":3}},"session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}`
	if got, want := parseClaude(out), (Result{SessionID: "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}); !reflect.DeepEqual(got, want) {
		t.Errorf("parseClaude = %+v, want %+v", got, want)
	}
}

// The tool calls are the tool_use blocks of the assistant messages, counted
// per name, a subagent's too; a user message's tool_result is not one, and
// neither is a stopped turn's last block without a name (decision
// 2026-11-24-tool-use-counts).
func TestParseClaudeCountsToolCalls(t *testing.T) {
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1","tools":["Bash","Edit"]}`,
		`{"type":"user","message":{"role":"user","content":"Do it."},"session_id":"s1"}`,
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]},"session_id":"s1"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.go"}]},"session_id":"s1"}`,
		`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"t2","name":"mcp__cinderline__get_issue","input":{}}]},"session_id":"s1"}`,
		`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"go test"}}]},"session_id":"s1"}`,
		`{"type":"assistant","message":{"id":"m3","content":[{"type":"tool_use","id":"t4","name":"Read","input":{}}]},"parent_tool_use_id":"t9","session_id":"s1"}`,
		`{"type":"assistant","message":{"id":"m4","content":[{"type":"tool_use","id":"t5"}]},"session_id":"s1"}`,
		`{"type":"result","subtype":"success","result":"Done.","session_id":"s1","usage":{"input_tokens":1}}`,
	}, "\n")
	want := map[string]int{"Bash": 2, "mcp__cinderline__get_issue": 1, "Read": 1}
	if got := parseClaude(out).Tools; !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}
}

// A turn stopped at the session limit is a usage limit, not a refused
// sign-in: its message carries is_api_error_message (CLR-434).
func TestParseClaudeSessionLimitNotSignedOut(t *testing.T) {
	out := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1765724400},"session_id":"s1"}
{"type":"assistant","error":"rate_limit","is_api_error_message":true,"message":{"id":"msg_1","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit · resets 3pm (UTC)"}]},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":true,"result":"You've hit your limit · resets 3pm (UTC)","session_id":"s1"}`
	got := parseClaude(out)
	if got.SignedOut || !got.HitUsageLimit || got.RateLimit.Limit() != "session" {
		t.Errorf("parseClaude = %+v; want a session usage limit, not signed out", got)
	}
}
