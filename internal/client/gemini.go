package client

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// gemini is the Gemini CLI (checked with 0.67.0), run by the tools volume's
// node. The shell writes the settings file first.
var gemini = kind{
	libs: true,
	env:  func(c *CLI, t Turn) []string { return geminiEnv(c.Credential, c.Vertex, t, c.MCPURL) },
	cmd: func(c *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", geminiShell(`"$`+geminiSettingsVar+`"`, c.RunnerLogin), tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js"}, geminiArgs(t)...)
	},
	parse:       parseGemini,
	timeLine:    timeGemini,
	skillMounts: geminiSkillMounts,
	stateDirs:   []string{"gemini", "gemini/.gemini", "gemini/.gemini/extensions", "gemini/.agents", "gemini/.agents/skills"},
	// The Gemini API, or Vertex AI's global endpoint for an express-mode key.
	// Not www.googleapis.com: a sign-in turn fetches the account's email from
	// it only when no account is cached (login caches it), for telemetry,
	// and runs on without it (0.67.0, CLR-252, decision
	// 2026-11-25-client-own-traffic).
	hosts: func(c *CLI, _ Turn) []string {
		switch {
		case c.Credential == "":
			return []string{"generativelanguage.googleapis.com:443", "cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443"}
		case c.Vertex:
			return []string{"aiplatform.googleapis.com:443"}
		}
		return []string{"generativelanguage.googleapis.com:443"}
	},
}

// geminiHome puts Gemini CLI's home on the state volume.
const geminiHome = "GEMINI_CLI_HOME=" + StatePath + "/gemini"

// geminiExtensions and geminiSkills are the folders of GEMINI_CLI_HOME
// that Gemini CLI loads extensions and skills from without an install step.
const (
	geminiExtensions = StatePath + "/gemini/.gemini/extensions"
	geminiSkills     = StatePath + "/gemini/.agents/skills"
)

// geminiSkillMounts loads each package as fully as Gemini CLI can without an
// install step or network (CLR-256): one with gemini-extension.json as an
// extension, which brings its skills, context file and hooks; any other as
// plain skills, one mount per skill folder, as Gemini CLI looks only one
// level deep. Skill folders are not namespaced there, so a skill whose name
// an earlier package's took is left out (the run logs it), and so is a
// library skill of a name a package's skill took. Both folders are
// a tmpfs, so the mount points stay out of the project's state volume.
func geminiSkillMounts(t Turn) []string {
	var ext, skills []string
	taken := map[string]bool{}
	for _, s := range t.Skills {
		if s.Extension {
			ext = append(ext, s.mount(s.in(""), geminiExtensions+"/"+s.Name)...)
			continue
		}
		for _, k := range s.Skills {
			if !taken[k] {
				taken[k] = true
				skills = append(skills, s.mount(s.in("skills/"+k), geminiSkills+"/"+k)...)
			}
		}
	}
	// A package's skill of the same name wins (the run logs it).
	for _, k := range t.LibrarySkills {
		if !taken[k] {
			taken[k] = true
			skills = append(skills, "-v", filepath.Join(t.Library, "skills", k)+":"+geminiSkills+"/"+k+":ro")
		}
	}
	var m []string
	if ext != nil {
		m = append(append(m, "--mount", "type=tmpfs,dst="+geminiExtensions), ext...)
	}
	if skills != nil {
		m = append(append(m, "--mount", "type=tmpfs,dst="+geminiSkills), skills...)
	}
	return m
}

// geminiShell writes settings, a shell word, as the user settings file and
// runs the CLI. On the runner's sign-in it first copies the runner's cached
// Google account, if it has one: without one Gemini CLI asks
// www.googleapis.com for the account's email, which the proxy refuses and
// Cinderline would then ask about on every issue (Willem on CLR-335, answer
// A; decision 2026-11-30-runner-wide-credentials).
func geminiShell(settings string, runnerLogin bool) string {
	copyAccount := ""
	if runnerLogin {
		copyAccount = `{ cp ` + runnerSignIn + `/gemini/.gemini/google_accounts.json "$GEMINI_CLI_HOME/.gemini/" 2>/dev/null || :; } && `
	}
	return `mkdir -p "$GEMINI_CLI_HOME/.gemini" && ` + copyAccount + `printf '%s' ` + settings + ` > "$GEMINI_CLI_HOME/.gemini/settings.json" && exec "$0" "$@"`
}

// geminiArgs is Gemini CLI's headless argv for one turn; the prompt goes in
// on stdin through "-p". Options before a possible --resume.
func geminiArgs(t Turn) []string {
	a := []string{"-p", "", "--output-format", "stream-json", "--yolo", "--skip-trust"}
	if t.Model != "" {
		a = append(a, "--model", t.Model)
	}
	if t.SessionID != "" {
		a = append(a, "--resume", t.SessionID)
	}
	return a
}

