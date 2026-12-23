package client

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// opencodeArgs continues a session only when resuming.
func TestOpenCodeArgs(t *testing.T) {
	fresh := opencodeArgs(Turn{Model: "openrouter/q/c"})
	want := []string{"run", "--format", "json", "--auto", "--title", "cinderline", "--model", "openrouter/q/c"}
	if !reflect.DeepEqual(fresh, want) {
		t.Errorf("fresh args = %q, want %q", fresh, want)
	}
	resumed := opencodeArgs(Turn{Model: "x", SessionID: "ses_1"})
	if got := resumed[len(resumed)-2:]; !reflect.DeepEqual(got, []string{"--session", "ses_1"}) {
		t.Errorf("resumed args end %q, want --session ses_1", got)
	}
	if a := opencodeArgs(Turn{}); slices.Contains(a, "--model") || slices.Contains(a, "--variant") {
		t.Errorf("args %q pass --model or --variant without one", a)
	}
	// The slot's effort goes in as --variant (EMBER-132).
	if a := opencodeArgs(Turn{Effort: "max"}); !slices.Equal(a[len(a)-2:], []string{"--variant", "max"}) {
		t.Errorf("args %q do not end with --variant max", a)
	}
}

// opencodeConfig has Ember only for the
// orchestrator, and the turn limit as steps, Ember being Cinderline's old
// name. The agent label no longer travels in a header: it is in the scoped
// token (plan M3).
func TestOpenCodeConfig(t *testing.T) {
	var cfg struct {
		Schema     string `json:"$schema"`
		Autoupdate *bool  `json:"autoupdate"`
		Provider   struct {
			OpenRouter struct {
				Options struct {
					APIKey string `json:"apiKey"`
				} `json:"options"`
			} `json:"openrouter"`
		} `json:"provider"`
		Agent struct {
			Build struct {
				Steps int `json:"steps"`
			} `json:"build"`
		} `json:"agent"`
		MCP map[string]map[string]any `json:"mcp"`
	}
	orch := opencodeConfig(Turn{MaxTurns: 40, Token: "tok"}, "https://cs.example/mcp", nil)
	if err := json.Unmarshal([]byte(orch), &cfg); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, orch)
	}
	if cfg.Schema != "https://opencode.ai/config.json" || cfg.Autoupdate == nil || *cfg.Autoupdate {
		t.Errorf("schema %q, autoupdate %v", cfg.Schema, cfg.Autoupdate)
	}
	if cfg.Agent.Build.Steps != 40 {
		t.Errorf("steps = %d, want 40", cfg.Agent.Build.Steps)
	}
	if k := cfg.Provider.OpenRouter.Options.APIKey; k != "{env:OPENROUTER_API_KEY}" {
		t.Errorf("apiKey = %q", k)
	}
	want := map[string]map[string]any{"cinderline": {
		"type":    "remote",
		"url":     "https://cs.example/mcp",
		"headers": map[string]any{"Authorization": "Bearer {env:CINDERLINE_TOKEN}"},
		"oauth":   false,
	}}
	if !reflect.DeepEqual(cfg.MCP, want) {
		t.Errorf("mcp = %v, want %v", cfg.MCP, want)
	}
	// The secrets are read from the environment, never written into the config.
	if strings.Contains(orch, "tok\"") || strings.Contains(orch, "sk-") {
		t.Errorf("config holds a secret: %s", orch)
	}

	cfg.MCP = nil
	if err := json.Unmarshal([]byte(opencodeConfig(Turn{MaxTurns: 1}, "u", nil)), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MCP == nil || len(cfg.MCP) != 0 {
		t.Errorf("worker mcp = %v, want {}", cfg.MCP)
	}
}

