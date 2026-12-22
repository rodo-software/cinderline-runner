package client

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// codex is the Codex CLI (checked with 0.167.0). It has no turn or step
// limit; the team's time limit bounds the turn.
var codex = kind{
	env: func(c *CLI, t Turn) []string { return codexEnv(c.Credential, t) },
	cmd: func(c *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", codexShell(c.RunnerLogin || t.OwnState && c.projectLogin()), tools.Path + "/bin/codex"}, codexArgs(t, c.MCPURL, c.BaseURL)...)
	},
	parse:       parseCodex,
	timeLine:    timeCodex,
	skillMounts: codexSkillMounts,
	stateDirs:   []string{"codex", "codex/skills"},
	// OpenAI's API, or the configured base URL's.
	hosts: func(c *CLI, _ Turn) []string {
		if c.BaseURL != "" {
			if hp := environment.HostPort(c.BaseURL); hp != "" {
				return []string{hp}
			}
			return nil
		}
		if c.Credential == "" {
			return []string{"api.openai.com:443", "chatgpt.com:443", "auth.openai.com:443"}
		}
		return []string{"api.openai.com:443"}
	},
}

// codexHome puts Codex's home dir on the state volume; codexShell makes it
// first, as Codex refuses a CODEX_HOME that does not exist, and puts rg on
// PATH, as Codex's npm package does from its codex-path dir (0.167.0).
const (
	codexHome  = "CODEX_HOME=" + StatePath + "/codex"
	codexMkdir = `mkdir -p "$CODEX_HOME" && `
	codexAuth  = `"$CODEX_HOME/auth.json"`
	// codexLoginShell removes a link a turn on the runner's sign-in left
	// (codexShell): codex login would follow it out of the volume, to a
	// path its container does not mount, and the sign-in would be lost. A
	// link to the project's own moved sign-in (codexSignInMove) stays: codex
	// login follows it, and a login that fails keeps the old sign-in.
	codexLoginShell = codexMkdir + `{ [ -e ` + codexAuth + ` ] || rm -f ` + codexAuth + `; } && ` + rgExec
)

// codexSignInDir is the folder of a project's state volume that holds its
// Codex sign-in, as codex/auth.json, once codexSignInMove moved it.
const codexSignInDir = "signin"

// codexSignInMove moves the project's Codex sign-in, on its state volume at
// /s, to a folder of its own, which a turn with Turn.OwnState can mount
// without the sessions next to it, and leaves a relative link for the other
// turns (Willem on CLR-516, answer A; decision 2026-12-22-own-client-state).
// A folder, not a file mount, as Codex renames a refreshed token into place
// (codexShell). A sign-in made again as a file is moved again. The old name
// is replaced by one rename, so a turn that reads it meanwhile always finds
// a sign-in.
const codexSignInMove = "mkdir -p /s/" + codexSignInDir + "/codex && chown " + workspace.AgentUser + " /s/" + codexSignInDir + " /s/" + codexSignInDir + "/codex && cd /s/codex && " +
	"{ [ ! -s auth.json ] || [ -L auth.json ] || " +
	"{ ln -f auth.json ../" + codexSignInDir + "/codex/auth.json && ln -sfn ../" + codexSignInDir + "/codex/auth.json auth.json.link && mv -f auth.json.link auth.json; }; }"

// codexShell starts Codex. On a sign-in at signInPath, the runner's or for a
// turn with Turn.OwnState the project's, it first links its auth.json to
// that one, unless there is a sign-in already: the link, or one of the
// project's own (a file, or codexSignInMove's link). The right link stays
// also when nothing is behind it, as in agyShell. A link, not a file
// mount as for Claude Code: Codex writes a refreshed token to a temporary file next to
// the link's target and renames it over the target (it resolves the link
// first), so the refresh lands in the sign-in's folder, while a rename onto
// a mount point fails and Codex has no fallback (read in 0.167.0 and
// 0.172.0, login/src/auth/storage.rs; decision
// 2026-11-30-runner-wide-credentials).
func codexShell(link bool) string {
	if !link {
		return codexMkdir + rgExec
	}
	const target = signInPath + "/codex/auth.json"
	return codexMkdir + `{ [ -s ` + codexAuth + ` ] || [ "$(readlink ` + codexAuth + `)" = ` + target + ` ] || ln -sfn ` +
		target + " " + codexAuth + `; } && ` + rgExec
}

