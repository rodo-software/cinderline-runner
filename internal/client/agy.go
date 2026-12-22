package client

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// agy is Antigravity CLI (checked with 1.5.26), Google's agent CLI for a
// Google subscription. It runs on its own Google sign-in only, the
// project's or the runner's (Willem on CLR-396, answer A): Gemini CLI
// covers a Gemini API key.
var agy = kind{
	env: func(c *CLI, t Turn) []string { return agyEnv(t, c.MCPURL) },
	cmd: func(_ *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", agyShell, agyBin}, agyArgs(t)...)
	},
	stdin:       agyPrompt,
	parse:       parseAgy,
	timeLine:    timeAgy,
	skillMounts: func(t Turn) []string { return skillFolderMounts(t, agySkills, nil) },
	stateDirs:   []string{"agy", "agy/.gemini", "agy/.gemini/antigravity-cli", "agy/.gemini/config", "agy/.gemini/skills"},
	// Its model calls and its account's eligibility go to Code Assist's
	// endpoint, its token refresh to Google's OAuth. It also posts telemetry
	// to play.googleapis.com, which no flag, variable or setting of 1.5.26
	// turns off, and asks www.googleapis.com for the account's email; a turn
	// went on with both refused (behind a logging proxy with a fake sign-in),
	// so neither is allowed (decision 2026-11-25-client-own-traffic).
	hosts: func(*CLI, Turn) []string {
		return []string{"daily-cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443"}
	},
}

// agyBin is Antigravity CLI in the tools volume.
const agyBin = tools.Path + "/bin/agy"

// agyGemini is Antigravity CLI's folder on the state volume. It keeps
// everything in $HOME/.gemini and follows no variable to put it elsewhere
// (checked with 1.5.26), so agyHome links $HOME/.gemini to it: a HOME on the
// state volume would also take the agent's own caches there and hide the
// image's home.
const agyGemini = StatePath + "/agy/.gemini"

// agySkills is where Antigravity CLI loads global skills from, one level
// deep: <dir>/<skill>/SKILL.md.
const agySkills = agyGemini + "/skills"

// agyHome links $HOME/.gemini to the state volume. An image without a home
// for the agent user leaves HOME at /, which it cannot write; such a turn
// gets a fresh one.
const agyHome = `{ [ -w "${HOME:-/}" ] || export HOME="$(mktemp -d)"; } && rm -rf "$HOME/.gemini" && ln -s ` + agyGemini + ` "$HOME/.gemini"`

// agyMCPFile is where a turn writes its MCP config, in the container's own
// /tmp, gone with it. Antigravity CLI expands no variable in that config, so
// it holds the scoped token; the state volume holds only a link to this
// path, the same in every container, so parallel turns never read each
// other's.
const agyMCPFile = "/tmp/" + name.Name + "-agy-mcp.json"

// agyMCPLink is where Antigravity CLI reads its MCP config.
const agyMCPLink = agyGemini + "/config/mcp_config.json"

// agyShell links the home, writes the turn's MCP config and runs the CLI
// ("$0"). It leaves a config link that is right: busybox's ln -f removes it
// first, so two turns starting at once could fail each other (CLR-537).
var agyShell = agyHome + ` && mkdir -p ` + agyGemini + `/config && (umask 077 && printf '%s' "$` + agyMCPVar + `" > ` + agyMCPFile + `) && { [ "$(readlink ` + agyMCPLink + `)" = ` + agyMCPFile + ` ] || ln -sfn ` + agyMCPFile + ` ` + agyMCPLink + `; } && exec "$0" "$@"`

// agyMCPVar holds the turn's MCP config.
var agyMCPVar = strings.ToUpper(name.Name) + "_AGY_MCP"

// agyArgs is Antigravity CLI's headless argv for one turn. The prompt goes
// in on stdin as one stream-json message (agyPrompt): -p takes it only as
// an argument, and an argument is cut at 128 KiB. Closing stdin ends the
// process after that turn. It has no turn limit, so MaxTurns is not passed.
// shortcut: workers read the repository's AGENTS.md and GEMINI.md, which
// 1.5.26 always loads; upgrade when it offers a switch.
func agyArgs(t Turn) []string {
	a := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--dangerously-skip-permissions"}
	if t.SessionID != "" {
		a = append(a, "--conversation", t.SessionID)
	}
	if t.Model != "" {
		a = append(a, "--model", t.Model)
	}
	if t.Effort != "" {
		a = append(a, "--effort", t.Effort)
	}
	return a
}

// agyPrompt is the turn's prompt as Antigravity CLI's stream-json input.
func agyPrompt(t Turn) string {
	return jsonString(map[string]any{"event": "user", "message": map[string]string{"content": t.Prompt}}) + "\n"
}