// CLR-481: OpenCode 1.19.5 does not fetch the model catalog, so an
// OpenRouter model listed after its bundled catalog, as Mistral 5 Flash,
// failed with ProviderModelNotFoundError. The config declares the turn's
// OpenRouter model, without the leading "openrouter/", with an empty entry
// that keeps a catalogued model's data (checked offline with the 1.19.5
// binary and a dummy key: the model resolves and the request is sent); a
// custom provider's config stays its own.
func TestOpenCodeConfigDeclaresTheOpenRouterModel(t *testing.T) {
	for _, tt := range []struct {
		model string
		p     *namedProvider
		want  map[string]map[string]any // provider name: its models
	}{
		{"openrouter/mistralai/mistral-5-flash", nil, map[string]map[string]any{"openrouter": {"mistralai/mistral-5-flash": map[string]any{}}}},
		{"openrouter/mistralai/devstral-2512", nil, map[string]map[string]any{"openrouter": {"mistralai/devstral-2512": map[string]any{}}}},
		{"openrouter/openrouter/auto", nil, map[string]map[string]any{"openrouter": {"openrouter/auto": map[string]any{}}}},
		{"", nil, map[string]map[string]any{"openrouter": nil}},
		{"cerebellum/qwen", &namedProvider{Provider{BaseURL: "http://localhost:8080/v1"}, "cerebellum", "qwen"}, map[string]map[string]any{"cerebellum": {"qwen": map[string]any{}}}},
	} {
		var cfg struct {
			Provider map[string]struct {
				Options map[string]string `json:"options"`
				Models  map[string]any    `json:"models"`
			} `json:"provider"`
		}
		if err := json.Unmarshal([]byte(opencodeConfig(Turn{Model: tt.model, MaxTurns: 1}, "u", tt.p)), &cfg); err != nil {
			t.Fatal(err)
		}
		got := map[string]map[string]any{}
		for n, p := range cfg.Provider {
			got[n] = p.Models
			if tt.p == nil && p.Options["apiKey"] != "{env:OPENROUTER_API_KEY}" {
				t.Errorf("%q: OpenRouter options = %v", tt.model, p.Options)
			}
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q: provider models = %v, want %v", tt.model, got, tt.want)
		}
		if a := opencodeArgs(Turn{Model: tt.model}); tt.model != "" && !slices.Equal(a[len(a)-2:], []string{"--model", tt.model}) {
			t.Errorf("%q: args %q do not pass the full model id", tt.model, a)
		}
	}
}

// agentEnv without project files skips CLAUDE.md
// and AGENTS.md (OpenCode half) and "agentEnv gives the OpenRouter key only
// to OpenCode, and no Anthropic login" (OpenCode half: only the OpenRouter
// key, no other secret).
func TestOpenCodeEnv(t *testing.T) {
	orch := opencodeEnv("sk-or-k", Turn{MaxTurns: 3, Token: "tok"}, "u", nil)
	want := []string{
		"XDG_DATA_HOME=/state/opencode/data",
		"XDG_CONFIG_HOME=/state/opencode/config",
		"XDG_STATE_HOME=/state/opencode/state",
		"XDG_CACHE_HOME=/state/opencode/cache",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"OPENROUTER_API_KEY=sk-or-k",
		"OPENCODE_CONFIG_CONTENT=" + opencodeConfig(Turn{MaxTurns: 3, Token: "tok"}, "u", nil),
		"CINDERLINE_TOKEN=tok",
	}
	if !reflect.DeepEqual(orch, want) {
		t.Errorf("orchestrator env =\n%q\nwant\n%q", orch, want)
	}

	worker := opencodeEnv("sk-or-k", Turn{MaxTurns: 3}, "u", nil)
	want = []string{
		"XDG_DATA_HOME=/state/opencode/data",
		"XDG_CONFIG_HOME=/state/opencode/config",
		"XDG_STATE_HOME=/state/opencode/state",
		"XDG_CACHE_HOME=/state/opencode/cache",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"OPENROUTER_API_KEY=sk-or-k",
		"OPENCODE_CONFIG_CONTENT=" + opencodeConfig(Turn{MaxTurns: 3}, "u", nil),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
	}
	if !reflect.DeepEqual(worker, want) {
		t.Errorf("worker env =\n%q\nwant\n%q", worker, want)
	}
}

