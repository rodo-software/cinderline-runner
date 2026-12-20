package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// opencode is OpenCode. It has no turn limit to hit (see opencodeConfig).
// A turn reaches OpenRouter, or the runner's provider its model names.
var opencode = kind{
	libs: true,
	env: func(c *CLI, t Turn) []string {
		p, _ := c.provider(t)
		return opencodeEnv(c.Credential, t, c.MCPURL, p)
	},
	cmd: func(_ *CLI, t Turn, _ string) []string {
		return append([]string{"sh", "-c", rgExec, tools.Path + "/bin/opencode"}, opencodeArgs(t)...)
	},
	parse:    parseOpenCode,
	timeLine: timeOpenCode,
	hosts: func(c *CLI, t Turn) []string {
		if p, _ := c.provider(t); p != nil {
			_, hp := environment.ProviderURL(p.BaseURL)
			return []string{hp}
		}
		return []string{"openrouter.ai:443"}
	},
	check: func(c *CLI, t Turn) error {
		_, err := c.provider(t)
		return err
	},
}

// rgExec runs the CLI ("$0") with the tools volume's rg first on the image's
// PATH, which `docker run -e PATH` would replace. OpenCode looks for rg on
// PATH and else downloads it from github.com, which the egress proxy refuses
// (CLR-251, read from 1.19.5); Codex's shell commands call rg.
const rgExec = `export PATH="` + tools.RgDir + `:$PATH" && exec "$0" "$@"`

// providerKeyVar holds a provider's key in the agent container; the config
// names it, as OPENROUTER_API_KEY for OpenRouter.
var providerKeyVar = strings.ToUpper(name.Name) + "_PROVIDER_KEY"

// namedProvider is a turn's own provider: its name and model id, from the
// turn's "<provider>/<model id>".
type namedProvider struct {
	Provider
	name, model string
}

// provider is the runner's provider the turn's model names, on the turn's
// server when it has one; nil for
// OpenRouter, which a model without a provider uses too. The error says
// why the turn cannot start: the runner lacks the provider or the project OpenRouter's key.
func (c *CLI) provider(t Turn) (*namedProvider, error) {
	n, model, ok := strings.Cut(t.Model, "/")
	if !ok || n == "openrouter" {
		if c.Credential == "" {
			return nil, errors.New("neither the project nor the runner has an OpenRouter key for OpenCode")
		}
		return nil, nil
	}
	p, ok := c.Providers[n]
	if !ok {
		return nil, fmt.Errorf("model provider %q is not configured on this runner (add-provider)", n)
	}
	if t.Server != nil {
		p = *t.Server
	}
	return &namedProvider{p, n, model}, nil
}

// opencodeArgs is OpenCode's headless argv for one turn; the prompt goes in
// on stdin. OpenCode names the session itself, so only a continued turn
// passes --session. --auto approves every permission not denied, as Claude
// Code's --dangerously-skip-permissions, and a --title saves a call to a
// title model (checked with 1.19.5).
func opencodeArgs(t Turn) []string {
	// The title is only shown in OpenCode's own session list, which nobody reads.
	a := []string{"run", "--format", "json", "--auto", "--title", name.Name}
	if t.Model != "" {
		a = append(a, "--model", t.Model)
	}
	if t.Effort != "" {
		a = append(a, "--variant", t.Effort)
	}
	if t.SessionID != "" {
		a = append(a, "--session", t.SessionID)
	}
	return a
}

// opencodeConfig is OpenCode's inline config (OPENCODE_CONFIG_CONTENT): the
// turn's provider, OpenRouter or p, its key and the scoped token read from
// the environment, the
// cinderline MCP server only for agents with a token, the skill packages,
// and the team's
// max_turns as the steps of the default build agent. After that many steps
// OpenCode asks the model for a text-only answer, so a turn ends with a
// report instead of an error.
//
// p is declared with OpenCode's bundled @ai-sdk/openai-compatible package,
// so nothing is installed at run time, and with the turn's model, as
// OpenCode drops a config provider without models (provider.ts, 1.19.5).
// This is the deprecated "provider" key, which 1.19.5 reads.
func opencodeConfig(t Turn, mcpURL string, p *namedProvider) string {
	mcp := map[string]any{}
	if t.Token != "" {
		mcp[name.Name] = map[string]any{
			"type":    "remote",
			"url":     mcpURL,
			"headers": map[string]string{"Authorization": "Bearer {env:" + tokenVar + "}"},
			"oauth":   false,
		}
	}
	for _, c := range t.connections() {
		// No OAuth: the gateway signs in, and else a 401 starts OpenCode's sign-in flow.
		mcp[c] = map[string]any{"type": "remote", "url": connectionURL(c), "oauth": false}
	}
	openrouter := map[string]any{"options": map[string]string{"apiKey": "{env:OPENROUTER_API_KEY}"}}
	// The OpenRouter model too, as the bundled catalog lacks models listed
	// after it (CLR-481); OpenCode merges an empty entry into a catalogued
	// model's, so its data stays (checked with 1.19.5).
	if m, ok := strings.CutPrefix(t.Model, "openrouter/"); ok && m != "" {
		openrouter["models"] = map[string]any{m: map[string]any{}}
	}
	provider := map[string]any{"openrouter": openrouter}
	if p != nil {
		base, _ := environment.ProviderURL(p.BaseURL)
		options := map[string]string{"baseURL": base}
		if p.Key != "" {
			options["apiKey"] = "{env:" + providerKeyVar + "}"
		}
		provider = map[string]any{p.name: map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    p.name,
			"options": options,
			"models":  map[string]any{p.model: map[string]any{}},
		}}
	}
	cfg := map[string]any{
		"$schema":    "https://opencode.ai/config.json",
		"autoupdate": false,
		"provider":   provider,
		"agent":      map[string]any{"build": map[string]int{"steps": t.MaxTurns}},
		"mcp":        mcp,
	}
	// Each skill package's skills/, and its plugin files, which OpenCode
	// imports by path without an npm install (CLR-256). A plugin may also
	// register the package's skills; OpenCode then has them twice by name.
	// The library skills come first: of two skills of one name OpenCode
	// keeps the later path's, so a package's wins, as in Gemini CLI.
	var paths, plugins []string
	if t.Library != "" {
		paths = append(paths, workspace.LibrarySkillsPath+"/skills")
	}
	for _, s := range t.Skills {
		if len(s.Skills) > 0 {
			paths = append(paths, path.Join(s.root(), "skills"))
		}
		for _, f := range s.Plugins {
			plugins = append(plugins, path.Join(s.root(), f))
		}
	}
	if paths != nil {
		cfg["skills"] = map[string][]string{"paths": paths}
	}
	if plugins != nil {
		cfg["plugin"] = plugins
	}
	out, _ := json.Marshal(cfg)
	return string(out)
}

