package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// listExec answers the listing's docker run with out and records its argv
// and environment; the state volume's preparation succeeds.
type listExec struct {
	out       string
	err       error
	argv, env []string
}

func (x *listExec) exec(ctx context.Context, env []string, argv ...string) (string, error) {
	if slices.Contains(argv, "--user") && !slices.Contains(argv, "--network") {
		x.argv, x.env = argv, env
		return x.out, x.err
	}
	return noSignIn(ctx, env, argv...) // docker volume create, chown, the sign-in check
}

// vendor serves a model list at any path and keeps the headers it saw.
func vendor(t *testing.T, status int, body string, url *string) *http.Header {
	t.Helper()
	var seen http.Header
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	old := *url
	*url = s.URL + "/models"
	t.Cleanup(func() { *url = old })
	return &seen
}

const claudeInit = `noise on stderr
{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"commands":[],"models":[{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default"},{"value":"fable","resolvedModel":"claude-fable-5-2"},{"value":"opus","resolvedModel":"claude-opus-5-5"},{"value":"sonnet","resolvedModel":"claude-sonnet-5-5"},{"value":"claude-haiku-5-5"}],"current_model":"opus"}}}`

var listMount = tools.Mount{Args: []string{"-v", "tools:" + tools.Path + ":ro"}, Env: []string{"DISABLE_AUTOUPDATER=1"}}

// Decision 2026-11-24-model-lists: Claude Code lists its models when asked
// initialize, in a container with an empty state and no turn; each alias
// is reported as the full id it resolves to, the current model first.
func TestClaudeListsItsOwnModels(t *testing.T) {
	x := &listExec{out: claudeInit}
	c := &CLI{Name: "claude", Project: "WEB", Exec: x.exec, Tools: listMount}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"claude-opus-5-5", "claude-fable-5-2", "claude-sonnet-5-5", "claude-haiku-5-5"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
	argv := strings.Join(x.argv, " ")
	for _, part := range []string{"--user " + workspace.AgentUser, "-v tools:" + tools.Path + ":ro", "img:1 " + tools.Path + "/bin/node -e", tools.Path + "/bin/claude -p --input-format stream-json --output-format stream-json --verbose --strict-mcp-config"} {
		if !strings.Contains(argv, part) {
			t.Errorf("argv %q lacks %q", argv, part)
		}
	}
	if !slices.Contains(x.env, "REQ="+claudeAsk) || !slices.Contains(x.argv, "REQ") {
		t.Errorf("the request goes by name in REQ: env %q", x.env)
	}
}

// A setup-token or the stored login reports the CLI's list only.
func TestClaudeWithASetupTokenListsTheCLIsModels(t *testing.T) {
	seen := vendor(t, 200, `{"data":[{"id":"claude-3-haiku"}]}`, &anthropicModels)
	x := &listExec{out: claudeInit}
	c := &CLI{Name: "claude", Project: "WEB", Exec: x.exec, Credential: "sk-ant-oat01-x"}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil || len(got) != 4 || *seen != nil {
		t.Errorf("models = %q, %v; Anthropic asked: %v", got, err, *seen != nil)
	}
	if strings.Contains(strings.Join(x.argv, " "), "sk-ant") || !slices.Contains(x.env, "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-x") {
		t.Errorf("the token goes by name only: argv %q", x.argv)
	}
}

// Willem, CLR-218, answer B: with an API key, Claude Code offers every model
// of Anthropic's list, after the default the CLI names.
func TestClaudeWithAnAPIKeyListsAnthropicsModels(t *testing.T) {
	seen := vendor(t, 200, `{"data":[{"id":"claude-sonnet-5-5"},{"id":"claude-opus-5-5"},{"id":"claude-3-haiku"}],"has_more":false}`, &anthropicModels)
	c := &CLI{Name: "claude", Project: "WEB", Exec: (&listExec{out: claudeInit}).exec, Credential: "sk-ant-api03-x"}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-3-haiku"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
	if h := *seen; h.Get("x-api-key") != "sk-ant-api03-x" || h.Get("anthropic-version") == "" {
		t.Errorf("asked with headers %v", h)
	}
	vendor(t, 401, `{}`, &anthropicModels)
	if got, _, err := c.Models(context.Background(), "img:1", 1<<30); err == nil {
		t.Errorf("a refused key listed %q", got)
	}
}