// parseRun reads the session and the last message
// of OpenCode JSON events. OpenCode has no turn limit to hit: after its
// steps it asks the model for a text-only answer.
func TestParseOpenCode(t *testing.T) {
	event := func(typ, part string) string {
		return `{"type":"` + typ + `","timestamp":1,"sessionID":"ses_abc","part":` + part + `}`
	}
	out := strings.Join([]string{
		"some log line on stderr",
		event("step_start", `{"messageID":"msg_1","type":"step-start"}`),
		event("text", `{"messageID":"msg_1","type":"text","text":"Looking."}`),
		event("tool_use", `{"messageID":"msg_1","type":"tool","tool":"bash"}`),
		event("tool_use", `{"messageID":"msg_1","type":"tool","tool":"cinderline_get_issue"}`),
		event("tool_use", `{"messageID":"msg_1","type":"tool","tool":"bash"}`),
		event("step_finish", `{"messageID":"msg_1","reason":"tool-calls"}`),
		event("text", `{"messageID":"msg_2","type":"text","text":"Done: added X."}`),
		event("text", `{"messageID":"msg_2","type":"text","text":"Tests pass.\n"}`),
		event("step_finish", `{"messageID":"msg_2","reason":"stop"}`),
	}, "\n")
	// Neither step_finish carries tokens or a cost.
	// The tool calls are the tool_use events, by the part's tool.
	want := Result{SessionID: "ses_abc", Report: "Done: added X.\n\nTests pass.", Usage: &Usage{}, Tools: map[string]int{"bash": 2, "cinderline_get_issue": 1}}
	if got := parseOpenCode(out); !reflect.DeepEqual(got, want) {
		t.Errorf("parseOpenCode = %+v, want %+v", got, want)
	}
	if got := parseOpenCode("no json\n{broken"); !reflect.DeepEqual(got, Result{}) {
		t.Errorf("parseOpenCode(no json) = %+v, want zero", got)
	}
}

// OpenCode 1.19.5's JSON events name no model that served a turn: its
// steps carry none and it drops the provider's answer's model. A task
// tool's metadata names the model its subagent was configured with, which
// is not one that served, so the turn names none (CLR-417).
func TestParseOpenCodeNamesNoServedModel(t *testing.T) {
	out := `{"type":"tool_use","sessionID":"s","part":{"type":"tool","tool":"task","state":{"status":"completed","metadata":{"model":{"modelID":"qwen4","providerID":"cerebellum"}}}}}` + "\n" +
		`{"type":"step_finish","sessionID":"s","part":{"reason":"stop","tokens":{"input":10,"output":5}}}`
	if got := parseOpenCode(out); got.ServedModel != "" || got.Usage == nil {
		t.Errorf("parseOpenCode = %+v, want usage and no served model", got)
	}
}

// parseRun sums the usage of the OpenCode steps.
func TestParseOpenCodeUsage(t *testing.T) {
	step := func(part string) string { return `{"type":"step_finish","sessionID":"s","part":` + part + `}` }
	out := step(`{"reason":"tool-calls","cost":0.01,"tokens":{"input":100,"output":10,"reasoning":5,"cache":{"read":50,"write":20}}}`) + "\n" +
		step(`{"reason":"stop","cost":0.02,"tokens":{"input":200,"output":30,"cache":{"read":70,"write":0}}}`)
	u := parseOpenCode(out).Usage
	if u == nil || u.CostUSD == nil || math.Round(*u.CostUSD*100) != 3 {
		t.Fatalf("usage = %+v, want a cost of 0.03", u)
	}
	// Reasoning tokens are billed as output.
	if got, want := (Usage{u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, nil}), (Usage{300, 45, 120, 20, nil}); got != want {
		t.Errorf("usage = %+v, want %+v", got, want)
	}
	if u := parseOpenCode(step(`{"tokens":{"input":1}}`)).Usage; u == nil || u.CostUSD != nil || u.InputTokens != 1 {
		t.Errorf("usage without cost = %+v, want 1 input token and no cost", u)
	}
}