// codexSkills is $CODEX_HOME/skills, the one skill root under CODEX_HOME.
const codexSkills = StatePath + "/codex/skills"

// codexSkillMounts mounts each package's skills/ read-only at
// $CODEX_HOME/skills/<name>, which Codex searches for SKILL.md. Plain skills
// only: a package's hooks need its plugin installed with features.plugins
// on, an install step and network on every turn (CLR-256, open point 2).
// The folder itself is a tmpfs, so the mount points stay out of the
// project's state volume and Codex can still write its system skills there.
func codexSkillMounts(t Turn) []string {
	var m []string
	for _, s := range t.Skills {
		if len(s.Skills) > 0 {
			m = append(m, s.mount(s.in("skills"), codexSkills+"/"+s.Name)...)
		}
	}
	// Beside the packages, in a folder no package's name can be.
	if t.Library != "" {
		m = append(m, "-v", filepath.Join(t.Library, "skills")+":"+codexSkills+workspace.LibrarySkillsPath+":ro")
	}
	if m == nil {
		return nil
	}
	return append([]string{"--mount", "type=tmpfs,dst=" + codexSkills}, m...)
}

// codexArgs is Codex's headless argv for one turn; the prompt goes in on
// stdin through "-". Options before the resume subcommand.
//
// Two startup fetches are off, as the turn needs neither and the proxy
// refuses their hosts (CLR-242, checked in 0.167.0 behind a logging proxy):
// features.plugins syncs OpenAI's curated plugins from github.com, and
// features.api_key_model_discovery fetches an API key run's model list from
// chatgpt.com instead of using the list bundled in the binary. A sign-in run
// reaches chatgpt.com anyway, one of its hosts. `codex exec` has no update
// check (only the TUI has).
func codexArgs(t Turn, mcpURL, baseURL string) []string {
	a := []string{"exec", "--json", "--dangerously-bypass-approvals-and-sandbox",
		"-c", "features.plugins=false", "-c", "features.api_key_model_discovery=false"}
	if t.Model != "" {
		a = append(a, "--model", t.Model)
	}
	if t.Effort != "" {
		a = append(a, "-c", "model_reasoning_effort="+strconv.Quote(t.Effort))
	}
	if baseURL != "" {
		a = append(a, "-c", "openai_base_url="+strconv.Quote(baseURL))
	}
	if t.Token != "" {
		a = append(a,
			"-c", "mcp_servers."+name.Name+".url="+strconv.Quote(mcpURL),
			"-c", "mcp_servers."+name.Name+".bearer_token_env_var="+strconv.Quote(tokenVar),
		)
	}
	if !t.readsRepository() {
		a = append(a, "-c", "project_doc_max_bytes=0")
	}
	for _, c := range t.connections() {
		a = append(a, "-c", "mcp_servers."+c+".url="+strconv.Quote(connectionURL(c)))
	}
	if t.SessionID != "" {
		a = append(a, "resume", t.SessionID)
	}
	a = append(a, "-")
	return a
}

// codexEnv is the agent container's environment for a Codex turn: the codex
// home dir on the state volume, the OpenAI API key and, for agents with
// Cinderline access, the scoped token.
func codexEnv(key string, t Turn) []string {
	env := []string{codexHome}
	if key != "" {
		env = append(env, "CODEX_API_KEY="+key)
	}
	return withToken(env, t)
}