// geminiSettingsWithAuth builds the user settings file content with an
// explicit auth type. The settings go to the user settings file. A system
// settings file is skipped unless its folder is owned by root, and the
// repository's own .gemini/settings.json is ignored. Headless mode refuses
// an untrusted folder (exit 55); hence --skip-trust. The turn limit exits 53
// with a result of type FatalTurnLimitedError.
func geminiSettingsWithAuth(t Turn, mcpURL string, authType string) string {
	sec := map[string]any{"auth": map[string]string{"selectedType": authType}}
	cfg := map[string]any{"security": sec}
	if t.MaxTurns > 0 {
		cfg["model"] = map[string]int{"maxSessionTurns": t.MaxTurns}
	}
	cfg["general"] = map[string]bool{"enableAutoUpdate": false, "enableAutoUpdateNotification": false}
	// Else 0.67.0 posts usage logs to play.googleapis.com (CLR-252).
	cfg["privacy"] = map[string]bool{"usageStatisticsEnabled": false}
	if t.Token != "" {
		// shortcut: workers read the repository's GEMINI.md, which Gemini CLI
		// 0.67.0 always loads; upgrade when it offers a switch.
		cfg["context"] = map[string][]string{"fileName": []string{"AGENTS.md", "GEMINI.md"}}
		cfg["mcpServers"] = map[string]any{name.Name: map[string]any{
			"httpUrl": mcpURL,
			"headers": map[string]string{"Authorization": "Bearer $" + tokenVar},
		}}
	}
	s, _ := json.Marshal(cfg)
	return string(s)
}

func geminiAuthType(vertex bool) string {
	if vertex {
		return "vertex-ai"
	}
	return "gemini-api-key"
}

// geminiSettingsVar is the environment variable that holds the settings JSON.
var geminiSettingsVar = strings.ToUpper(name.Name) + "_GEMINI_SETTINGS"

// geminiEnv is the agent container's environment for a Gemini turn: the Gemini
// CLI home on the state volume, the project's key (either as GEMINI_API_KEY or,
// for Vertex, as GOOGLE_API_KEY with Vertex switched on), the settings and,
// for agents with Cinderline access, the scoped token.
// When key is empty no key variables are set and the auth type is oauth-personal:
// the stored Google login on the state volume is used instead.
func geminiEnv(key string, vertex bool, t Turn, mcpURL string) []string {
	env := []string{geminiHome}
	auth := geminiAuthType(vertex)
	switch {
	case key == "":
		auth = "oauth-personal"
	case vertex:
		env = append(env, "GOOGLE_GENAI_USE_VERTEXAI=true", "GOOGLE_API_KEY="+key)
	default:
		env = append(env, "GEMINI_API_KEY="+key)
	}
	env = append(env, geminiSettingsVar+"="+geminiSettingsWithAuth(t, mcpURL, auth))
	return withToken(env, t)
}

// parseGemini reads Gemini CLI's JSON events from mixed stdout/stderr.
// Only lines that start with "{" and are valid JSON are parsed; the rest
// are ignored. The tool calls are the tool_use events.
func parseGemini(out string) Result {
	var res Result
	var report []string
	for _, line := range jsonLines(out) {
		var e struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
			ToolName  string `json:"tool_name"`
			Role      string `json:"role"`
			Content   string `json:"content"`
			Status    string `json:"status"`
			Error     *struct {
				Type string `json:"type"`
			} `json:"error"`
			Stats *struct {
				Input       int `json:"input"`
				InputCached int `json:"cached"`
				Total       int `json:"total_tokens"`
				InputTotal  int `json:"input_tokens"`
			} `json:"stats"`
		}
		_ = json.Unmarshal([]byte(line), &e)
		switch e.Type {
		case "init":
			if res.SessionID == "" {
				res.SessionID = e.SessionID
			}
		case "message":
			if e.Role == "assistant" && e.Content != "" {
				report = append(report, e.Content)
			}
		case "tool_use":
			report = nil
			res.countTool(e.ToolName)
		case "result":
			if e.Status == "error" && e.Error != nil && e.Error.Type == "FatalTurnLimitedError" {
				res.HitTurnLimit = true
			}
			if u := e.Stats; u != nil {
				res.Usage = &Usage{
					InputTokens:     u.Input,
					CacheReadTokens: u.InputCached,
					OutputTokens:    max(u.Total-u.InputTotal, 0),
				}
			}
		}
	}
	res.Report = strings.TrimSpace(strings.Join(report, ""))
	return res
}

// timeGemini times Gemini CLI's tool calls from a tool_use event to the
// tool_result of the same tool_id. A run_shell_command with is_background
// returns at once, and stream-json shows no end of the shell, so it counts
// until the turn ends (checked with 0.67.0).
func timeGemini(cs *calls, at time.Time, line string) {
	var e struct {
		Type     string `json:"type"`
		ToolName string `json:"tool_name"`
		ToolID   string `json:"tool_id"`
		Params   struct {
			Command    string
			Background bool `json:"is_background"`
		} `json:"parameters"` // a tool's other parameter of that name but another type stays empty
	}
	_ = json.Unmarshal([]byte(line), &e)
	switch e.Type {
	case "tool_use":
		if c := cs.start(e.ToolID, e.ToolName, e.Params.Command, at); c != nil && e.Params.Background && e.ToolName == "run_shell_command" {
			c.background = true
		}
	case "tool_result":
		cs.end(e.ToolID, at)
	}
}