// opencodeEnv is the agent container's environment for an OpenCode turn:
// its data dir (the sessions), config, state and cache dirs on the state
// volume (an image without a home for the agent user leaves HOME at /,
// where OpenCode cannot make ~/.local/state or ~/.cache), no fetch
// of the model catalog from models.opencode.ai (the egress proxy refuses it
// on every turn; OpenCode then uses the catalog built into its pinned
// version, and the config declares the turn's model), the
// project's OpenRouter key or, for a turn on its own provider p, only that
// provider's key if it has one, the config and, for agents with Cinderline
// access, the scoped token. Agents without it skip the project's AGENTS.md
// and opencode.json (app repository decision
// 2026-11-05-workers-skip-project-files); the config above still applies.
func opencodeEnv(key string, t Turn, mcpURL string, p *namedProvider) []string {
	env := []string{"XDG_DATA_HOME=" + StatePath + "/opencode/data", "XDG_CONFIG_HOME=" + StatePath + "/opencode/config",
		"XDG_STATE_HOME=" + StatePath + "/opencode/state", "XDG_CACHE_HOME=" + StatePath + "/opencode/cache", "OPENCODE_DISABLE_MODELS_FETCH=1"}
	switch {
	case p == nil:
		env = append(env, "OPENROUTER_API_KEY="+key)
	case p.Key != "":
		env = append(env, providerKeyVar+"="+p.Key)
	}
	env = append(env, "OPENCODE_CONFIG_CONTENT="+opencodeConfig(t, mcpURL, p))
	return withToken(env, t, "OPENCODE_DISABLE_PROJECT_CONFIG=1")
}

// parseOpenCode reads OpenCode's JSON events: the session, the text of the
// last message with text, the usage summed over the steps (nil without
// steps) and the tool calls, its tool_use events. stdout and stderr are
// mixed, so only lines that parse as JSON count. No event names a model that
// served the turn: 1.19.5 drops the provider's answer's model (CLR-417).
func parseOpenCode(out string) Result {
	var res Result
	var report []string
	last := ""
	for _, line := range jsonLines(out) {
		var e struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionID"`
			Part      *struct {
				MessageID string   `json:"messageID"`
				Text      string   `json:"text"`
				Tool      string   `json:"tool"`
				Cost      *float64 `json:"cost"`
				Tokens    struct {
					Input, Output, Reasoning int
					Cache                    struct{ Read, Write int }
				} `json:"tokens"`
			} `json:"part"`
		}
		_ = json.Unmarshal([]byte(line), &e) // a field of another type stays empty
		if res.SessionID == "" {
			res.SessionID = e.SessionID
		}
		p := e.Part
		switch {
		case p == nil:
		case e.Type == "text" && p.Text != "":
			if p.MessageID != last {
				last, report = p.MessageID, nil
			}
			report = append(report, strings.TrimSpace(p.Text))
		case e.Type == "tool_use":
			res.countTool(p.Tool)
		case e.Type == "step_finish":
			if res.Usage == nil {
				res.Usage = &Usage{}
			}
			u, tk := res.Usage, p.Tokens
			u.InputTokens += tk.Input
			u.OutputTokens += tk.Output + tk.Reasoning // reasoning is billed as output
			u.CacheReadTokens += tk.Cache.Read
			u.CacheWriteTokens += tk.Cache.Write
			if c := p.Cost; c != nil {
				if u.CostUSD != nil {
					*c += *u.CostUSD
				}
				u.CostUSD = c
			}
		}
	}
	res.Report = strings.Join(report, "\n\n")
	return res
}

// timeOpenCode times OpenCode's tool calls. It prints a call once, as its
// tool_use event when it completed or failed, so the call ends as that line
// arrives and lasts what the CLI measured, its state's end less its start
// in milliseconds of one process's clock. Its bash tool has no background
// mode (checked in the 1.19.5 source).
func timeOpenCode(cs *calls, at time.Time, line string) {
	var e struct {
		Type string `json:"type"`
		Part struct {
			ID, Tool string
			State    struct {
				Input struct{ Command string } // a tool's other input of that name but another type stays empty
				Time  struct{ Start, End int64 }
			} `json:"state"`
		} `json:"part"`
	}
	_ = json.Unmarshal([]byte(line), &e)
	if p := e.Part; e.Type == "tool_use" {
		took := time.Duration(max(p.State.Time.End-p.State.Time.Start, 0)) * time.Millisecond
		cs.start(p.ID, p.Tool, p.State.Input.Command, at.Add(-took))
		cs.end(p.ID, at)
	}
}