// Codex app-server's model/list: hidden models left out, the default first.
func TestCodexListsItsOwnModels(t *testing.T) {
	x := &listExec{out: `{"id":0,"result":{"userAgent":"codex"}}
{"method":"account/updated","params":{}}
{"id":1,"result":{"data":[{"id":"gpt-6-astra","model":"gpt-6-astra","isDefault":false},{"id":"gpt-6.1-sol","model":"gpt-6.1-sol","isDefault":true},{"id":"codex-auto-review","model":"codex-auto-review","hidden":true},{"id":"gpt-6-luna","model":"gpt-6-luna"}],"nextCursor":null}}`}
	c := &CLI{Name: "codex", Project: "WEB", Exec: x.exec, Credential: "sk-proj", BaseURL: "https://gw.example/v1"}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"gpt-6.1-sol", "gpt-6-astra", "gpt-6-luna"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
	argv := strings.Join(x.argv, " ")
	if !strings.Contains(argv, tools.Path+`/bin/codex -c openai_base_url="https://gw.example/v1" app-server`) || !slices.Contains(x.env, "CODEX_API_KEY=sk-proj") || strings.Contains(argv, "sk-proj") {
		t.Errorf("argv %q, env %q", argv, x.env)
	}
	x.out = `{"id":1,"error":{"code":-32600,"message":"not signed in"}}`
	if _, _, err := c.Models(context.Background(), "img:1", 1<<30); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Errorf("err = %v", err)
	}
}

// Decision 2026-12-08-codex-usage-limits: a ChatGPT sign-in's model list
// also asks account/rateLimits/read and reads its windows by their length,
// whatever answer comes first; an API key never asks.
func TestCodexSignInReadsItsWindows(t *testing.T) {
	x := &listExec{out: `{"id":0,"result":{"userAgent":"codex"}}
{"id":2,"result":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":82,"windowDurationMins":10080,"resetsAt":1765700000},"secondary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":1765200000}},"rateLimitsByLimitId":{"codex_other":{"primary":{"usedPercent":99,"windowDurationMins":300,"resetsAt":1}}},"accountId":"acc"}}
{"id":1,"result":{"data":[{"id":"gpt-6-luna","model":"gpt-6-luna","isDefault":true}]}}`}
	c := &CLI{Name: "codex", Project: "WEB", Exec: x.exec}
	ids, w, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil || !slices.Equal(ids, []string{"gpt-6-luna"}) {
		t.Fatalf("models %q, %v", ids, err)
	}
	want := &Windows{
		FiveHour: &Window{Utilization: 0.12, ResetsAt: time.Unix(1765200000, 0).UTC()},
		SevenDay: &Window{Utilization: 0.82, ResetsAt: time.Unix(1765700000, 0).UTC()},
	}
	if !reflect.DeepEqual(w, want) {
		t.Errorf("windows %+v, %+v; want %+v, %+v", w.FiveHour, w.SevenDay, want.FiveHour, want.SevenDay)
	}
	if req := strings.Join(x.env, "\n"); !strings.Contains(req, `{"id":2,"method":"account/rateLimits/read"}`) {
		t.Errorf("not asked: %q", req)
	}

	c.Credential = "sk-proj"
	if _, w, err := c.Models(context.Background(), "img:1", 1<<30); err != nil || w != nil || strings.Contains(strings.Join(x.env, "\n"), "rateLimits") {
		t.Errorf("an API key: windows %+v, err %v, env %q", w, err, x.env)
	}
}

