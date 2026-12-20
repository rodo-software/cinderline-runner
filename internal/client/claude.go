package client

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// claude is Claude Code. The runner picks the session ID.
var claude = kind{
	ownSession: true,
	env:        func(c *CLI, t Turn) []string { return claudeEnv(c.Credential, t) },
	cmd: func(c *CLI, t Turn, session string) []string {
		return append([]string{tools.Path + "/bin/claude"}, claudeArgs(t, session, c.MCPURL)...)
	},
	parse:    parseClaude,
	timeLine: timeClaude,
	limited:  claudeLimited,
	// Anthropic's API.
	hosts: func(c *CLI, _ Turn) []string {
		if c.Credential == "" {
			return []string{"api.anthropic.com:443", "console.anthropic.com:443", "platform.claude.com:443"}
		}
		return []string{"api.anthropic.com:443"}
	},
	// The runner's sign-in is mounted into it: docker would make it for root.
	stateDirs: []string{"claude"},
}

// claudeHome puts Claude Code's config dir on the state volume.
const claudeHome = "CLAUDE_CONFIG_DIR=" + StatePath + "/claude"

// newSessionID is a random UUID v4: Claude Code's --session-id needs one.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// claudeArgs is Claude Code's headless argv for one turn in session; the
// prompt goes in on stdin. The runner picks the session ID, so a fresh turn
// is --session-id and a continued one --resume. Without a token,
// --strict-mcp-config leaves the agent with no Cinderline server, which is
// how workers and the Merge Resolver run (0122), and with the run's
// connections only, if it has any. Each skill package is a plugin.
func claudeArgs(t Turn, session, mcpURL string) []string {
	a := []string{"-p"}
	if t.SessionID != "" {
		a = append(a, "--resume", session)
	} else {
		a = append(a, "--session-id", session)
	}
	if t.Model != "" {
		a = append(a, "--model", t.Model)
	}
	if t.Effort != "" {
		a = append(a, "--effort", t.Effort)
	}
	a = append(a, "--max-turns", strconv.Itoa(t.MaxTurns), "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions")
	servers := map[string]any{}
	if t.Token != "" {
		servers[name.Name] = map[string]any{
			"type":    "http",
			"url":     mcpURL,
			"headers": map[string]string{"Authorization": "Bearer ${" + tokenVar + "}"},
		}
	}
	for _, c := range t.connections() {
		servers[c] = map[string]any{"type": "http", "url": connectionURL(c)}
	}
	if len(servers) > 0 {
		cfg, _ := json.Marshal(map[string]any{"mcpServers": servers})
		a = append(a, "--mcp-config", string(cfg))
	}
	// Strict also for a skill package's own MCP servers: they stay off.
	a = append(a, "--strict-mcp-config")
	// The whole package, so its hooks, subagents and skills load (Willem,
	// 2026-11-26); a manifest is not needed (CLR-256). Never --bare, under
	// which plugins load nothing.
	for _, s := range t.Skills {
		a = append(a, "--plugin-dir", s.root())
	}
	// The library skills are one plugin without a manifest, named after
	// the folder (library_skills:<name>), which no package's name can be.
	if t.Library != "" {
		a = append(a, "--plugin-dir", workspace.LibrarySkillsPath)
	}
	return a
}

