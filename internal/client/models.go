package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// The vendors' model lists the runner adds to a CLI's own for an API key
// (decision 2026-11-24-model-lists); variables so tests can serve them.
var (
	anthropicModels = "https://api.anthropic.com/v1/models?limit=1000"
	googleModels    = "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000"
	// vibeModels is the catalog Mistral Vibe itself fetches for its account
	// (vibe/core/model_catalog, 3.2.1), which no Vibe command prints.
	vibeModels = "https://api.mistral.ai/v1/model-catalog?surface=vibe-code"
)

// maxListBody is the most of a model list read; a longer one is not read.
const maxListBody = 4 << 20

// askScript is node's part in a listing: it starts the CLI (its argv), writes
// the request lines of $REQ to it and prints the CLI's JSON lines that
// answer them: a control_response to "models", or the JSON-RPC answer to
// each request of $REQ with an id above 0, in the order they come. Then its
// input ends and it exits by itself, so it runs no turn: killed, it would
// leave an OAuth refresh it started half done, holding its refresh lock
// (CLR-452). Claude Code and Codex app-server both exit on EOF; the
// time-out stops one that does not. Once a line is printed, a time-out or
// an early exit of the CLI is no failure: a missing rate-limit answer must
// not fail the model list; nor is a CLI that ends before reading the
// requests, whose close says the rest. The child gets no LD_LIBRARY_PATH:
// on musl, the tools' libraries are node's only.
const askScript = `const env={...process.env};delete env.LD_LIBRARY_PATH;delete env.REQ;
const want=new Set(process.env.REQ.split('\n').filter(l=>l).map(l=>JSON.parse(l).id).filter(id=>id>0));
const c=require('child_process').spawn(process.argv[1],process.argv.slice(2),{env,stdio:['pipe','pipe','inherit']});
let n=0;
setTimeout(()=>{c.kill();process.exit(n?0:2)},60000);
let buf='';
c.stdout.on('data',d=>{buf+=d;let i;while((i=buf.indexOf('\n'))>=0){const l=buf.slice(0,i);buf=buf.slice(i+1);let o;try{o=JSON.parse(l)}catch{continue}
const models=o.response&&o.response.request_id==='models';
if(models||want.delete(o.id)){console.log(l);n++;if(models||!want.size)c.stdin.end()}}});
c.on('close',()=>process.exit(n?0:3));
c.stdin.on('error',()=>{});
c.stdin.write(process.env.REQ);`

// The requests of a listing: Claude Code's initialize control request, as
// the Agent SDK's supportedModels sends it, and Codex app-server's
// initialize and model/list. A ChatGPT sign-in also asks its usage windows,
// without params, which every app-server from 0.100.0 to 0.174.0 takes
// (decision 2026-12-08-codex-usage-limits).
const (
	claudeAsk = `{"type":"control_request","request_id":"models","request":{"subtype":"initialize"}}` + "\n"
	codexAsk  = `{"id":0,"method":"initialize","params":{"clientInfo":{"name":"runner","version":"1"}}}` + "\n" +
		`{"method":"initialized"}` + "\n" +
		`{"id":1,"method":"model/list","params":{"limit":500}}` + "\n"
	codexLimitsAsk = `{"id":2,"method":"account/rateLimits/read"}` + "\n"
)