// Decision 2026-12-08-codex-usage-limits: an answer Codex did not give in
// 0.167.0 holds nothing back: unknown windows, or nil without an answer.
func TestParseCodexWindowsFailsSafe(t *testing.T) {
	for _, tc := range []struct{ name, out string }{
		{"an error", `{"id":2,"error":{"code":-32600,"message":"chatgpt authentication required to read rate limits"}}`},
		{"no rateLimits", `{"id":2,"result":{}}`},
		{"another shape", `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":"high"}}}}`},
		{"other lengths, no reset", `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":25,"windowDurationMins":15,"resetsAt":1},"secondary":{"usedPercent":25,"windowDurationMins":10080,"resetsAt":null}}}}`},
		{"a reset in milliseconds", `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":25,"windowDurationMins":300,"resetsAt":1765200000000}}}}`}, // CLR-569
	} {
		if w := parseCodexWindows(tc.out); w == nil || w.FiveHour != nil || w.SevenDay != nil {
			t.Errorf("%s: %+v, want both unknown", tc.name, w)
		}
	}
	if w := parseCodexWindows(`{"id":1,"result":{"data":[]}}`); w != nil {
		t.Errorf("no answer: %+v", w)
	}
	// Within 5%, and a fractional percent.
	w := parseCodexWindows(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":40.5,"windowDurationMins":290,"resetsAt":5}}}}`)
	if w == nil || w.FiveHour == nil || w.FiveHour.Utilization != 0.405 || w.SevenDay != nil {
		t.Errorf("290 minutes: %+v", w)
	}
}

// askScript prints every answer it asked for, in the order they come, and
// ends the CLI's input once it has them all, or a Claude Code answer; a CLI
// that ends after some answers is no failure, one that ends before any is
// (decision 2026-12-08-codex-usage-limits). It runs node, so it is skipped
// where node is not installed.
func TestAskScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	ask := func(script, req, cli string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), node, "-e", script, "sh", "-c", cli)
		cmd.Env = append(os.Environ(), "REQ="+req)
		out, err := cmd.Output()
		return string(out), err
	}
	// The fake CLI answers out of order, then reads its input to the end and
	// exits, as Claude Code and Codex app-server do.
	const answers = `echo '{"id":0,"result":{}}'; echo '{"method":"account/updated"}'; echo '{"id":2,"result":{"rateLimits":{}}}'; echo '{"id":1,"result":{"data":[]}}'; cat >/dev/null`
	out, err := ask(askScript, codexAsk+codexLimitsAsk, answers)
	if want := "{\"id\":2,\"result\":{\"rateLimits\":{}}}\n{\"id\":1,\"result\":{\"data\":[]}}\n"; err != nil || out != want {
		t.Errorf("both: %q, %v; want %q", out, err, want)
	}
	if out, err := ask(askScript, codexAsk, answers); err != nil || out != "{\"id\":1,\"result\":{\"data\":[]}}\n" {
		t.Errorf("model/list alone: %q, %v; want its answer alone", out, err)
	}
	if out, err := ask(askScript, codexAsk+codexLimitsAsk, `cat >/dev/null & echo '{"id":1,"result":{"data":[]}}'`); err != nil || !strings.Contains(out, `"id":1`) {
		t.Errorf("no rate-limit answer: %q, %v; want the model list and no failure", out, err)
	}
	if out, err := ask(askScript, codexAsk+codexLimitsAsk, `cat >/dev/null & echo '{"id":0,"result":{}}'`); err == nil {
		t.Errorf("no answer: %q, want a failure", out)
	}

	// Claude Code is not killed once it answered: it may be refreshing its
	// sign-in, under a lock a kill would leave behind (CLR-452). The fake
	// finishes such work after its input ends, and askScript waits for it.
	done := filepath.Join(t.TempDir(), "done")
	claude := `echo '{"type":"control_response","response":{"request_id":"models"}}'; cat >/dev/null; sleep 0.3; touch ` + done
	if out, err := ask(askScript, claudeAsk, claude); err != nil || !strings.Contains(out, "control_response") {
		t.Errorf("claude: %q, %v", out, err)
	}
	if _, err := os.Stat(done); err != nil {
		t.Errorf("claude did not finish after its input ended: %v", err)
	}

	// A CLI that does not exit on EOF is stopped after the time-out, without
	// failing once it answered; shortened here from 60 seconds.
	quick := strings.Replace(askScript, "},60000);", "},500);", 1)
	if quick == askScript {
		t.Fatal("askScript's time-out not found")
	}
	start := time.Now()
	if out, err := ask(quick, claudeAsk, `echo '{"type":"control_response","response":{"request_id":"models"}}'; exec sleep 30`); err != nil || !strings.Contains(out, "control_response") {
		t.Errorf("hanging claude: %q, %v; want its answer", out, err)
	}
	if out, err := ask(quick, claudeAsk, `exec sleep 30`); err == nil {
		t.Errorf("hanging without an answer: %q, want a failure", out)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("hanging CLIs stopped after %v, want the time-out", d)
	}
}