// agyEnv is the agent container's environment for an Antigravity CLI turn:
// the MCP config, with Cinderline's server and the scoped token for agents
// with Cinderline access, else none.
func agyEnv(t Turn, mcpURL string) []string {
	servers := map[string]any{}
	if t.Token != "" {
		servers[name.Name] = map[string]any{"serverUrl": mcpURL, "headers": map[string]string{"Authorization": "Bearer " + t.Token}}
	}
	for _, c := range t.connections() {
		servers[c] = map[string]any{"serverUrl": connectionURL(c)}
	}
	return withToken([]string{agyMCPVar + "=" + jsonString(map[string]any{"mcpServers": servers})}, t)
}

// agyEvent is the part of a line of Antigravity CLI's stream-json that
// parseAgy and timeAgy read.
type agyEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Step           *struct {
		ConversationID string `json:"conversation_id"`
		Index          int    `json:"step_index"`
		State          string `json:"state"` // ACTIVE, then DONE or ERROR
		Type           string `json:"step_type"`
		ToolName       string `json:"tool_name"`
		TextDelta      string `json:"text_delta"`
		ToolInfo       struct {
			Parameters struct {
				CommandLine string
				IsDaemon    bool
			} `json:"parameters"` // a tool's other parameter of that name but another type stays empty
		} `json:"tool_info"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"` // ERROR on a turn that failed
		Error          string `json:"error"`  // the error's text, as AGY_ERROR's short_error
		Usage          struct {
			Input     int `json:"input_tokens"`
			Output    int `json:"output_tokens"`
			CacheRead int `json:"cache_read_tokens"`
		} `json:"usage"`
	} `json:"result"`
}

// agyAuthRefused is Antigravity CLI naming the provider's refusal of the
// turn's sign-in or key: the HTTP status where agy's error text puts it,
// the "Error 401," / "Error 403," of its executor's message (the shape its
// 1.5.26 output holds). A bare 401 or 403 or a refusal word elsewhere in
// the text is no refusal, at the price that a real one worded differently
// is a plain failure (decision 2026-12-16-signed-out-status-position).
var agyAuthRefused = regexp.MustCompile(`Error 40[13],`)

// parseAgy reads Antigravity CLI's stream-json from mixed stdout/stderr.
// The report is the agent's text after its last tool call, from the text
// deltas of its agent_response steps; the tool calls are its tool steps.
// The usage is the result's, which is the conversation's total so far, as
// Codex's (input without the cached part, output with thinking). An error
// result counts no tokens and gives none, so the total before it stays; one
// whose error names the provider's HTTP 401 or 403 where agy puts the
// status marks the turn SignedOut (CLR-424; decision
// 2026-12-16-signed-out-status-position). No event names a served model:
// init's model is the one asked for (CLR-417).
// shortcut: a subscription's quota error is an ordinary failure, as for
// Gemini CLI; read it as a usage limit once a real one has been seen.
func parseAgy(out string) Result {
	var res Result
	var report strings.Builder
	for _, line := range jsonLines(out) {
		var e agyEvent
		_ = json.Unmarshal([]byte(line), &e) // a field of another type stays empty
		res.SessionID = cmp.Or(res.SessionID, e.ConversationID)
		switch {
		case e.Step != nil:
			s := e.Step
			res.SessionID = cmp.Or(res.SessionID, s.ConversationID)
			switch s.Type {
			case "agent_response":
				report.WriteString(s.TextDelta)
			case "tool":
				report.Reset()
				if s.State != "ACTIVE" {
					res.countTool(s.ToolName)
				}
			}
		case e.Result != nil:
			res.SessionID = cmp.Or(e.Result.ConversationID, res.SessionID)
			if e.Result.Status == "ERROR" && agyAuthRefused.MatchString(e.Result.Error) {
				res.SignedOut = true // the provider refused the sign-in: an HTTP 401 or 403 (CLR-424)
			}
			if u := e.Result.Usage; u.Input+u.Output+u.CacheRead > 0 {
				res.Usage = &Usage{InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead}
				res.UsageTotal = true
			}
		}
	}
	res.Report = strings.TrimSpace(report.String())
	return res
}

// timeAgy times Antigravity CLI's tool calls from a tool step's ACTIVE line
// to its DONE or ERROR line. A command it runs as a daemon (IsDaemon) is
// left running when its step ends, so it counts until the turn ends.
func timeAgy(cs *calls, at time.Time, line string) {
	var e agyEvent
	_ = json.Unmarshal([]byte(line), &e)
	s := e.Step
	if s == nil || s.Type != "tool" {
		return
	}
	id := s.ConversationID + "/" + strconv.Itoa(s.Index)
	if s.State == "ACTIVE" {
		if c := cs.start(id, s.ToolName, s.ToolInfo.Parameters.CommandLine, at); c != nil && s.ToolInfo.Parameters.IsDaemon {
			c.background = true
		}
		return
	}
	cs.end(id, at)
}