// A real 1.19.5 run with an invalid OpenRouter key, recorded on 2026-11-06
// and trimmed of response headers: the session is kept, there is no report.
func TestParseOpenCodeRecordedError(t *testing.T) {
	out := `{"type":"error","timestamp":1793984449344,"sessionID":"ses_e4e31bb00ffeDTtaaRXCNF5InN","error":{"name":"APIError","data":{"message":"User not found.","statusCode":401,"isRetryable":false,"responseBody":"{\"error\":{\"message\":\"User not found.\",\"code\":401}}","metadata":{"url":"https://openrouter.ai/api/v1/chat/completions"}}}}`
	if got, want := parseOpenCode(out), (Result{SessionID: "ses_e4e31bb00ffeDTtaaRXCNF5InN"}); !reflect.DeepEqual(got, want) {
		t.Errorf("parseOpenCode = %+v, want %+v", got, want)
	}
}

// Run: a fresh turn runs the tools volume's opencode in the issue's clone
// with the prompt on stdin, only the OpenRouter key and the token, the musl
// libraries, the state volume prepared for the agent user, and the team's
// time limit; OpenCode names the session.
func TestOpenCodeRunFresh(t *testing.T) {
	out := "noise\n" + `{"type":"text","sessionID":"ses_e4e31bb00ffeDTtaaRXCNF5InN","part":{"messageID":"m","text":"Done."}}` + "\n" +
		`{"type":"step_finish","sessionID":"ses_e4e31bb00ffeDTtaaRXCNF5InN","part":{"tokens":{"output":5}}}`
	env := &environment.Fake{Runs: []environment.RunReply{{Output: out}}}
	var docker [][]string
	c := &CLI{
		Name: "opencode", Project: "CSR", Env: env, Credential: "sk-or-k", MCPURL: "https://cs.example/mcp",
		Tools: tools.Mount{
			Args:        []string{"-v", "tools:/opt/cinderline:ro"},
			Env:         []string{"DISABLE_AUTOUPDATER=1"},
			OpenCodeEnv: []string{"LD_LIBRARY_PATH=/opt/cinderline/lib"},
		},
		Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			docker = append(docker, argv)
			return "", nil
		},
	}
	turn := Turn{Dir: "/runs/CSR-7", Prompt: "do it", MaxTurns: 5, MaxMinutes: 30, Idle: 10 * time.Minute, Model: "openrouter/q/c", Author: "Dev / Coder", Token: "tok"}
	res, err := c.Run(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	calls := env.Calls()
	if len(calls) != 1 {
		t.Fatalf("Environment calls = %+v", calls)
	}
	want := environment.Spec{
		Issue:   "CSR-7",
		Dir:     "/runs/CSR-7",
		Mounts:  []string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-opencode:/state", "-v", "tools:/opt/cinderline:ro"},
		Env:     slices.Concat([]string{"DISABLE_AUTOUPDATER=1", "LD_LIBRARY_PATH=/opt/cinderline/lib"}, opencodeEnv("sk-or-k", turn, "https://cs.example/mcp", nil), wantIdentity),
		Cmd:     append([]string{"sh", "-c", `export PATH="/opt/cinderline/rg:$PATH" && exec "$0" "$@"`, "/opt/cinderline/bin/opencode"}, opencodeArgs(turn)...),
		Stdin:   "do it",
		Timeout: 30 * time.Minute,
		Idle:    10 * time.Minute,
		Allow:   []string{"openrouter.ai:443"},
	}
	if s := turnSpec(calls[0]); !reflect.DeepEqual(s, want) {
		t.Errorf("Spec =\n%+v\nwant\n%+v", s, want)
	}
	if res.SessionID != "ses_e4e31bb00ffeDTtaaRXCNF5InN" || res.Report != "Done." || res.Tail != environment.Tail(out) || res.Usage == nil || res.HitTurnLimit {
		t.Errorf("Result = %+v", res)
	}
	if len(docker) != 2 || !slices.Contains(docker[0], "volume") || !slices.Contains(docker[1], "chown 1000:1000 /s") {
		t.Errorf("state volume preparation = %q", docker)
	}
}