// parseCodex reads Codex's JSON events from mixed stdout/stderr. Events that
// start with "{" and are valid JSON are parsed; the rest are ignored. The
// tool calls are the completed tool-call items, which the events name only
// by their type, except an MCP call, named as Codex names MCP tools for the
// model: mcp__<server>__<tool> (checked in the 0.167.0 binary). Its events
// name no model, except the error item of a server's reroute: that names
// the served model (codexReroute). An error that is the provider's HTTP 401
// or 403 in Codex's "unexpected status" form marks the turn SignedOut: the
// sign-in or key was refused (CLR-424), and a turn.completed clears it again:
// a turn that completed was not refused (decision
// 2026-12-16-signed-out-status-position).
func parseCodex(out string) Result {
	var res Result
	for _, line := range jsonLines(out) {
		var e struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Message  string `json:"message"` // an "error" event's own
			Failed   *struct {
				Message string `json:"message"` // a "turn.failed" event's
			} `json:"error"`
			Item *struct {
				Type, Text, Server, Tool, Message string
			} `json:"item"`
			Usage *struct {
				InputTokens           int `json:"input_tokens"`
				CachedInputTokens     int `json:"cached_input_tokens"`
				CacheWriteInputTokens int `json:"cache_write_input_tokens"`
				OutputTokens          int `json:"output_tokens"` // reasoning included
			} `json:"usage"`
		}
		_ = json.Unmarshal([]byte(line), &e)
		switch e.Type {
		case "thread.started":
			if res.SessionID == "" {
				res.SessionID = e.ThreadID
			}
		case "error":
			if codexAuthRefused.MatchString(e.Message) {
				res.SignedOut = true
			}
		case "turn.failed":
			if e.Failed != nil && codexAuthRefused.MatchString(e.Failed.Message) {
				res.SignedOut = true
			}
		case "item.completed":
			if e.Item == nil {
				break
			}
			switch it := e.Item; it.Type {
			case "error":
				if served, ok := codexReroute(it.Message); ok {
					res.ServedModel = served
				}
				if codexAuthRefused.MatchString(it.Message) {
					res.SignedOut = true
				}
			case "agent_message":
				if it.Text != "" {
					res.Report = strings.TrimSpace(it.Text)
				}
			default:
				res.countTool(codexTool(it.Type, it.Server, it.Tool))
			}
		case "turn.completed": // the thread's total so far, a resumed thread's earlier turns included; the last one wins
			// A completed turn was not refused: an "error" event before
			// it was one Codex retried past (decision
			// 2026-12-16-signed-out-status-position).
			res.SignedOut = false
			if u := e.Usage; u != nil {
				res.UsageTotal = true
				res.Usage = &Usage{
					InputTokens:      max(u.InputTokens-u.CachedInputTokens, 0),
					CacheReadTokens:  u.CachedInputTokens,
					CacheWriteTokens: u.CacheWriteInputTokens,
					OutputTokens:     u.OutputTokens,
				}
			}
		}
	}
	return res
}

// codexAuthRefused is Codex naming the provider's refusal of the turn's
// sign-in or key: the HTTP status where Codex puts it, its "unexpected
// status 401 Unauthorized: ..." error form (the shape its 0.167.0 output
// and tests hold). A bare 401 or 403 or a refusal word elsewhere in a
// message, a rate limit's "Requested 403" included, is no refusal, at the
// price that a real one worded differently is a plain failure and is
// retried (decision 2026-12-16-signed-out-status-position).
var codexAuthRefused = regexp.MustCompile(`(?i)unexpected status 40[13]\b`)

// codexReroute is the model a Codex error item's message says the server
// rerouted the turn to: "model rerouted: <from> -> <to> (<reason>)", as
// 0.167.0 prints a ModelRerouted notification; ok false for another error.
func codexReroute(msg string) (to string, ok bool) {
	rest, ok := strings.CutPrefix(msg, "model rerouted: ")
	_, rest, found := strings.Cut(rest, " -> ")
	to, _, _ = strings.Cut(rest, " (")
	return to, ok && found && to != ""
}

// codexTool is the name of a tool-call item of type typ, as the tool counts
// name it; "" for an item that is no tool call.
func codexTool(typ, server, tool string) string {
	switch typ {
	case "mcp_tool_call":
		if server != "" && tool != "" {
			return "mcp__" + server + "__" + tool
		}
		return typ
	case "command_execution", "file_change", "web_search":
		return typ
	}
	return ""
}

// timeCodex times Codex's tool calls from the item.started to the
// item.completed of the same item; a file_change has only the latter, so
// takes no time. A command that goes on running after its exec_command call
// returned completes its item when its process exits, or when the turn ends
// (checked in the 0.167.0 source). Nothing in the events marks it, so Codex
// reports no background shell.
func timeCodex(cs *calls, at time.Time, line string) {
	var e struct {
		Type string `json:"type"`
		Item struct {
			ID, Type, Command, Server, Tool string
		} `json:"item"`
	}
	_ = json.Unmarshal([]byte(line), &e)
	switch it := e.Item; e.Type {
	case "item.started":
		tool := codexTool(it.Type, it.Server, it.Tool)
		cs.start(it.ID, tool, it.Command, at)
	case "item.completed":
		cs.end(it.ID, at)
	}
}
