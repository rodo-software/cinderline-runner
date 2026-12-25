package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
)

// CLR-359, decision 2026-12-04-debug-mcp: the debug MCP server on POST /mcp,
// behind its own bearer token, with read-only tools over the transcripts and
// the runner's log.

// debugToken is dir's debug token, made if missing.
func debugToken(t *testing.T, dir string) string {
	t.Helper()
	tok, err := DebugToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// mcpPost posts body to /mcp on h with the bearer token ("" for none).
func mcpPost(h http.Handler, bearer, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Host = "127.0.0.1:7420"
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range header {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type rpcAnswer struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

// rpc sends one request and returns its answer.
func rpc(t *testing.T, h http.Handler, tok, method, params string) rpcAnswer {
	t.Helper()
	w := mcpPost(h, tok, fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q,"params":%s}`, method, params), nil)
	var a rpcAnswer
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &a) != nil || a.ID != 7 {
		t.Fatalf("%s = %d, %q: %s", method, w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	return a
}

// tool calls a tool and decodes its answer's text into v; it returns the
// text and whether the tool said it failed.
func tool(t *testing.T, h http.Handler, tok, name, args string, v any) (text string, failed bool) {
	t.Helper()
	a := rpc(t, h, tok, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, args))
	var res struct {
		Content []struct{ Type, Text string }
		IsError bool
	}
	if a.Error != nil || json.Unmarshal(a.Result, &res) != nil || len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("%s = %s, error %+v", name, a.Result, a.Error)
	}
	if v != nil && !res.IsError {
		if err := json.Unmarshal([]byte(res.Content[0].Text), v); err != nil {
			t.Fatalf("%s answered %q: %v", name, res.Content[0].Text, err)
		}
	}
	return res.Content[0].Text, res.IsError
}

func TestDebugMCPAccess(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, port, Handlers{})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	page := token(t, dir)
	// Until the debug token is made, nothing gets in: not the page's token either.
	for _, bearer := range []string{"", page, strings.Repeat("0", 64)} {
		if w := mcpPost(h, bearer, ping, nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "debug-mcp") {
			t.Errorf("no debug token, bearer %q = %d %q, want 401 naming debug-mcp", bearer, w.Code, w.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "debug-token")); err == nil {
		t.Fatal("a request made the debug token")
	}
	tok := debugToken(t, dir)
	if w := mcpPost(h, tok, ping, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":{}`) {
		t.Errorf("with the token = %d %q, want 200 with a result", w.Code, w.Body)
	}
	for name, tc := range map[string]struct {
		bearer string
		header map[string]string
		want   int
	}{
		"no token":            {"", nil, http.StatusUnauthorized},
		"the page's token":    {page, nil, http.StatusUnauthorized},
		"the page's cookie":   {"", map[string]string{"Cookie": "cinderline=" + page}, http.StatusUnauthorized},
		"another host":        {tok, map[string]string{"Host": "evil.example.com:7420"}, http.StatusForbidden},
		"another site's page": {tok, map[string]string{"Origin": "https://evil.example.com"}, http.StatusForbidden},
	} {
		if w := mcpPost(h, tc.bearer, ping, tc.header); w.Code != tc.want {
			t.Errorf("%s = %d, want %d", name, w.Code, tc.want)
		}
	}
	// The debug token opens nothing of the page.
	r := httptest.NewRequest("GET", "/api/status", nil)
	r.Host = "127.0.0.1:7420"
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/status with the debug token = %d, want 401", w.Code)
	}
	// A replaced token shuts the old one out.
	if err := NewDebugToken(dir); err != nil {
		t.Fatal(err)
	}
	if w := mcpPost(h, tok, ping, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("the old token = %d, want 401", w.Code)
	}
}

func TestDebugMCPProtocol(t *testing.T) {
	dir := t.TempDir()
	tok := debugToken(t, dir)
	h := Handler(dir, port, Handlers{Version: "1.2.3"})
	for asked, want := range map[string]string{"2025-03-26": "2025-03-26", "2025-06-18": "2025-06-18", "2099-01-01": "2025-06-18"} {
		var init struct {
			ProtocolVersion string
			Capabilities    map[string]any
			ServerInfo      struct{ Name, Version string }
			Instructions    string
		}
		a := rpc(t, h, tok, "initialize", fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}`, asked))
		if err := json.Unmarshal(a.Result, &init); err != nil {
			t.Fatal(err)
		}
		if init.ProtocolVersion != want || init.Capabilities["tools"] == nil || init.ServerInfo.Name != "cinderline-debug" || init.ServerInfo.Version != "1.2.3" || init.Instructions == "" {
			t.Errorf("initialize %s = %s, want version %s, tools, the server's name and version", asked, a.Result, want)
		}
	}
	if w := mcpPost(h, tok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil); w.Code != http.StatusAccepted || w.Body.Len() != 0 {
		t.Errorf("a notification = %d %q, want 202 and no body", w.Code, w.Body)
	}
	var list struct {
		Tools []struct {
			Name, Description string
			InputSchema       struct {
				Type       string
				Properties map[string]any
			}
		}
	}
	if err := json.Unmarshal(rpc(t, h, tok, "tools/list", `{}`).Result, &list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
		if tl.Description == "" || tl.InputSchema.Type != "object" || len(tl.InputSchema.Properties) == 0 {
			t.Errorf("tool %s lacks a description or a schema: %+v", tl.Name, tl)
		}
	}
	if got := strings.Join(names, " "); got != "list_issues get_run get_step get_log" {
		t.Errorf("tools = %s", got)
	}
	if a := rpc(t, h, tok, "resources/list", `{}`); a.Error == nil || a.Error.Code != -32601 {
		t.Errorf("an unknown method = %+v, want error -32601", a)
	}
	if a := rpc(t, h, tok, "tools/call", `{"name":"stop_run"}`); a.Error == nil || a.Error.Code != -32602 {
		t.Errorf("an unknown tool = %+v, want error -32602", a)
	}
	for _, bad := range []string{`{`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`} {
		if w := mcpPost(h, tok, bad, nil); w.Code != http.StatusBadRequest {
			t.Errorf("POST %s = %d, want 400", bad, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "/mcp", nil)
	r.Host = "127.0.0.1:7420"
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET /mcp = %d, Allow %q; want 405: there is no stream", w.Code, w.Header().Get("Allow"))
	}
	if text, failed := tool(t, h, tok, "list_issues", `{"limt":3}`, nil); !failed || !strings.Contains(text, "limt") {
		t.Errorf("an unknown argument = %q, failed %v; want a failure naming it", text, failed)
	}
}

// day is when the fixtures' runs happen.
var day = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

// at is day plus s seconds, as a transcript line's or a log line's time.
func at(s float64) string {
	return day.Add(time.Duration(s * float64(time.Second))).Format(time.RFC3339Nano)
}

// writeLines writes lines, each with a newline, to path.
func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// debugHandler serves a store whose files are written with their times:
//
//	CLR-1, run at 10:00:00: prepare 30 s, a run step of 600 s with its time,
//	  5 s until a check of 120 s without output for 100 s;
//	  run at 11:00:00: a prepare step of 10 s (CLR-445), a publish of 1200 s.
//	WEB-2, run at 09:00:00 by an older runner (no step time): a run step in flight.
//
// and a log of two files.
func debugHandler(t *testing.T) (tok string, h http.Handler) {
	t.Helper()
	store, state := t.TempDir(), t.TempDir()
	step := func(project, issue string, start float64, file string, lines ...string) {
		run := day.Add(time.Duration(start * float64(time.Second))).Format(transcript.RunID)
		writeLines(t, filepath.Join(store, project, issue, run, file), lines...)
	}
	assistant := func(content string) string {
		b, _ := json.Marshal(`{"type":"assistant","message":{"content":[` + content + `]}}`)
		return string(b)
	}
	result := func(id, text string) string {
		content, _ := json.Marshal(text) // %q writes an escape as Go does, not as JSON
		b, _ := json.Marshal(fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":%s}]}}`, id, content))
		return string(b)
	}
	step("CLR", "CLR-1", 0, "01-run.ndjson",
		`{"t":"`+at(30)+`","type":"start","kind":"run","agent":"Coder","client":"claude","model":"opus","host_policy":"strict (project CLR)"}`,
		`{"t":"`+at(31)+`","type":"prompt","text":"`+strings.Repeat("p", 300)+`"}`,
		`{"t":"`+at(40)+`","type":"out","line":`+assistant(`{"type":"text","text":"I run the tests."},{"type":"tool_use","id":"a","name":"Bash","input":{"command":"go test ./..."}}`)+`}`,
		`{"t":"`+at(40.5)+`","type":"out","line":`+assistant(`{"type":"tool_use","id":"b","name":"Read","input":{"file_path":"a.go"}}`)+`}`,
		`{"t":"`+at(41)+`","type":"out","line":`+result("b", "package a")+`}`,
		`{"t":"`+at(520)+`","type":"out","line":`+result("a", "\u001b[32mok\u001b[0m")+`}`,
		`{"t":"`+at(600)+`","type":"out","line":`+assistant(`{"type":"text","text":"Done."}`)+`}`,
		`{"t":"`+at(600)+`","type":"out","line":`+assistant(`{"type":"tool_use","id":"c","name":"Bash","input":{"command":"sleep 99"}}`)+`}`,
		`{"t":"`+at(630)+`","type":"end","outcome":"ok","error":"","served_model":"claude-opus-4-1-20250805","time":{"seconds":600,"setup_seconds":9,"command_seconds":480,"commands":[{"tool":"Bash","text":"go test ./...","seconds":479,"background":false}]}}`)
	step("CLR", "CLR-1", 0, "02-check.ndjson",
		`{"t":"`+at(635)+`","type":"start","kind":"check"}`,
		`{"t":"`+at(640)+`","type":"out","line":"go vet ./..."}`,
		`{"t":"`+at(740)+`","type":"out","line":"FAIL"}`,
		`{"t":"`+at(745)+`","type":"opened","host":"any.example:443"}`,
		`{"t":"`+at(755)+`","type":"end","outcome":"failed","error":"exit status 1","time":{"seconds":120,"setup_seconds":5}}`)
	step("CLR", "CLR-1", 3600, "01-prepare.ndjson",
		`{"t":"`+at(3600)+`","type":"start","kind":"prepare"}`,
		`{"t":"`+at(3601)+`","type":"out","line":"docker compose build agent"}`,
		`{"t":"`+at(3610)+`","type":"end","outcome":"ok","error":""}`)
	step("CLR", "CLR-1", 3600, "02-publish.ndjson",
		`{"t":"`+at(3610)+`","type":"start","kind":"publish"}`,
		`{"t":"`+at(4810)+`","type":"end","outcome":"ok","error":"","time":{"seconds":1200,"merge_wait_seconds":1100}}`)
	step("WEB", "WEB-2", -3600, "01-run.ndjson",
		`{"t":"`+at(-3600)+`","type":"start","kind":"run","agent":"pm","manager":true}`)

	log := filepath.Join(state, "log")
	writeLines(t, log+".1",
		`{"time":"`+at(-10)+`","level":"INFO","msg":"poll failed","project":"CLR"}`,
		`{"time":"`+at(0)+`","level":"INFO","msg":"run started","project":"CLR","issue":"CLR-1"}`)
	writeLines(t, log,
		`{"time":"`+at(30)+`","level":"INFO","msg":"step","project":"CLR","issue":"CLR-1","kind":"run"}`,
		`{"time":"`+at(31)+`","level":"INFO","msg":"turn started","project":"CLR","issue":"CLR-1.2"}`,
		`{"time":"`+at(32)+`","level":"INFO","msg":"waits for memory","project":"WEB"}`,
		`{"time":"`+at(33)+`","level":"INFO","msg":"turn started","project":"CLR","issue":"CLR-11"}`,
		`not a line of the log`,
		`{"time":"`+at(635)+`","level":"INFO","msg":"step","project":"CLR","issue":"CLR-1","kind":"check"}`)

	cfg := &config.Config{Projects: []config.Project{{Key: "CLR", Workspace: config.DefaultWorkspace, URL: "https://cl.example.com/"}}}
	return debugToken(t, state), Handler(state, port, Handlers{Transcripts: transcript.Store{Dir: store},
		Config: func() *config.Config { return cfg }, Paths: config.Paths{Log: log}})
}

type debugRunOut struct {
	Run                 string
	Seconds             float64
	Live                bool
	PrepareSeconds      *float64           `json:"prepare_seconds"`
	BetweenStepsSeconds float64            `json:"between_steps_seconds"`
	StepSeconds         map[string]float64 `json:"step_seconds"`
	Steps               json.RawMessage
}

func TestDebugListIssues(t *testing.T) {
	tok, h := debugHandler(t)
	var out struct {
		Issues []struct {
			Project, Issue     string
			IssueURL           string  `json:"issue_url"`
			WallSeconds        float64 `json:"wall_seconds"`
			RunSeconds         float64 `json:"run_seconds"`
			BetweenRunsSeconds float64 `json:"between_runs_seconds"`
			Runs               []debugRunOut
		}
		IssuesKept int `json:"issues_kept"`
	}
	tool(t, h, tok, "list_issues", `{}`, &out)
	if out.IssuesKept != 2 || len(out.Issues) != 2 || out.Issues[0].Issue != "CLR-1" || out.Issues[1].Issue != "WEB-2" {
		t.Fatalf("issues = %+v, want CLR-1, run last, then WEB-2", out)
	}
	is := out.Issues[0]
	if is.WallSeconds != 4810 || is.RunSeconds != 755+1210 || is.BetweenRunsSeconds != 4810-755-1210 || is.IssueURL != "https://cl.example.com/projects/CLR/issues/1" {
		t.Errorf("CLR-1 = %+v", is)
	}
	if len(is.Runs) != 2 {
		t.Fatalf("runs = %+v, want two, oldest first", is.Runs)
	}
	first, second := is.Runs[0], is.Runs[1]
	if first.Seconds != 755 || first.PrepareSeconds == nil || *first.PrepareSeconds != 30 || first.BetweenStepsSeconds != 5 ||
		first.StepSeconds["run"] != 600 || first.StepSeconds["check"] != 120 || first.Live {
		t.Errorf("first run = %+v", first)
	}
	if second.Seconds != 1210 || *second.PrepareSeconds != 10 || second.StepSeconds["publish"] != 1200 || len(second.StepSeconds) != 1 || second.BetweenStepsSeconds != 0 {
		t.Errorf("second run = %+v", second)
	}
	// An older runner's run has no step time, so its prepare is not known;
	// its step in flight lasts until now.
	if old := out.Issues[1].Runs[0]; old.PrepareSeconds != nil || !old.Live || old.Seconds < 3600 {
		t.Errorf("WEB-2's run = %+v, want live, without prepare_seconds", old)
	}

	tool(t, h, tok, "list_issues", `{"limit":1,"project":"WEB"}`, &out)
	if out.IssuesKept != 1 || len(out.Issues) != 1 || out.Issues[0].Issue != "WEB-2" {
		t.Errorf("project WEB = %+v", out)
	}
	if text, failed := tool(t, h, tok, "list_issues", `{"limit":51}`, nil); !failed {
		t.Errorf("limit 51 = %q, want a failure", text)
	}
}

// CLR-567: a run the runner died in is not live and its last step takes no
// time, while the issue's run in flight lasts until now, also between steps.
func TestDebugRunThatDied(t *testing.T) {
	store, state := t.TempDir(), t.TempDir()
	died := day.Format(transcript.RunID)
	for _, issue := range []string{"CLR-1", "CLR-2"} {
		dir := filepath.Join(store, "CLR", issue, died)
		writeLines(t, filepath.Join(dir, "01-prepare.ndjson"),
			`{"t":"`+at(0)+`","type":"start","kind":"prepare"}`, `{"t":"`+at(10)+`","type":"end","outcome":"ok","error":""}`)
		writeLines(t, filepath.Join(dir, "02-run.ndjson"), `{"t":"`+at(30)+`","type":"start","kind":"run"}`)
	}
	writeLines(t, filepath.Join(store, "CLR", "CLR-1", day.Add(time.Minute).Format(transcript.RunID), "01-prepare.ndjson"),
		`{"t":"`+at(60)+`","type":"start","kind":"prepare"}`, `{"t":"`+at(70)+`","type":"end","outcome":"ok","error":""}`)
	st := localapi.Status{Projects: []localapi.ProjectStatus{{ID: "CLR", Issues: []string{"CLR-1"}}}}
	tok, h := debugToken(t, state), Handler(state, port, Handlers{Transcripts: transcript.Store{Dir: store},
		Config: func() *config.Config { return &config.Config{} }, Status: func() localapi.Status { return st }})

	var out struct {
		Issues []struct {
			Issue       string
			WallSeconds float64 `json:"wall_seconds"`
			Runs        []struct {
				debugRunOut
				End     *time.Time
				Outcome string
			}
		}
	}
	tool(t, h, tok, "list_issues", `{}`, &out)
	if len(out.Issues) != 2 || out.Issues[0].Issue != "CLR-1" || len(out.Issues[0].Runs) != 2 || len(out.Issues[1].Runs) != 1 {
		t.Fatalf("issues = %+v, want CLR-1 with two runs, then CLR-2 with one", out.Issues)
	}
	for _, is := range out.Issues {
		if r := is.Runs[0]; r.Live || r.End != nil || r.Outcome != "" || r.Seconds != 30 || r.StepSeconds["run"] != 0 {
			t.Errorf("%s's run that died = %+v, want not live, without an end, 30 s", is.Issue, r)
		}
	}
	if w := out.Issues[1].WallSeconds; w != 30 {
		t.Errorf("CLR-2's wall_seconds = %v, want 30", w)
	}
	if r := out.Issues[0].Runs[1]; !r.Live || r.End != nil || r.Outcome != "" || r.Seconds < 3600 {
		t.Errorf("CLR-1's run between two steps = %+v, want live until now", r)
	}

	var one debugRunOut
	tool(t, h, tok, "get_run", `{"project":"CLR","issue":"CLR-2","run":"`+died+`"}`, &one)
	if one.Live || one.Seconds != 30 {
		t.Errorf("get_run = %+v, want not live, 30 s", one)
	}
}

func TestDebugGetRun(t *testing.T) {
	tok, h := debugHandler(t)
	run := day.Format(transcript.RunID)
	var out struct {
		debugRunOut
		Issue string
		Steps []struct {
			N                           int
			Kind, Agent, Outcome, Error string
			ServedModel                 string `json:"served_model"`
			Seconds                     float64
			GapSeconds                  float64 `json:"gap_seconds"`
			Time                        struct {
				SetupSeconds   int `json:"setup_seconds"`
				CommandSeconds int `json:"command_seconds"`
				Commands       []struct{ Text string }
			}
		}
	}
	tool(t, h, tok, "get_run", `{"project":"CLR","issue":"CLR-1","run":"`+run+`"}`, &out)
	if out.Issue != "CLR-1" || out.Seconds != 755 || len(out.Steps) != 2 {
		t.Fatalf("run = %+v", out)
	}
	a, b := out.Steps[0], out.Steps[1]
	if a.N != 1 || a.Kind != "run" || a.Agent != "Coder" || a.ServedModel != "claude-opus-4-1-20250805" || a.Seconds != 600 || a.GapSeconds != 30 || a.Outcome != "ok" ||
		a.Time.SetupSeconds != 9 || a.Time.CommandSeconds != 480 || len(a.Time.Commands) != 1 || a.Time.Commands[0].Text != "go test ./..." {
		t.Errorf("step 1 = %+v", a)
	}
	if b.Kind != "check" || b.Seconds != 120 || b.GapSeconds != 5 || b.Outcome != "failed" || b.Error != "exit status 1" {
		t.Errorf("step 2 = %+v", b)
	}
	for _, bad := range []string{
		`{"project":"CLR","issue":"CLR-1","run":"20260101T000000Z"}`,
		`{"project":"..","issue":"CLR-1","run":"` + run + `"}`,
		`{"project":"CLR","issue":"../CLR-1","run":"` + run + `"}`,
		`{}`,
	} {
		if text, failed := tool(t, h, tok, "get_run", bad, nil); !failed || !strings.Contains(text, "list_issues") {
			t.Errorf("get_run %s = %q, failed %v; want a failure that names list_issues", bad, text, failed)
		}
	}
}

type debugEventOut struct {
	I           int
	At, Seconds float64
	Kind, Name  string
	Text, Input string
	ID          string // never sent: a call's time is already its own
}

type debugStepOut struct {
	Lines  int
	ByTool []struct {
		Name    string
		Calls   int
		Seconds float64
	} `json:"by_tool"`
	Matched int
	Events  []debugEventOut
}

func TestDebugGetStep(t *testing.T) {
	tok, h := debugHandler(t)
	arg := func(step int, more string) string {
		return fmt.Sprintf(`{"project":"CLR","issue":"CLR-1","run":%q,"step":%d%s}`, day.Format(transcript.RunID), step, more)
	}
	var out debugStepOut
	tool(t, h, tok, "get_step", arg(1, ""), &out)
	if out.Lines != 9 || out.Matched != 10 || len(out.Events) != 10 {
		t.Fatalf("step 1 = %d lines, %d matched, %d events; want 9, 10, 10: %+v", out.Lines, out.Matched, len(out.Events), out.Events)
	}
	want := []struct {
		i           int
		at, seconds float64
		kind, name  string
	}{
		{0, 0, 1, "start", ""},
		{1, 1, 9, "prompt", ""},  // the container's start and the model's first answer
		{2, 10, 0.5, "text", ""}, // until the next line, though a call shares its line
		{2, 10, 480, "tool_call", "Bash"},
		{3, 10.5, 0.5, "tool_call", "Read"}, // in parallel with Bash: each until its own result
		{4, 11, 479, "tool_result", ""},     // until the next line, Bash's result
		{5, 490, 80, "tool_result", ""},     // the model's time to answer
		{6, 570, 0, "text", ""},
		{7, 570, 30, "tool_call", "Bash"}, // no result: until the step's last line
		{8, 600, 0, "end", ""},
	}
	for i, w := range want {
		if e := out.Events[i]; e.I != w.i || e.At != w.at || e.Seconds != w.seconds || e.Kind != w.kind || e.Name != w.name || e.ID != "" {
			t.Errorf("event %d = %+v, want %+v", i, e, w)
		}
	}
	if got := out.Events[0].Text; got != "strict (project CLR)" {
		t.Errorf("the start = %q, want its host policy", got)
	}
	if p := out.Events[1].Text; !strings.HasPrefix(p, strings.Repeat("p", 200)+"…") || !strings.Contains(p, "300 characters") {
		t.Errorf("the prompt = %q, want its first 200 characters and its length", p)
	}
	if in := out.Events[3].Input; in != `{"command":"go test ./..."}` {
		t.Errorf("Bash's input = %q", in)
	}
	if res := out.Events[6].Text; res != "ok" {
		t.Errorf("Bash's result = %q, want it without its colours", res)
	}
	if len(out.ByTool) != 2 || out.ByTool[0].Name != "Bash" || out.ByTool[0].Calls != 2 || out.ByTool[0].Seconds != 510 || out.ByTool[1].Name != "Read" || out.ByTool[1].Seconds != 0.5 {
		t.Errorf("by_tool = %+v, want Bash 2 calls 510 s, then Read", out.ByTool)
	}

	// Only the slow events, a page of them; by_tool stays the whole step's.
	tool(t, h, tok, "get_step", arg(1, `,"min_seconds":80,"offset":1,"limit":1`), &out)
	if out.Matched != 3 || len(out.Events) != 1 || out.Events[0].Kind != "tool_result" || out.Events[0].Seconds != 479 || len(out.ByTool) != 2 {
		t.Errorf("slow events = %+v, want the second of three", out)
	}

	// A check's lines are raw: the silence after each is its time.
	tool(t, h, tok, "get_step", arg(2, `,"min_seconds":60`), &out)
	if out.Lines != 5 || out.Matched != 1 || out.Events[0].Kind != "raw" || out.Events[0].Text != "go vet ./..." || out.Events[0].Seconds != 100 || len(out.ByTool) != 0 {
		t.Errorf("check = %+v, want the line the command was silent after", out)
	}
	// CLR-341: a host the log-only policy opened is its own event.
	tool(t, h, tok, "get_step", arg(2, ""), &out)
	if e := out.Events[3]; e.Kind != "opened" || e.Text != "any.example:443" {
		t.Errorf("event 3 = %+v, want any.example:443 opened", e)
	}

	for _, bad := range []string{arg(3, ""), arg(1, `,"limit":501`), arg(1, `,"offset":-1`), arg(1, `,"min_seconds":-1`)} {
		if text, failed := tool(t, h, tok, "get_step", bad, nil); !failed {
			t.Errorf("get_step %s = %q, want a failure", bad, text)
		}
	}
}

// CLR-511: every event of a line but a tool call has the time until the next
// line, so min_seconds keeps them all.
func TestDebugGetStepEventsOfOneLine(t *testing.T) {
	state := t.TempDir()
	store := transcript.Store{Dir: t.TempDir()}
	run := day.Format(transcript.RunID)
	at := func(s int) string { return day.Add(time.Duration(s) * time.Second).Format(time.RFC3339) }
	line, _ := json.Marshal(`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"Hm."},{"type":"text","text":"I look."},{"type":"tool_use","id":"a","name":"Read","input":{}},{"type":"text","text":"And wait."}]}}`)
	result, _ := json.Marshal(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}}`)
	writeLines(t, filepath.Join(store.Dir, "CLR", "CLR-1", run, "01-run.ndjson"),
		`{"t":"`+at(0)+`","type":"start","kind":"run","client":"claude"}`,
		`{"t":"`+at(1)+`","type":"out","line":`+string(line)+`}`,
		`{"t":"`+at(31)+`","type":"opened","host":"any.example:443"}`,
		`{"t":"`+at(41)+`","type":"out","line":`+string(result)+`}`,
		`{"t":"`+at(42)+`","type":"end","outcome":"ok"}`)
	h := Handler(state, port, Handlers{Transcripts: store, Config: func() *config.Config { return &config.Config{} }})

	var out debugStepOut
	tool(t, h, debugToken(t, state), "get_step", `{"project":"CLR","issue":"CLR-1","run":"`+run+`","step":1,"min_seconds":20}`, &out)
	var got []string
	for _, e := range out.Events {
		got = append(got, fmt.Sprint(e.Kind, " ", e.Seconds))
	}
	if want := []string{"thinking 30", "text 30", "tool_call 40", "text 30"}; !slices.Equal(got, want) {
		t.Errorf("slow events = %q, want %q", got, want)
	}
}

// CLR-360: a tool result over the transcript's longest line is cut, but it
// still ends its call, so the call does not count until the step's end.
func TestDebugGetStepLongResult(t *testing.T) {
	state := t.TempDir()
	store := transcript.Store{Dir: t.TempDir()}
	st := store.Begin("CLR", "CLR-1", day).Step("run", transcript.Start{Client: "claude"})
	st.Out(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__x__list_folders","input":{}}]}}`)
	big, _ := json.Marshal(strings.Repeat("folder ", 20_000)) // 140 KB, over 64 KiB
	st.Out(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":` + string(big) + `}]}]}}`)
	time.Sleep(200 * time.Millisecond) // the agent works on after the result
	st.End("ok", "")
	h := Handler(state, port, Handlers{Transcripts: store, Config: func() *config.Config { return &config.Config{} }})

	var out debugStepOut
	tool(t, h, debugToken(t, state), "get_step", `{"project":"CLR","issue":"CLR-1","run":"`+day.Format(transcript.RunID)+`","step":1}`, &out)
	if len(out.Events) != 4 || out.Events[2].Kind != "tool_result" || out.Events[2].Text != "[140000 bytes, too long to keep]" {
		t.Fatalf("events = %+v, want start, the call, its cut result and the end", out.Events)
	}
	call, end := out.Events[1], out.Events[3]
	if call.Kind != "tool_call" || call.Seconds >= end.At-call.At {
		t.Errorf("call = %+v, want it timed until its result, not until the end at %v", call, end.At)
	}
	if len(out.ByTool) != 1 || out.ByTool[0].Seconds != call.Seconds {
		t.Errorf("by_tool = %+v, want the call's own time", out.ByTool)
	}
}

func TestDebugGetLog(t *testing.T) {
	tok, h := debugHandler(t)
	var out struct {
		Lines   []struct{ Msg, Issue string }
		Earlier int
	}
	msgs := func() string {
		var s []string
		for _, l := range out.Lines {
			s = append(s, strings.TrimSpace(l.Msg+" "+l.Issue))
		}
		return strings.Join(s, ", ")
	}
	// Both files, the rotated one first; a line that is no JSON is left out.
	tool(t, h, tok, "get_log", `{}`, &out)
	if got := msgs(); got != "poll failed, run started CLR-1, step CLR-1, turn started CLR-1.2, waits for memory, turn started CLR-11, step CLR-1" || out.Earlier != 0 {
		t.Errorf("all = %s, earlier %d", got, out.Earlier)
	}
	// An issue's lines are its sub-issues' too, never CLR-11's.
	tool(t, h, tok, "get_log", `{"issue":"CLR-1"}`, &out)
	if got := msgs(); got != "run started CLR-1, step CLR-1, turn started CLR-1.2, step CLR-1" {
		t.Errorf("issue CLR-1 = %s", got)
	}
	// from is included, to is not.
	tool(t, h, tok, "get_log", `{"project":"CLR","from":"`+at(0)+`","to":"`+at(33)+`"}`, &out)
	if got := msgs(); got != "run started CLR-1, step CLR-1, turn started CLR-1.2" {
		t.Errorf("window = %s", got)
	}
	// Past the limit, the last lines, and how many came before them.
	tool(t, h, tok, "get_log", `{"limit":2}`, &out)
	if got := msgs(); got != "turn started CLR-11, step CLR-1" || out.Earlier != 5 {
		t.Errorf("limit 2 = %s, earlier %d", got, out.Earlier)
	}
	if text, _ := tool(t, h, tok, "get_log", `{"from":"`+at(9999)+`"}`, nil); text != `{"earlier":0,"lines":[]}` {
		t.Errorf("an empty window = %s, want no lines as []", text)
	}
	for _, bad := range []string{`{"from":"yesterday"}`, `{"to":"12:00"}`, `{"limit":0.5}`, `{"limit":501}`} {
		if text, failed := tool(t, h, tok, "get_log", bad, nil); !failed {
			t.Errorf("get_log %s = %q, want a failure", bad, text)
		}
	}
}

// Without a log file, as before the daemon's first line, there are no lines.
func TestDebugGetLogWithoutALog(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, port, Handlers{Paths: config.Paths{Log: filepath.Join(dir, "log")}})
	var out struct{ Lines []json.RawMessage }
	if text, failed := tool(t, h, debugToken(t, dir), "get_log", `{}`, &out); failed || len(out.Lines) != 0 {
		t.Errorf("get_log = %q, failed %v", text, failed)
	}
}