// Models are the models the CLI can run with its credential, its default
// first (decision 2026-11-24-model-lists): what the CLI itself lists for its
// account, asked in a short container of image with an empty state and its
// credential, limited to memory bytes, without a turn. For a Claude Code API
// key it is Anthropic's list after the CLI's default (Willem, CLR-218, answer B); for a Gemini API
// key, Google's generateContent models follow the CLI's list (decision
// all-gemini-models in the app repository). For Mistral Vibe it is the model
// catalog Vibe fetches with the key, asked directly. For Antigravity CLI it
// is `agy models` for its sign-in, in the order it prints. OpenCode has none: nil,
// nil, as its models are its providers'. c.Tools must be set.
//
// w is a Codex ChatGPT sign-in's usage windows, read in the same container
// (parseCodexWindows); nil for every other client, and for a Codex key.
func (c *CLI) Models(ctx context.Context, image string, memory int64) (ids []string, w *Windows, err error) {
	switch c.Name {
	case "claude":
		var out string
		if out, err = c.list(ctx, image, memory, append([]string{tools.Path + "/bin/node", "-e", askScript, tools.Path + "/bin/claude"}, claudeListArgs...), claudeAsk); err == nil {
			ids, err = parseClaudeModels(out)
		}
		if err == nil && c.Credential != "" && !ClaudeOAuth(c.Credential) {
			var api []string
			api, err = fetchIDs(ctx, anthropicModels, map[string]string{"x-api-key": c.Credential, "anthropic-version": "2023-06-01"}, anthropicIDs)
			ids = defaultFirst(ids[:min(1, len(ids))], api)
		}
	case "codex":
		argv := []string{tools.Path + "/bin/node", "-e", askScript, "sh", "-c", codexShell(c.RunnerLogin || c.projectLogin()), tools.Path + "/bin/codex"}
		if c.BaseURL != "" {
			argv = append(argv, "-c", "openai_base_url="+strconv.Quote(c.BaseURL))
		}
		ask := codexAsk
		if c.Credential == "" {
			ask += codexLimitsAsk
		}
		var out string
		if out, err = c.list(ctx, image, memory, append(argv, "app-server"), ask); err == nil {
			ids, err = parseCodexModels(out)
		}
		if err == nil && c.Credential == "" {
			w = parseCodexWindows(out)
		}
	case "gemini":
		var out string
		// No settings file here: the CLI takes its auth from the environment
		// (getAuthTypeFromEnv in 0.67.0: GEMINI_API_KEY, or Vertex's two
		// variables, which geminiEnv always sets), and models list reads
		// no MCP servers and no turn settings.
		argv := []string{"timeout", "60", tools.Path + "/bin/node", tools.Path + "/gemini/bundle/gemini.js", "models", "list", "--output-format", "json"}
		if out, err = c.list(ctx, image, memory, argv, ""); err == nil {
			ids, err = parseGeminiModels(out)
		}
		if err == nil && c.Credential != "" && !c.Vertex {
			var api []string
			api, err = fetchIDs(ctx, googleModels, map[string]string{"x-goog-api-key": c.Credential}, googleIDs)
			ids = defaultFirst(ids, api)
		}
	case "vibe":
		ids, err = fetchIDs(ctx, vibeModels, map[string]string{"Authorization": "Bearer " + c.Credential}, vibeIDs)
	case "agy":
		var out string
		if out, err = c.list(ctx, image, memory, []string{"timeout", "60", "sh", "-c", agyHome + ` && exec "$0" "$@"`, agyBin, "models"}, ""); err == nil {
			ids, err = parseAgyModels(out)
		}
	default:
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s models: %w", c.Name, err)
	}
	return ids, w, nil
}

// claudeListArgs start Claude Code to answer control requests on stdin.
var claudeListArgs = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--strict-mcp-config"}

// list runs argv in a container of image with the tools, the client's
// environment and a turn's hardening and memory limit, but on Docker's
// default network, as detection's key check; the request goes in as $REQ. Of
// the client's state it gets only the sign-in it runs on, writable, as the CLI
// may refresh it: the rest an agent may have written (decision
// 2026-12-23-no-agent-state).
// Every value of the environment goes by name: it may be the credential.
// argv must end by itself: stopping docker run leaves the container running.
// --init is for argv's timeout: busybox's runs the command in its own
// process, which as PID 1 would ignore the signal (CLR-537).
func (c *CLI) list(ctx context.Context, image string, memory int64, argv []string, req string) (string, error) {
	k := kinds[c.Name]
	if c.Name == "codex" && c.projectLogin() {
		if err := c.inStateVolume(ctx, codexSignInMove); err != nil {
			return "", fmt.Errorf("the project's sign-in: %w", err)
		}
	}
	mount := c.Tools
	env := slices.Concat(mount.Env, mount.OpenCodeEnv, k.env(c, Turn{}))
	if req != "" {
		env = append(env, "REQ="+req)
	}
	docker := slices.Concat([]string{"docker", "run", "--rm", "--init"}, environment.Hardening, environment.MemoryLimit(strconv.FormatInt(memory, 10)),
		[]string{"--user", workspace.AgentUser}, emptyStateMounts(c.Name), c.ownSignInMount(), mount.Args)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		docker = append(docker, "-e", name)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute) // argv stops the CLI after one
	defer cancel()
	return c.Exec(ctx, env, append(append(docker, image), argv...)...)
}