// Decision 2026-12-23-no-agent-state: a listing gets an empty state, never the
// state volume, which an agent can write; of that only the sign-in it runs on,
// writable for a refresh. It is hardened and limited as a turn's container is.
func TestAListingGetsNoStateAnAgentWrote(t *testing.T) {
	tmpfs := func(dirs ...string) (m []string) {
		for _, d := range dirs {
			m = append(m, "--mount", "type=tmpfs,dst=/state"+d+",tmpfs-mode=1777")
		}
		return m
	}
	claude, codex := tmpfs("", "/claude"), tmpfs("", "/codex", "/codex/skills")
	agy := tmpfs("", "/agy", "/agy/.gemini", "/agy/.gemini/antigravity-cli", "/agy/.gemini/config", "/agy/.gemini/skills")
	const claudeFile = ",dst=/state/claude/.credentials.json,volume-subpath=claude/.credentials.json"
	const agyToken = "agy/.gemini/antigravity-cli/antigravity-oauth-token"
	for _, tt := range []struct {
		name, client, cred string
		runner             bool
		state, signIn      []string
		links, moves       bool
	}{
		{name: "claude key", client: "claude", cred: "sk-ant-oat01-t", state: claude},
		{name: "claude sign-in", client: "claude", state: claude, signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-claude" + claudeFile}},
		{name: "claude runner's sign-in", client: "claude", runner: true, state: claude, signIn: []string{"--mount", "type=volume,src=cinderline-signin-claude" + claudeFile}},
		{name: "codex key", client: "codex", cred: "sk-oa", state: codex},
		{name: "codex sign-in", client: "codex", state: codex, signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-codex,dst=/signin,volume-subpath=signin"}, links: true, moves: true},
		{name: "codex runner's sign-in", client: "codex", runner: true, state: codex, signIn: []string{"-v", "cinderline-signin-codex:/signin"}, links: true},
		{name: "gemini key", client: "gemini", cred: "AIza-k", state: tmpfs("", "/gemini", "/gemini/.gemini", "/gemini/.gemini/extensions", "/gemini/.agents", "/gemini/.agents/skills")},
		{name: "agy sign-in", client: "agy", state: agy, signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-agy,dst=/state/" + agyToken + ",volume-subpath=" + agyToken}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			vendor(t, 200, `{"models":[]}`, &googleModels)
			var calls [][]string
			x := func(_ context.Context, _ []string, argv ...string) (string, error) {
				calls = append(calls, argv)
				return "", nil
			}
			c := &CLI{Name: tt.client, Project: "CSR", Exec: x, Credential: tt.cred, RunnerLogin: tt.runner, Tools: listMount}
			_, _, _ = c.Models(context.Background(), "img:1", 1<<30) // only its argv matters here
			if tt.moves {
				if len(calls) == 0 || !slices.Contains(calls[0], codexSignInMove) {
					t.Fatalf("the project's sign-in is not moved first: %q", calls)
				}
				calls = calls[1:]
			}
			if len(calls) != 1 {
				t.Fatalf("containers %q, want the listing's alone", calls)
			}
			want := slices.Concat([]string{"docker", "run", "--rm", "--init", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
				"--memory", "1073741824", "--memory-swap", "1073741824", "--user", workspace.AgentUser}, tt.state, tt.signIn, listMount.Args, []string{"-e"})
			if got := calls[0][:min(len(want), len(calls[0]))]; !slices.Equal(got, want) {
				t.Errorf("argv\n got %q\nwant %q", got, want)
			}
			if got := strings.Contains(strings.Join(calls[0], " "), "ln -sfn /signin/"); got != tt.links {
				t.Errorf("links the sign-in: %v, want %v: %q", got, tt.links, calls[0])
			}
		})
	}
}

const geminiList = `Loaded cached credentials.
[
  {
    "modelId": "auto-gemini-3",
    "id": "auto-gemini-3",
    "name": "Auto (Gemini 3)"
  },
  {
    "modelId": "gemini-3-pro-preview",
    "name": "gemini-3-pro-preview"
  },
  {
    "modelId": "gemini-2.5-pro",
    "name": "gemini-2.5-pro"
  }
]
`

// Gemini CLI's own list for a Vertex AI key, its default first.
func TestGeminiWithAVertexKeyListsTheCLIsModels(t *testing.T) {
	seen := vendor(t, 200, `{"models":[]}`, &googleModels)
	x := &listExec{out: geminiList}
	c := &CLI{Name: "gemini", Project: "WEB", Exec: x.exec, Credential: "AIza-v", Vertex: true}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil || *seen != nil {
		t.Fatalf("models %q, %v; Google asked: %v", got, err, *seen != nil)
	}
	if want := []string{"auto-gemini-3", "gemini-3-pro-preview", "gemini-2.5-pro"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
	// The CLI runs bare, without a shell that would write a settings file.
	if argv := strings.Join(x.argv, " "); !strings.HasSuffix(argv, " img:1 timeout 60 "+tools.Path+"/bin/node "+tools.Path+"/gemini/bundle/gemini.js models list --output-format json") || strings.Contains(argv, "settings") {
		t.Errorf("argv %q", argv)
	}
	if !slices.ContainsFunc(x.env, func(kv string) bool { return strings.Contains(kv, `"vertex-ai"`) }) {
		t.Errorf("env %q selects no Vertex AI key", x.env)
	}
}

// With a Gemini API key, Google's generateContent models follow the CLI's
// list (app decision all-gemini-models); a Vertex key has the CLI's only.
func TestGeminiWithAnAPIKeyAddsGooglesModels(t *testing.T) {
	seen := vendor(t, 200, `{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent","countTokens"]},{"name":"models/gemini-4-hydrogen","supportedGenerationMethods":["generateContent"]},{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]}]}`, &googleModels)
	c := &CLI{Name: "gemini", Project: "WEB", Exec: (&listExec{out: geminiList}).exec, Credential: "AIza-x"}
	got, _, err := c.Models(context.Background(), "img:1", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"auto-gemini-3", "gemini-3-pro-preview", "gemini-2.5-pro", "gemini-4-hydrogen"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
	if (*seen).Get("x-goog-api-key") != "AIza-x" {
		t.Errorf("asked with headers %v", *seen)
	}
	*seen = nil
	c.Vertex = true
	if got, _, err := c.Models(context.Background(), "img:1", 1<<30); err != nil || len(got) != 3 || *seen != nil {
		t.Errorf("vertex: %q, %v; Google asked: %v", got, err, *seen != nil)
	}
}

// Nothing but timeout ends a hanging Gemini CLI or Antigravity CLI in its
// container, and only under --init: busybox's timeout makes the CLI PID 1
// otherwise, which ignores its signal (CLR-537).
func TestListingsEndInTheirContainer(t *testing.T) {
	for _, name := range []string{"gemini", "agy"} {
		x := &listExec{err: errors.New("exit status 143")}
		if _, _, err := (&CLI{Name: name, Project: "WEB", Exec: x.exec}).Models(context.Background(), "img:1", 1<<30); err == nil {
			t.Errorf("%s: a listing that timed out is no error", name)
		}
		i := slices.Index(x.argv, "img:1")
		if i < 0 || !slices.Contains(x.argv[:i], "--init") || !slices.Equal(x.argv[i+1:][:2], []string{"timeout", "60"}) {
			t.Errorf("%s: argv %q", name, x.argv)
		}
	}
}

// OpenCode has no list of its own; a CLI that fails or prints no answer has
// no list, an error.
func TestModelsWithoutAnAnswer(t *testing.T) {
	if got, _, err := (&CLI{Name: "opencode"}).Models(context.Background(), "img:1", 1<<30); got != nil || err != nil {
		t.Errorf("opencode: %q, %v", got, err)
	}
	for name, x := range map[string]*listExec{
		"failed":    {out: claudeInit, err: errors.New("exit status 3")},
		"no answer": {out: "Invalid API key"},
		"refused":   {out: `{"type":"control_response","response":{"subtype":"error","request_id":"models","error":"not logged in"}}`},
	} {
		if got, _, err := (&CLI{Name: "claude", Project: "WEB", Exec: x.exec}).Models(context.Background(), "img:1", 1<<30); err == nil {
			t.Errorf("%s: models %q", name, got)
		}
	}
	for _, out := range []string{"", "[not json", `{"models":[]}`} {
		if got, _, err := (&CLI{Name: "gemini", Project: "WEB", Exec: (&listExec{out: out}).exec}).Models(context.Background(), "img:1", 1<<30); err == nil {
			t.Errorf("gemini %q: models %q", out, got)
		}
	}
	if got, _, err := (&CLI{Name: "codex", Project: "WEB", Exec: (&listExec{out: `{"id":1,"result":{"data":[]}}`}).exec}).Models(context.Background(), "img:1", 1<<30); err != nil || got == nil || len(got) != 0 {
		t.Errorf("codex with no models: %q, %v, want an empty list", got, err)
	}
}
