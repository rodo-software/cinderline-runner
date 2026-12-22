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

// The testdata outputs are what Antigravity CLI 1.5.26 printed with
// agyArgs, its prompt on stdin, against a fake Gemini API: a turn with a
// shell call (2 seconds) and a failed file read, the same conversation
// resumed, and a turn the API refused with 429.
func agyOutput(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/agy-" + name + ".out")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseAgy(t *testing.T) {
	res := parseAgy(agyOutput(t, "tool"))
	want := Result{
		SessionID: "ad97e160-0427-4106-8879-166e0936a3ea",
		// The text after the last tool call, its two deltas joined.
		Report: "All done: the tool said hello_tool.",
		// The conversation's total: input without the cached part, output with thinking.
		Usage:      &Usage{InputTokens: 1900, CacheReadTokens: 1400, OutputTokens: 49},
		UsageTotal: true,
		// A call that failed is a call too.
		Tools: map[string]int{"run_command": 1, "read_file": 1},
	}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("parse = %+v, usage %+v; want %+v", res, res.Usage, want)
	}

	// Resumed, the total holds the earlier turn too, as Codex's.
	res = parseAgy(agyOutput(t, "resume"))
	if res.SessionID != "ad97e160-0427-4106-8879-166e0936a3ea" || res.Report != "Done." || res.Tools != nil ||
		!reflect.DeepEqual(res.Usage, &Usage{InputTokens: 2000, CacheReadTokens: 1400, OutputTokens: 54}) {
		t.Fatalf("resumed = %+v, usage %+v", res, res.Usage)
	}

	// An error counts no tokens: no usage, so the total before it stays.
	// A 429 is an ordinary failure, not a refused sign-in.
	res = parseAgy(agyOutput(t, "error"))
	if res.SessionID != "1f42c726-b777-4b13-99d3-7933e051ba95" || res.Usage != nil || res.HitUsageLimit || res.Report != "" || res.SignedOut {
		t.Fatalf("error = %+v", res)
	}

	// A refused sign-in, the provider's HTTP 401 or 403, marks the turn
	// SignedOut (CLR-424); as its 1.5.26 names it in the result's error.
	for _, err := range []string{
		"agent executor error: generating and executing: Error 401, Message: Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential., Status: UNAUTHENTICATED, Details: []",
		"agent executor error: generating and executing: Error 403, Message: Permission denied on resource., Status: PERMISSION_DENIED, Details: []",
	} {
		out := `{"event":"result","result":{"conversation_id":"c","status":"ERROR","response":"","error":"` + err + `","duration_seconds":0,"num_turns":1,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},"finished_reason":"error"}}`
		if got := parseAgy(out).SignedOut; !got {
			t.Errorf("refused sign-in %q = not SignedOut", err)
		}
	}
}

// A bare 401 or 403 or a refusal word elsewhere in the error text, a rate
// limit's "Requested 403" included, is not agy naming the status: an
// ordinary failure, not a refused sign-in (CLR-473, decision
// 2026-12-16-signed-out-status-position).
func TestParseAgyBareStatusNotSignedOut(t *testing.T) {
	for _, err := range []string{
		"agent executor error: generating and executing: Error 429, Message: Limit 30000, Used 29800, Requested 403. Please try again in 1.2s., Status: RESOURCE_EXHAUSTED, Details: []",
		"agent executor error: generating and executing: Error 500, Message: the request was forbidden upstream., Status: INTERNAL, Details: []",
	} {
		out := `{"event":"result","result":{"conversation_id":"c","status":"ERROR","response":"","error":"` + err + `","duration_seconds":0,"num_turns":1,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},"finished_reason":"error"}}`
		if got := parseAgy(out).SignedOut; got {
			t.Errorf("SignedOut for %q, want none", err)
		}
	}
}

// A call lasts from its tool step's ACTIVE line to its DONE or ERROR line;
// a daemon runs on to the turn's end.
func TestTimeAgy(t *testing.T) {
	var cs calls
	at := time.Unix(1000, 0)
	for _, line := range strings.Split(agyOutput(t, "tool"), "\n") {
		if strings.HasPrefix(line, "{") {
			timeAgy(&cs, at, line)
			at = at.Add(10 * time.Second)
		}
	}
	// run_command from line 4 to 5 and read_file from 7 to 8.
	secs, cmds := cs.report(time.Unix(1000, 0), at)
	if secs == nil || *secs != 20 || len(cmds) != 0 {
		t.Fatalf("seconds %v, commands %+v", secs, cmds)
	}
	cs = calls{}
	start := time.Unix(2000, 0)
	timeAgy(&cs, start, `{"event":"step_update","step_update":{"conversation_id":"c","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make test"}}}}`)
	timeAgy(&cs, start.Add(45*time.Second), `{"event":"step_update","step_update":{"conversation_id":"c","step_index":3,"state":"DONE","step_type":"tool","tool_name":"run_command"}}`)
	timeAgy(&cs, start, `{"event":"step_update","step_update":{"conversation_id":"c","step_index":4,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"npm run dev","IsDaemon":true}}}}`)
	timeAgy(&cs, start.Add(time.Second), `{"event":"step_update","step_update":{"conversation_id":"c","step_index":4,"state":"DONE","step_type":"tool","tool_name":"run_command"}}`)
	_, cmds = cs.report(start, start.Add(time.Minute))
	if len(cmds) != 2 || cmds[0].Text != "npm run dev" || !cmds[0].Background || cmds[0].Seconds != 60 || cmds[1].Text != "make test" || cmds[1].Seconds != 45 {
		t.Fatalf("commands %+v", cmds)
	}
}