// parseClaudeModels reads Claude Code's answer to initialize: its models,
// each as the full id an alias resolves to, the current model first.
func parseClaudeModels(out string) ([]string, error) {
	for _, line := range jsonLines(out) {
		var r struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string `json:"request_id"`
				Error     string `json:"error"`
				Response  *struct {
					Models []struct {
						Value         string `json:"value"`
						ResolvedModel string `json:"resolvedModel"`
					} `json:"models"`
					CurrentModel string `json:"current_model"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &r) != nil || r.Type != "control_response" || r.Response.RequestID != "models" {
			continue
		}
		if r.Response.Response == nil {
			return nil, fmt.Errorf("initialize refused: %s", r.Response.Error)
		}
		ids := []string{}
		current := r.Response.Response.CurrentModel
		for _, m := range r.Response.Response.Models {
			id := m.ResolvedModel
			if id == "" && m.Value != "default" {
				id = m.Value
			}
			if m.Value == current && id != "" {
				current = id
			}
			if id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if current == "" || current == "default" {
			return ids, nil
		}
		return defaultFirst([]string{current}, ids), nil
	}
	return nil, errors.New("no answer to initialize")
}

// parseCodexModels reads Codex app-server's answer to model/list: the models
// it offers, hidden ones left out, its default first.
func parseCodexModels(out string) ([]string, error) {
	for _, line := range jsonLines(out) {
		var r struct {
			ID     *int `json:"id"`
			Result *struct {
				Data []struct {
					ID        string `json:"id"`
					Model     string `json:"model"`
					Hidden    bool   `json:"hidden"`
					IsDefault bool   `json:"isDefault"`
				} `json:"data"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &r) != nil || r.ID == nil || *r.ID != 1 {
			continue
		}
		if r.Result == nil {
			if r.Error != nil {
				return nil, fmt.Errorf("model/list refused: %s", r.Error.Message)
			}
			return nil, errors.New("model/list answered no result")
		}
		var def, ids []string
		for _, m := range r.Result.Data {
			id := m.Model
			if id == "" {
				id = m.ID
			}
			switch {
			case id == "" || m.Hidden || slices.Contains(ids, id):
			case m.IsDefault:
				def = []string{id}
			default:
				ids = append(ids, id)
			}
		}
		return defaultFirst(def, ids), nil
	}
	return nil, errors.New("no answer to model/list")
}

// parseCodexWindows reads Codex app-server's answer to account/rateLimits/read
// (id 2): the 5-hour and weekly windows of its codex bucket, rateLimits.
// A window is told by its length, within 5% as Codex's /status tells it,
// not by being primary or secondary; one of another length, or without a
// length or a reset resetTime takes, is left out. Nil: no answer; both windows nil: an answer
// without them, an error included, which holds nothing back (decision
// 2026-12-08-codex-usage-limits).
func parseCodexWindows(out string) *Windows {
	for _, line := range jsonLines(out) {
		var r struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal([]byte(line), &r) != nil || r.ID == nil || *r.ID != 2 {
			continue
		}
		var res struct {
			RateLimits struct {
				Primary, Secondary *codexWindow
			} `json:"rateLimits"`
		}
		w := &Windows{}
		if json.Unmarshal(r.Result, &res) != nil {
			return w
		}
		for _, cw := range []*codexWindow{res.RateLimits.Primary, res.RateLimits.Secondary} {
			if cw == nil || cw.UsedPercent == nil || cw.Minutes == nil || resetTime(cw.ResetsAt).IsZero() {
				continue
			}
			win := &Window{Utilization: *cw.UsedPercent / 100, ResetsAt: resetTime(cw.ResetsAt)}
			switch m := *cw.Minutes; {
			case m*100 >= 95*300 && m*100 <= 105*300:
				w.FiveHour = win
			case m*100 >= 95*10080 && m*100 <= 105*10080:
				w.SevenDay = win
			}
		}
		return w
	}
	return nil
}