// claudeEnv is the agent container's environment for a Claude Code turn:
// the config dir on the state volume, the project's Anthropic credential
// and, for agents with Cinderline access, the scoped token. Agents without
// it skip the project's CLAUDE.md files: workers get what they need in the
// sub-issue (app repository decision 2026-11-05-workers-skip-project-files).
func claudeEnv(credential string, t Turn) []string {
	// No telemetry or update checks: the proxy would refuse and count them.
	// In 2.1.316 that is feature flags, bootstrap and event logging, all on
	// api.anthropic.com; with it a turn reaches only that host (CLR-252,
	// decision 2026-11-25-client-own-traffic).
	env := []string{claudeHome, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	if credential != "" {
		if ClaudeOAuth(credential) {
			env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+credential)
		} else {
			env = append(env, "ANTHROPIC_API_KEY="+credential)
		}
	}
	return withToken(env, t, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1")
}

// ClaudeOAuth says a Claude credential is a `claude setup-token` token, a
// subscription's OAuth token; anything else is an API key.
func ClaudeOAuth(credential string) bool { return strings.HasPrefix(credential, "sk-ant-oat") }

// parseClaude reads Claude Code's JSON result: the last result event, as a
// hook or MCP server may print a JSON line after it on the mixed stdout and
// stderr (CLR-399); without one, the last line that parses as JSON, such as
// the last message of a stopped turn, which carries only the session
// (decision 2026-11-14-run-failsafes). The latest rate-limit
// event supplies the usage-limit status (rejected, unless on overage) and
// reset, and its unifiedWindows the subscription's windows (Windows); session
// IDs survive events that omit them. The tool calls are the tool_use blocks
// of the assistant messages, a subagent's included. The served model is the
// assistant messages' model, the API's answer's, of the most output tokens:
// the result's modelUsage is keyed by the model asked for (read in 2.1.316).
// A result or assistant message with `error: "authentication_failed"`, or
// whose `api_error_status` is 401 or 403 (an invalid key, recorded in
// 2.1.316), marks the turn SignedOut (CLR-424). `is_api_error_message`
// alone does not: Claude Code sets it on its usage-limit message too
// (CLR-434).
// shortcut: a message prints the usage of its start, which may undercount
// its output; read the counts from modelUsage if Claude Code ever keys it by
// the served model.
func parseClaude(out string) Result {
	var r struct {
		Subtype  string   `json:"subtype"`
		APIError string   `json:"api_error"`
		Result   string   `json:"result"`
		Cost     *float64 `json:"total_cost_usd"`
		Usage    *struct {
			Input      int `json:"input_tokens"`
			Output     int `json:"output_tokens"`
			CacheRead  int `json:"cache_read_input_tokens"`
			CacheWrite int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	lines := jsonLines(out)
	var res Result
	var info RateLimit
	result := ""
	type served struct {
		model  string
		output int
	}
	msgs := map[string]served{} // by message ID: a message prints one event per content block
	for _, line := range lines {
		var e struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
			// An assistant message or a result whose sign-in or key was
			// refused names it here (CLR-424, seen with 2.1.341), or the
			// status of the API error that refused it.
			Error          string `json:"error"`
			APIErrorStatus int    `json:"api_error_status"`
			Message        struct {
				ID, Model string
				Content   []struct{ Type, Name string } `json:"content"` // a user message's text fails and stays empty
				Usage     struct {
					Output int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			RateLimitInfo RateLimit `json:"rate_limit_info"`
		}
		_ = json.Unmarshal([]byte(line), &e)
		if e.SessionID != "" {
			res.SessionID = e.SessionID
		}
		if (e.Type == "assistant" || e.Type == "result") && (e.Error == "authentication_failed" || e.APIErrorStatus == 401 || e.APIErrorStatus == 403) {
			res.SignedOut = true // the sign-in or key was refused; the turn never ran (CLR-424)
		}
		switch e.Type {
		case "result":
			result = line
		case "rate_limit_event":
			info = e.RateLimitInfo
			res.Windows = &Windows{}
			if w := e.RateLimitInfo.Windows; w != nil {
				res.Windows.FiveHour, res.Windows.SevenDay = w.FiveHour.window(), w.SevenDay.window()
			}
		case "assistant":
			for _, b := range e.Message.Content {
				if b.Type == "tool_use" {
					res.countTool(b.Name)
				}
			}
			if m := e.Message; m.Model != "" && m.Model != "<synthetic>" { // <synthetic>: Claude Code's own message, no model's
				msgs[m.ID] = served{m.Model, max(msgs[m.ID].output, m.Usage.Output)}
			}
		}
	}
	byModel := map[string]int{}
	for _, m := range msgs {
		byModel[m.model] += m.output
	}
	res.ServedModel = mostOutput(byModel)
	if result == "" && len(lines) > 0 {
		result = lines[len(lines)-1]
	}
	_ = json.Unmarshal([]byte(result), &r) // a field of another type stays empty
	res.Report, res.HitTurnLimit, res.HitUsageLimit = strings.TrimSpace(r.Result), r.Subtype == "error_max_turns", r.APIError == "usage_limit_reached"
	info.UsageLimitReached = res.HitUsageLimit
	// Rejected and on overage is served (decision 2026-12-07-claude-overage).
	res.HitUsageLimit = res.HitUsageLimit || info.refused()
	if res.HitUsageLimit {
		res.RateLimit = &info
	}
	// Only timestamps representable as RFC3339 can cross the API boundary.
	if res.HitUsageLimit && info.ResetsAt > 0 && info.ResetsAt <= 253402300799 {
		res.ResetsAt = time.Unix(info.ResetsAt, 0).UTC()
	}
	if u := r.Usage; u != nil {
		res.Usage = &Usage{InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead, CacheWriteTokens: u.CacheWrite, CostUSD: r.Cost}
	}
	return res
}

// RateLimit is the fields of Claude Code's last rate-limit event that are
// not secret, and whether the result line said usage_limit_reached: what
// the log says of a turn stopped at a usage limit (CLR-386).
type RateLimit struct {
	Status                string `json:"status"`
	Type                  string `json:"rateLimitType"`
	ResetsAt              int64  `json:"resetsAt"`
	OverageStatus         string `json:"overageStatus"`
	OverageDisabledReason string `json:"overageDisabledReason"`
	UsingOverage          *bool  `json:"isUsingOverage"`
	FallbackAvailable     *bool  `json:"unifiedRateLimitFallbackAvailable"`
	// Not documented by Anthropic: seen with 2.1.33x (CLR-362).
	Windows *struct {
		FiveHour *claudeWindow `json:"five_hour"`
		SevenDay *claudeWindow `json:"seven_day"`
	} `json:"unifiedWindows"`
	UsageLimitReached bool `json:"-"`
}

// LogValue is r as a group of the event's names; a field the event left
// out is left out, as a text handler would print a pointer's address.
func (r *RateLimit) LogValue() slog.Value {
	a := []slog.Attr{
		slog.String("status", r.Status), slog.String("rateLimitType", r.Type), slog.Int64("resetsAt", r.ResetsAt),
		slog.String("overageStatus", r.OverageStatus), slog.String("overageDisabledReason", r.OverageDisabledReason),
	}
	if r.UsingOverage != nil {
		a = append(a, slog.Bool("isUsingOverage", *r.UsingOverage))
	}
	if r.FallbackAvailable != nil {
		a = append(a, slog.Bool("unifiedRateLimitFallbackAvailable", *r.FallbackAvailable))
	}
	if w := r.Windows; w != nil {
		if w.FiveHour != nil && w.FiveHour.Utilization != nil {
			a = append(a, slog.Float64("five_hour_utilization", *w.FiveHour.Utilization))
		}
		if w.SevenDay != nil && w.SevenDay.Utilization != nil {
			a = append(a, slog.Float64("seven_day_utilization", *w.SevenDay.Utilization))
		}
	}
	return slog.GroupValue(append(a, slog.Bool("api_error_usage_limit_reached", r.UsageLimitReached))...)
}

// refused says the event refused the turn: rejected, unless served on
// overage (decision 2026-12-07-claude-overage).
func (r *RateLimit) refused() bool {
	return r.Status == "rejected" && (r.UsingOverage == nil || !*r.UsingOverage)
}

// claudeLimited watches a turn's lines for Claude Code's error message under
// a refused rate-limit event: it gave up at the usage limit, yet a background
// task or another agent can keep it from exiting until the turn's idle or
// time limit (CLR-435). A refused event alone is not the end: Claude Code
// may still fall back to another model. It returns true again on the turn's
// result line, which follows the message and holds the tokens and cost the
// turn is reported with (CLR-459): the runner then ends the turn at once,
// the result is read.
func claudeLimited() func(line string) bool {
	var info RateLimit
	limited := false
	return func(line string) bool {
		var e struct {
			Type, Error   string
			RateLimitInfo RateLimit `json:"rate_limit_info"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			return false
		}
		switch e.Type {
		case "rate_limit_event":
			info = e.RateLimitInfo
		case "assistant":
			if !limited && e.Error != "" && info.refused() {
				limited = true // it stays: the turn is at its limit
				return true
			}
		case "result":
			return limited
		}
		return false
	}
}

// Limit is the contract's kind of the limit r names: session, week,
// model_week or credits; "" when r is nil, did not itself refuse the turn
// (allowed, or on overage) or names nothing it knows, never a guess. Read
// in Claude Code 2.1.316 (decision 2026-12-07-claude-limit-kind).
func (r *RateLimit) Limit() string {
	if r == nil || !r.refused() {
		return ""
	}
	switch r.Type {
	case "five_hour":
		return "session"
	case "seven_day":
		return "week"
	case "seven_day_opus", "seven_day_sonnet", "seven_day_overage_included":
		return "model_week"
	case "overage":
		return "credits"
	case "":
		if creditsOff[r.OverageDisabledReason] {
			return "credits"
		}
	}
	return ""
}

// creditsOff is the overageDisabledReason values that say usage credits are
// not available; fetch_error, unknown and no_limits_configured say nothing.
var creditsOff = map[string]bool{
	"overage_not_provisioned": true, "org_level_disabled": true, "org_level_disabled_until": true,
	"out_of_credits": true, "seat_tier_level_disabled": true, "member_level_disabled": true,
	"seat_tier_zero_credit_limit": true, "group_zero_credit_limit": true, "member_zero_credit_limit": true,
	"org_service_level_disabled": true,
}

// claudeWindow is one window of a rate-limit event's unifiedWindows.
type claudeWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    int64    `json:"resetsAt"`
}

// window is w as the runner keeps it; nil without a utilization or a
// reset representable as RFC3339.
func (w *claudeWindow) window() *Window {
	if w == nil || w.Utilization == nil || w.ResetsAt <= 0 || w.ResetsAt > 253402300799 {
		return nil
	}
	return &Window{Utilization: *w.Utilization, ResetsAt: time.Unix(w.ResetsAt, 0).UTC()}
}

// timeClaude times Claude Code's tool calls: a tool_use block of an
// assistant message, a subagent's too, to the tool_result of the same ID.
// A Bash call in the background, started there or moved there at its
// timeout, has a backgroundTaskId in its result and ends at the
// task_notification of that task; without one, at the end of the turn
// (checked with 2.1.316).
func timeClaude(cs *calls, at time.Time, line string) {
	var e struct {
		Type, Subtype string
		TaskID        string `json:"task_id"`
		Message       struct {
			Content []struct {
				Type, ID, Name string
				ToolUseID      string                   `json:"tool_use_id"`
				Input          struct{ Command string } // a tool's other input of that name but another type stays empty
			} `json:"content"` // a user message's text fails and stays empty
		} `json:"message"`
		Result struct {
			BackgroundTaskID string `json:"backgroundTaskId"`
		} `json:"tool_use_result"` // another tool's result stays empty
	}
	_ = json.Unmarshal([]byte(line), &e)
	switch e.Type {
	case "assistant":
		for _, b := range e.Message.Content {
			if b.Type == "tool_use" {
				cs.start(b.ID, b.Name, b.Input.Command, at)
			}
		}
	case "user":
		for _, b := range e.Message.Content {
			if b.Type != "tool_result" {
				continue
			}
			// A message holds one tool's result, so its tool_use_result is that of its one block.
			if c := cs.byID[b.ToolUseID]; c != nil && e.Result.BackgroundTaskID != "" {
				c.background = true
				cs.byID[claudeTask+e.Result.BackgroundTaskID] = c
			}
			cs.end(b.ToolUseID, at)
		}
	case "system":
		if c := cs.byID[claudeTask+e.TaskID]; c != nil && e.Subtype == "task_notification" && e.TaskID != "" {
			c.end = at
		}
	}
}

// claudeTask is the prefix of a background task's ID among the tool_use IDs.
const claudeTask = "task "
