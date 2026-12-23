package client

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// gemini is the Gemini CLI (checked with 0.67.0), run by the tools volume's
// node. The shell links the settings file first.
var gemini = kind{
	libs: true,
	env:  func(c *CLI, t Turn) []string { return geminiEnv(c.Credential, c.Vertex, t, c.MCPURL) },
	cmd: func(c *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", geminiShell, tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js"}, geminiArgs(t)...)
	},
	parse:       parseGemini,
	timeLine:    timeGemini,
	skillMounts: geminiSkillMounts,
	stateDirs:   []string{"gemini", "gemini/.gemini", "gemini/.gemini/extensions", "gemini/.agents", "gemini/.agents/skills"},
	// The Gemini API, or Vertex AI's global endpoint for an express-mode key.
	hosts: func(c *CLI, _ Turn) []string {
		if c.Vertex {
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
// level deep (skillFolderMounts). Both folders are a tmpfs, so the mount
// points stay out of the project's state volume.
func geminiSkillMounts(t Turn) []string {
	var ext []string
	for _, s := range t.Skills {
		if s.Extension {
			ext = append(ext, s.mount(s.in(""), geminiExtensions+"/"+s.Name)...)
		}
	}
	var m []string
	if ext != nil {
		m = append(append(m, "--mount", "type=tmpfs,dst="+geminiExtensions), ext...)
	}
	m = append(m, skillFolderMounts(t, geminiSkills, func(s SkillMount) bool { return s.Extension })...)
	return m
}

// geminiSettingsFile is the turn's settings in the container's own /tmp, gone
// with the container: the content differs per turn and the state volume is
// shared by the project's parallel turns, so the file itself never goes there
// (CLR-460), as agyMCPFile does not.
const geminiSettingsFile = "/tmp/" + name.Name + "-gemini-settings.json"

// geminiSettingsLink is where Gemini CLI reads its user settings file,
// $GEMINI_CLI_HOME/.gemini/settings.json: fixed in 0.67.0 (Storage.
// getGlobalSettingsPath over homedir(), which GEMINI_CLI_HOME sets), with no
// variable or flag to move it. The shell links it to geminiSettingsFile and
// leaves a link that is right; every container writes its own file and reads it
// through the same link, so parallel turns never read each other's.
const geminiSettingsLink = `"$GEMINI_CLI_HOME/.gemini/settings.json"`

// geminiShell writes the settings of geminiSettingsVar to the container's own
// /tmp, links the CLI's settings file to it unless it already points there (a
// turn may have pointed it elsewhere, CLR-569), and runs the CLI.
var geminiShell = `mkdir -p "$GEMINI_CLI_HOME/.gemini" && printf '%s' "$` + geminiSettingsVar + `" > ` + geminiSettingsFile + ` && { [ "$(readlink ` + geminiSettingsLink + `)" = ` + geminiSettingsFile + ` ] || ln -sfn ` + geminiSettingsFile + ` ` + geminiSettingsLink + `; } && exec "$0" "$@"`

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
	servers := map[string]any{}
	if t.readsRepository() {
		// shortcut: workers read the repository's GEMINI.md, which Gemini CLI
		// 0.67.0 always loads; upgrade when it offers a switch.
		cfg["context"] = map[string][]string{"fileName": []string{"AGENTS.md", "GEMINI.md"}}
	}
	if t.Token != "" {
		servers[name.Name] = map[string]any{
			"httpUrl": mcpURL,
			"headers": map[string]string{"Authorization": "Bearer $" + tokenVar},
		}
	}
	for _, c := range t.connections() {
		servers[c] = map[string]any{"httpUrl": connectionURL(c)}
	}
	if len(servers) > 0 {
		cfg["mcpServers"] = servers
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
// for agents with Cinderline access, the scoped token. A key is always set:
// Gemini CLI has no sign-in here (decision 2026-12-08-no-gemini-sign-in).
func geminiEnv(key string, vertex bool, t Turn, mcpURL string) []string {
	env := []string{geminiHome}
	if vertex {
		env = append(env, "GOOGLE_GENAI_USE_VERTEXAI=true", "GOOGLE_API_KEY="+key)
	} else {
		env = append(env, "GEMINI_API_KEY="+key)
	}
	env = append(env, geminiSettingsVar+"="+geminiSettingsWithAuth(t, mcpURL, geminiAuthType(vertex)))
	return withToken(env, t)
}

// parseGemini reads Gemini CLI's JSON events from mixed stdout/stderr.
// Only lines that start with "{" and are valid JSON are parsed; the rest
// are ignored. The tool calls are the tool_use events. The served model is
// the result's stats.models key of the most output tokens: Gemini CLI keys
// them by the response's modelVersion, else the model it asked for, helper
// models (router, compressor) beside the main one (checked in 0.67.0).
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
				Models      map[string]struct {
					Output int `json:"output_tokens"`
				} `json:"models"`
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
				out := map[string]int{}
				for m, s := range u.Models {
					out[m] = s.Output
				}
				res.ServedModel = mostOutput(out)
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