// Run: a resumed turn passes its session and keeps it when the container
// fails before OpenCode printed one; the failure is returned with the result.
func TestOpenCodeRunResumeFails(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Output: "crash", Err: environment.ErrTimeout}}}
	c := &CLI{Name: "opencode", Project: "CSR", Env: env, Credential: "sk-or-k", Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	res, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", SessionID: "ses_1", MaxTurns: 5})
	if !errors.Is(err, environment.ErrTimeout) || res.SessionID != "ses_1" || res.Tail != "crash" {
		t.Errorf("Run = %+v, %v", res, err)
	}
	if cmd := env.Calls()[0].Args[0].(environment.Spec).Cmd; !reflect.DeepEqual(cmd[len(cmd)-2:], []string{"--session", "ses_1"}) {
		t.Errorf("Cmd = %q, want a resume of ses_1", cmd)
	}
}

func TestOpenCodeRunStateVolumeFails(t *testing.T) {
	env := &environment.Fake{}
	boom := errors.New("docker broke")
	c := &CLI{Name: "opencode", Project: "CSR", Env: env, Credential: "sk-or-k", Exec: func(context.Context, []string, ...string) (string, error) { return "", boom }}
	if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); !errors.Is(err, boom) {
		t.Errorf("Run err = %v, want %v", err, boom)
	}
	if len(env.Calls()) != 0 {
		t.Error("the turn ran without its state volume")
	}
}