func TestAgyArgs(t *testing.T) {
	base := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--dangerously-skip-permissions"}
	for _, tc := range []struct {
		name string
		turn Turn
		want []string
	}{
		// No turn limit to pass.
		{"fresh", Turn{MaxTurns: 8}, base},
		{"resumed with model and effort", Turn{SessionID: "c-1", Model: "gemini-4-neon-high", Effort: "max"},
			append(slices.Clone(base), "--conversation", "c-1", "--model", "gemini-4-neon-high", "--effort", "max")},
	} {
		if got := agyArgs(tc.turn); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// The prompt is one stream-json message, JSON-escaped.
	if got := agyPrompt(Turn{Prompt: "say \"hi\"\nthen stop"}); got != `{"event":"user","message":{"content":"say \"hi\"\nthen stop"}}`+"\n" {
		t.Errorf("prompt %q", got)
	}
}

// Agents with Cinderline access get its MCP server with their token in the
// config, which Antigravity CLI does not expand; workers get none.
func TestAgyEnv(t *testing.T) {
	want := []string{`CINDERLINE_AGY_MCP={"mcpServers":{"cinderline":{"headers":{"Authorization":"Bearer tok"},"serverUrl":"https://cs.example/mcp"}}}`, "CINDERLINE_TOKEN=tok"}
	if got := agyEnv(Turn{Token: "tok"}, "https://cs.example/mcp"); !slices.Equal(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
	if got := agyEnv(Turn{}, "https://cs.example/mcp"); !slices.Equal(got, []string{`CINDERLINE_AGY_MCP={"mcpServers":{}}`}) {
		t.Errorf("worker env %q", got)
	}
}

// The shell links the home and the MCP config and keeps the token off the
// state volume: only a link to the container's own /tmp is there.
func TestAgyShell(t *testing.T) {
	for _, want := range []string{
		`[ -w "${HOME:-/}" ] || export HOME="$(mktemp -d)"`,
		`ln -s /state/agy/.gemini "$HOME/.gemini"`,
		`(umask 077 && printf '%s' "$CINDERLINE_AGY_MCP" > /tmp/cinderline-agy-mcp.json)`,
		`{ [ "$(readlink /state/agy/.gemini/config/mcp_config.json)" = /tmp/cinderline-agy-mcp.json ] || ln -sfn /tmp/cinderline-agy-mcp.json /state/agy/.gemini/config/mcp_config.json; }`,
		`exec "$0" "$@"`,
	} {
		if !strings.Contains(agyShell, want) {
			t.Errorf("shell lacks %q:\n%s", want, agyShell)
		}
	}
}

// Run: the turn goes through agyShell on the volume's agy with the state
// volume, the prompt as stream-json, Code Assist and Google's OAuth only,
// and the skills one folder each under its global skills.
func TestAgyRun(t *testing.T) {
	env := &environment.Fake{Runs: []environment.RunReply{{Output: agyOutput(t, "tool")}}}
	var docker [][]string
	c := &CLI{
		Name: "agy", Project: "CSR", Env: env, MCPURL: "https://cs.example/mcp", Tools: geminiTools(),
		Exec: func(_ context.Context, _ []string, argv ...string) (string, error) {
			docker = append(docker, argv)
			return "", nil
		},
	}
	turn := Turn{Dir: "/runs/CSR-7", Prompt: "do it", MaxMinutes: 30, Author: "Dev / Coder", Token: "tok",
		Skills: []SkillMount{{Name: "pony", Volume: "skill-vol", SkillContents: tools.SkillContents{Skills: []string{"a"}}}}}
	res, err := c.Run(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	s := turnSpec(env.Calls()[0])
	want := environment.Spec{
		Issue: "CSR-7",
		Dir:   "/runs/CSR-7",
		Mounts: []string{"-v", "cinderline-CSR-repo:/repo:ro", "--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy", "-v", "cinderline-CSR-state-agy:/state", "-v", "tools:/opt/cinderline:ro",
			"--mount", "type=volume,src=skill-vol,dst=" + workspace.SkillsPath + "/pony,readonly,volume-subpath=" + workspace.SkillRepo,
			"--mount", "type=tmpfs,dst=/state/agy/.gemini/skills",
			"--mount", "type=volume,src=skill-vol,dst=/state/agy/.gemini/skills/a,readonly,volume-subpath=" + workspace.SkillRepo + "/skills/a"},
		Env:     slices.Concat([]string{"DISABLE_AUTOUPDATER=1"}, agyEnv(turn, "https://cs.example/mcp"), wantIdentity),
		Cmd:     append([]string{"sh", "-c", agyShell, "/opt/cinderline/bin/agy"}, agyArgs(turn)...),
		Stdin:   `{"event":"user","message":{"content":"do it"}}` + "\n",
		Timeout: 30 * time.Minute,
		Allow:   []string{"daily-cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443"},
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("Spec =\n%+v\nwant\n%+v", s, want)
	}
	if res.SessionID != "ad97e160-0427-4106-8879-166e0936a3ea" || res.Report == "" || res.Usage == nil || !res.UsageTotal || res.CommandSeconds == nil {
		t.Errorf("Result = %+v", res)
	}
	if len(docker) != 2 || !slices.Contains(docker[1], "chown 1000:1000 /s && cd /s && mkdir -p agy agy/.gemini agy/.gemini/antigravity-cli agy/.gemini/config agy/.gemini/skills && chown 1000:1000 agy agy/.gemini agy/.gemini/antigravity-cli agy/.gemini/config agy/.gemini/skills") {
		t.Errorf("state volume preparation = %q", docker)
	}

	// The runner's sign-in is its token file, mounted over the project's.
	c.RunnerLogin = true
	c.Env = &environment.Fake{Runs: []environment.RunReply{{Output: agyOutput(t, "error"), Err: errors.New("exit status 3")}}}
	res, err = c.Run(context.Background(), turn)
	if err == nil || res.SessionID == "" {
		t.Errorf("error turn: %+v, %v", res, err)
	}
	m := turnSpec(c.Env.(*environment.Fake).Calls()[0]).Mounts
	if !slices.Contains(m, "type=volume,src=cinderline-signin-agy,dst=/state/agy/.gemini/antigravity-cli/antigravity-oauth-token,volume-subpath=agy/.gemini/antigravity-cli/antigravity-oauth-token") {
		t.Errorf("runner's sign-in not mounted: %q", m)
	}
}

// `agy models` prints a slug and a name per line after its progress.
func TestParseAgyModels(t *testing.T) {
	out := "Fetching available models...\ngemini-4-neon-high\tGemini 4 Neon (High)\ngemini-3.1-pro-low\tGemini 3.1 Pro (Low)\ngemini-4-neon-high\tagain\n"
	if ids, err := parseAgyModels(out); err != nil || !slices.Equal(ids, []string{"gemini-4-neon-high", "gemini-3.1-pro-low"}) {
		t.Fatalf("ids %q, %v", ids, err)
	}
	if _, err := parseAgyModels("Error: Please sign in\n"); err == nil {
		t.Fatal("no list accepted")
	}
}

// login agy signs in with acp --login on the project's or the runner's
// volume, through the same home link as a turn, and its file is the token.
func TestLoginArgvAgy(t *testing.T) {
	for project, vol := range map[string]string{"WEB": StateVolume("WEB", "agy"), "": "cinderline-signin-agy"} {
		got, err := LoginArgv("agy", project, "img:1", loginMount)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"docker", "run", "--rm", "--interactive", "--tty",
			"--user", workspace.AgentUser,
			"-v", vol + ":" + StatePath,
			"-v", "tools:" + tools.Path + ":ro",
			"-e", "DISABLE_AUTOUPDATER=1",
			"img:1", "sh", "-c", agyHome + ` && exec "$0" "$@"`, tools.Path + "/bin/agy", "acp", "--login",
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("project %q argv\n got %q\nwant %q", project, got, want)
		}
	}
	var argv []string
	x := func(_ context.Context, _ []string, a ...string) (string, error) { argv = a; return "", nil }
	if ok, err := LoginExists(context.Background(), x, "", "agy"); !ok || err != nil || argv[len(argv)-1] != "/state/agy/.gemini/antigravity-cli/antigravity-oauth-token" {
		t.Errorf("exists: %v, %v, argv %q", ok, err, argv)
	}
	if !slices.Contains(RunnerLogins, "agy") {
		t.Error("agy cannot sign in for the runner")
	}
}
