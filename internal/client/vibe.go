package client

import (
	"cmp"
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// vibe is Mistral Vibe (checked with 3.2.1), from the tools volume's Python
// on glibc images (decision 2026-12-07-vibe-tools-volume). It runs on a
// Mistral API key only, its own sign-in not offered here, so a project
// without one builds no Vibe client (NewProject).
var vibe = kind{
	env: func(c *CLI, t Turn) []string { return vibeEnv(c.Credential, t, c.MCPURL) },
	cmd: func(_ *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", vibeShell, tools.VibeBin + "/vibe"}, vibeArgs(t)...)
	},
	parse:    parseVibe,
	timeLine: timeVibe,
	// Completions, the model catalog and the connectors go to Mistral's API.
	// Each turn also fetches the key's organisation config (admin-enforced
	// settings) from chat.mistral.ai, which no setting turns off (3.2.1,
	// decision 2026-11-25-client-own-traffic). The experiments host and
	// telemetry are off (vibeEnv).
	hosts:     func(*CLI, Turn) []string { return []string{"api.mistral.ai:443", "chat.mistral.ai:443"} },
	stateDirs: []string{"vibe"},
}

// vibeHome is Vibe's home on the state volume: its sessions, logs and
// model catalog cache.
const vibeHome = StatePath + "/vibe"

// vibeShell runs Vibe ("$0") with --output-dir, which writes the run's
// export.json however the run ends, and then prints the export's facts as
// one JSON line of type vibe_export: its session, usage and outcome are
// nowhere in the streamed output. The turn keeps Vibe's exit code.
const vibeShell = `d=$(mktemp -d) && { "$0" "$@" --output-dir "$d"; rc=$?; ` + tools.VibeBin + `/python3 -c '` + vibeExport + `' "$d/export.json"; rm -rf "$d"; exit $rc; }`

// vibeExport is the Python that prints the export's line, the subagents'
// usage summed in; nothing when Vibe wrote none (only a usage error).
const vibeExport = `import json,sys
try: e=json.load(open(sys.argv[1]))
except Exception: sys.exit()
u=[e.get("usage")]+[s.get("usage") for s in e.get("subagents") or []]
print(json.dumps({"type":"vibe_export","outcome":e.get("outcome"),"error":e.get("error"),"session_id":e.get("session_id"),"usage":[x for x in u if x]}))`

// vibeArgs is Vibe's headless argv for one turn; the prompt goes in on
// stdin through "-p". --trust loads the repository's AGENTS.md and .vibe
// config only for agents with Cinderline access: workers skip the project's
// files (app repository decision 2026-11-05-workers-skip-project-files). A
// resumed session keeps its model: Vibe refuses --model there.
func vibeArgs(t Turn) []string {
	a := []string{"-p", "--output", "streaming", "--auto-approve"}
	if t.Token != "" {
		a = append(a, "--trust")
	}
	if t.MaxTurns > 0 {
		a = append(a, "--max-turns", strconv.Itoa(t.MaxTurns))
	}
	switch {
	case t.SessionID != "":
		a = append(a, "--resume", t.SessionID)
	case t.Model != "":
		a = append(a, "--model", t.Model)
	}
	return a
}

// vibeEnv is the agent container's environment for a Vibe turn. Vibe reads
// every setting from VIBE_* variables, lists as JSON, above its config
// files: its home and Python's bytecode cache on the state volume (the
// tools volume is read-only), the key, no telemetry, experiments or update
// checks, the turn's model as a Mistral model of its own name (so a model
// the catalog Vibe fetches lacks still runs), the skill packages' and
// library's skills, and for agents with Cinderline access the MCP server
// with the scoped token.
func vibeEnv(key string, t Turn, mcpURL string) []string {
	env := []string{"VIBE_HOME=" + vibeHome, "PYTHONPYCACHEPREFIX=" + vibeHome + "/pycache", "MISTRAL_API_KEY=" + key,
		"VIBE_ENABLE_TELEMETRY=false", "VIBE_EXPERIMENTS__ENABLE=false", "VIBE_ENABLE_UPDATE_CHECKS=false", "VIBE_ENABLE_AUTO_UPDATE=false"}
	if t.Model != "" && t.SessionID == "" {
		env = append(env, "VIBE_MODELS="+jsonString([]map[string]string{{"name": t.Model, "provider": "mistral", "alias": t.Model}}))
	}
	var skills []string
	if t.Library != "" {
		skills = append(skills, workspace.LibrarySkillsPath+"/skills")
	}
	for _, s := range t.Skills {
		if len(s.Skills) > 0 {
			skills = append(skills, path.Join(s.root(), "skills"))
		}
	}
	if skills != nil {
		env = append(env, "VIBE_SKILL_PATHS="+jsonString(skills))
	}
	var servers []map[string]any
	if t.Token != "" {
		servers = append(servers, map[string]any{
			"name": name.Name, "transport": "streamable-http", "url": mcpURL,
			"auth": map[string]string{"type": "static", "api_key_env": tokenVar},
		})
	}
	for _, c := range t.connections() {
		servers = append(servers, map[string]any{"name": c, "transport": "streamable-http", "url": connectionURL(c)})
	}
	if servers != nil {
		env = append(env, "VIBE_MCP_SERVERS="+jsonString(servers))
	}
	return withToken(env, t)
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// vibeEntry is the part of a line of Vibe's output parseVibe and timeVibe
// read: a completed history entry, or the vibe_export line.
type vibeEntry struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Role      string `json:"role"`
	Content   []struct {
		Type, Text string
	} `json:"content"`
	Outcome *struct {
		Type, Cause string
	} `json:"outcome"`
	Title  string `json:"title"`
	Detail struct {
		ToolName string `json:"toolName"`
		Input    struct {
			Command string `json:"command"`
		} `json:"input"`
	} `json:"detail"`
	CreatedAt int64 `json:"createdAt"`
	UpdatedAt int64 `json:"updatedAt"`
}

// vibeUsage is a session's usage in Vibe's export; input counts the cached.
type vibeUsage struct {
	Input  int `json:"input_tokens"`
	Output int `json:"output_tokens"`
	Cached int `json:"cached_input_tokens"`
}

// parseVibe reads Vibe's streamed history entries and the export line from
// mixed stdout/stderr. The report is the last assistant message that was
// kept; the tool calls are its effect entries. The usage is the run's, its
// subagents' included, never its cost: Vibe prices only its built-in
// models, so Cinderline prices the turn (app decision
// 2026-12-07-mistral-vibe-client). A billing refusal is the usage limit; a
// 429 after Vibe's retries is an ordinary failure, as it is for Claude.
// Nothing names a served model: 3.2.1 drops the answer's model and its
// export names only models asked for (CLR-417).
func parseVibe(out string) Result {
	var res Result
	for _, line := range jsonLines(out) {
		var e vibeEntry
		_ = json.Unmarshal([]byte(line), &e) // a field of another type stays empty
		res.SessionID = cmp.Or(res.SessionID, e.SessionID)
		switch e.Type {
		case "message":
			if e.Role != "assistant" || e.Outcome != nil && e.Outcome.Type == "discarded" && e.Outcome.Cause != "interrupt" {
				continue
			}
			var text []string
			for _, c := range e.Content {
				if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
					text = append(text, c.Text)
				}
			}
			if text != nil {
				res.Report = strings.TrimSpace(strings.Join(text, "\n\n"))
			}
		case "effect":
			res.countTool(cmp.Or(e.Detail.ToolName, e.Title))
		case "vibe_export":
			var x struct {
				Outcome string `json:"outcome"`
				Error   *struct {
					Code string `json:"code"`
				} `json:"error"`
				SessionID string      `json:"session_id"`
				Usage     []vibeUsage `json:"usage"`
			}
			_ = json.Unmarshal([]byte(line), &x)
			res.SessionID = cmp.Or(x.SessionID, res.SessionID)
			res.HitTurnLimit = x.Outcome == "turn_limit"
			res.HitUsageLimit = x.Error != nil && (x.Error.Code == "usage_limit" || x.Error.Code == "model_billing_denied")
			if x.Usage != nil {
				u := &Usage{}
				for _, s := range x.Usage {
					u.InputTokens += max(s.Input-s.Cached, 0)
					u.CacheReadTokens += s.Cached
					u.OutputTokens += s.Output
				}
				res.Usage = u
			}
		}
	}
	return res
}

// timeVibe times Vibe's tool calls. The streamed output has an effect entry
// only once its call ended, so the call ends as that line arrives and lasts
// what Vibe measured, its update less its creation in milliseconds. A
// background process started through run_typescript counts only as that
// call (checked with 3.2.1).
func timeVibe(cs *calls, at time.Time, line string) {
	var e vibeEntry
	_ = json.Unmarshal([]byte(line), &e)
	if e.Type != "effect" {
		return
	}
	took := time.Duration(max(e.UpdatedAt-e.CreatedAt, 0)) * time.Millisecond
	cs.start(e.ID, cmp.Or(e.Detail.ToolName, e.Title), e.Detail.Input.Command, at.Add(-took))
	cs.end(e.ID, at)
}

// KeepsModelOnResume reports whether the client named name runs a resumed
// session on the model it began with, whatever the turn's Model: Vibe does,
// as it refuses --model with --resume (vibeArgs).
func KeepsModelOnResume(name string) bool { return name == "vibe" }