// Decision 2026-11-17-local-model-providers point 2: a turn on
// "<provider>/<model>" gets that provider in OpenCode's inline config:
// OpenCode's bundled OpenAI-compatible package, the base URL as the agent
// reaches it, the key by environment variable name and the model declared,
// as OpenCode 1.19.5 drops a config provider without models. It gets only
// that provider's key and host, never OpenRouter's.
func TestOpenCodeProviderTurn(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Output: ""}}}
	c := &CLI{
		Name: "opencode", Project: "CSR", Env: env, Credential: "sk-or-k", MCPURL: "u",
		Providers: map[string]Provider{"cerebellum": {BaseURL: "http://localhost:8080/v1", Key: "sk-local"}, "lan": {BaseURL: "http://provider.example:8080/v1"}},
		Exec:      func(context.Context, []string, ...string) (string, error) { return "", nil },
	}
	turn := Turn{Dir: "/runs/CSR-7", Prompt: "p", MaxTurns: 5, Model: "cerebellum/qwen/qwen3-coder:30b"}
	if _, err := c.Run(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	s := env.Calls()[0].Args[0].(environment.Spec)
	if !reflect.DeepEqual(s.Allow, []string{"host.docker.internal:8080"}) {
		t.Errorf("Allow = %q, want only the provider on the host", s.Allow)
	}
	var config string
	for _, kv := range s.Env {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
			config = v
		}
		if strings.Contains(kv, "sk-or-k") || strings.HasPrefix(kv, "OPENROUTER_API_KEY") {
			t.Errorf("a provider turn gets the OpenRouter key: %q", kv)
		}
	}
	if !slices.Contains(s.Env, "CINDERLINE_PROVIDER_KEY=sk-local") {
		t.Errorf("env %q lacks the provider's key", s.Env)
	}
	var cfg struct {
		Provider map[string]struct {
			NPM     string            `json:"npm"`
			Name    string            `json:"name"`
			Options map[string]string `json:"options"`
			Models  map[string]any    `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatalf("config %q: %v", config, err)
	}
	p, ok := cfg.Provider["cerebellum"]
	if len(cfg.Provider) != 1 || !ok || p.NPM != "@ai-sdk/openai-compatible" || p.Name != "cerebellum" ||
		!reflect.DeepEqual(p.Options, map[string]string{"baseURL": "http://host.docker.internal:8080/v1", "apiKey": "{env:CINDERLINE_PROVIDER_KEY}"}) ||
		!reflect.DeepEqual(p.Models, map[string]any{"qwen/qwen3-coder:30b": map[string]any{}}) {
		t.Errorf("provider config = %s", config)
	}
	if strings.Contains(config, "sk-local") {
		t.Errorf("config holds the key: %s", config)
	}

	// Without a key: no apiKey, no key variable; another machine keeps its URL.
	env = &environment.Fake{Runs: []environment.RunReply{{Output: ""}}}
	c.Env = env
	turn.Model = "lan/gemma"
	if _, err := c.Run(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	s = env.Calls()[0].Args[0].(environment.Spec)
	if !reflect.DeepEqual(s.Allow, []string{"provider.example:8080"}) {
		t.Errorf("Allow = %q", s.Allow)
	}
	for _, kv := range s.Env {
		if strings.HasPrefix(kv, "CINDERLINE_PROVIDER_KEY") || strings.HasPrefix(kv, "OPENCODE_CONFIG_CONTENT=") &&
			(strings.Contains(kv, "apiKey") || !strings.Contains(kv, `"baseURL":"http://provider.example:8080/v1"`)) {
			t.Errorf("env %q", kv)
		}
	}
}

// A turn on a provider the project does not have, or on OpenRouter without
// its key, is not started: no state volume, no container.
func TestOpenCodeTurnWithoutItsProviderIsNotStarted(t *testing.T) {
	for _, tt := range []struct{ model, cred string }{{"cerebellum/qwen", "sk-or-k"}, {"openrouter/q/c", ""}, {"", ""}} {
		env := &environment.Fake{}
		ran := false
		c := &CLI{Name: "opencode", Project: "CSR", Env: env, Credential: tt.cred, Providers: map[string]Provider{"lan": {BaseURL: "http://h:1"}},
			Exec: func(context.Context, []string, ...string) (string, error) { ran = true; return "", nil }}
		_, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Model: tt.model})
		if !errors.Is(err, ErrNotStarted) || ran || len(env.Calls()) != 0 {
			t.Errorf("%q: err = %v, docker ran %v, env calls %d; want not started", tt.model, err, ran, len(env.Calls()))
		}
	}
}

// OpenCode and Codex start through rgExec: the tools volume's rg dir comes
// first on the image's own PATH, and the CLI gets its arguments unchanged
// (CLR-251).
func TestRgExecPutsRgFirstOnImagePath(t *testing.T) {
	cmd := exec.Command("sh", "-c", rgExec, "/bin/sh", "-c", `printf '%s|%s' "$PATH" "$1"`, "x", "a b")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := tools.RgDir + ":/usr/bin:/bin|a b"; string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// Decision 2026-12-16-provider-servers: a turn on the run's server of a
// provider gets that server's URL and key, and only its host is open.
func TestOpenCodeTurnOnAServer(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Output: ""}}}
	c := &CLI{
		Name: "opencode", Project: "CSR", Env: env, MCPURL: "u",
		Providers: map[string]Provider{"lan": {BaseURL: "http://a.example:8080/v1", Key: "sk-a"}},
		Exec:      func(context.Context, []string, ...string) (string, error) { return "", nil },
	}
	turn := Turn{Dir: "/runs/CSR-7", Prompt: "p", MaxTurns: 5, Model: "lan/qwen3", Server: &Provider{BaseURL: "http://b.example:9090/v1", Key: "sk-b"}}
	if _, err := c.Run(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	s := env.Calls()[0].Args[0].(environment.Spec)
	if !reflect.DeepEqual(s.Allow, []string{"b.example:9090"}) {
		t.Errorf("Allow = %q, want only server b", s.Allow)
	}
	if !slices.Contains(s.Env, "CINDERLINE_PROVIDER_KEY=sk-b") {
		t.Errorf("env %q lacks server b's key", s.Env)
	}
	for _, kv := range s.Env {
		if strings.Contains(kv, "sk-a") || strings.Contains(kv, "a.example") {
			t.Errorf("server a in the turn: %q", kv)
		}
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok && !strings.Contains(v, `"baseURL":"http://b.example:9090/v1"`) {
			t.Errorf("config %s, want server b's URL", v)
		}
	}
}