// codexWindow is one window of Codex app-server's rateLimits.
type codexWindow struct {
	UsedPercent *float64 `json:"usedPercent"` // an integer in 0.167.0; a float is read too
	Minutes     *int64   `json:"windowDurationMins"`
	ResetsAt    int64    `json:"resetsAt"` // Unix seconds
}

// parseGeminiModels reads `gemini models list --output-format json`: a JSON
// array, printed over several lines, whose first entry is the CLI's default.
func parseGeminiModels(out string) ([]string, error) {
	for i := 0; i < len(out); i++ {
		if out[i] != '[' || i > 0 && out[i-1] != '\n' {
			continue
		}
		var list []struct {
			ModelID string `json:"modelId"`
		}
		if json.NewDecoder(strings.NewReader(out[i:])).Decode(&list) != nil {
			continue
		}
		ids := []string{}
		for _, m := range list {
			if m.ModelID != "" && !slices.Contains(ids, m.ModelID) {
				ids = append(ids, m.ModelID)
			}
		}
		return ids, nil
	}
	return nil, errors.New("no model list")
}

// agyModel is a line of `agy models`: a model's slug, a tab and its name.
var agyModel = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*)\t`)

// parseAgyModels reads `agy models`: one model per line, as it prints them
// (checked with 1.5.26); other lines, such as its progress, are not models.
func parseAgyModels(out string) ([]string, error) {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if m := agyModel.FindStringSubmatch(line); m != nil && !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	if ids == nil {
		return nil, errors.New("no model list")
	}
	return ids, nil
}

// defaultFirst is first, then the ids of rest not in it; never nil.
func defaultFirst(first, rest []string) []string {
	out := append([]string{}, first...)
	for _, id := range rest {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// anthropicIDs are the ids of Anthropic's model list.
func anthropicIDs(body io.Reader) ([]string, error) {
	var list struct {
		Data *[]struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(body).Decode(&list); err != nil || list.Data == nil {
		return nil, fmt.Errorf("not a model list: %v", err)
	}
	ids := []string{}
	for _, m := range *list.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// googleIDs are the Gemini API's models that generate content, without
// their "models/" prefix.
func googleIDs(body io.Reader) ([]string, error) {
	var list struct {
		Models *[]struct {
			Name    string   `json:"name"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.NewDecoder(body).Decode(&list); err != nil || list.Models == nil {
		return nil, fmt.Errorf("not a model list: %v", err)
	}
	ids := []string{}
	for _, m := range *list.Models {
		if slices.Contains(m.Methods, "generateContent") {
			ids = append(ids, strings.TrimPrefix(m.Name, "models/"))
		}
	}
	return ids, nil
}

// vibeIDs are the models of Mistral's catalog that Vibe offers, as Vibe
// reads it (vibe/core/config/layers/model_catalog.py, 3.2.1): those with
// function calling, served by Mistral, and not kept for a plan the account
// may lack. The recommended one first, which Vibe runs by default.
func vibeIDs(body io.Reader) ([]string, error) {
	var list struct {
		Models *[]struct {
			ID           string          `json:"id"`
			Recommended  bool            `json:"recommended"`
			Requires     json.RawMessage `json:"requires"`
			Provider     json.RawMessage `json:"provider"`
			Capabilities struct {
				FunctionCalling bool `json:"function_calling"`
			} `json:"capabilities"`
		} `json:"models"`
	}
	if err := json.NewDecoder(body).Decode(&list); err != nil || list.Models == nil {
		return nil, fmt.Errorf("not a model catalog: %v", err)
	}
	none := func(r json.RawMessage) bool { return len(r) == 0 || string(r) == "null" }
	var def, ids []string
	for _, m := range *list.Models {
		switch {
		case m.ID == "" || !m.Capabilities.FunctionCalling || !none(m.Requires) || !none(m.Provider) && string(m.Provider) != `"mistral"`:
		case m.Recommended && def == nil:
			def = []string{m.ID}
		default:
			ids = append(ids, m.ID)
		}
	}
	return defaultFirst(def, ids), nil
}

// fetchIDs is the ids of the model list at url, asked with headers, read by
// parse. shortcut: one page; both vendors list fewer models than a page holds.
func fetchIDs(ctx context.Context, url string, headers map[string]string, parse func(io.Reader) ([]string, error)) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("answered %s", resp.Status)
	}
	return parse(io.LimitReader(resp.Body, maxListBody))
}
