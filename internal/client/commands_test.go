package client

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// CLR-325, app decision 2026-11-29-time-per-prompt: a turn reports the time
// inside its tool calls and its slowest calls, timed by the arrival of each
// client's own output lines.

// turnStart is when the tests' turns began.
var turnStart = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// fixtureCall is one tool call of a test turn, in seconds from its start:
// from its call to the end its output shows (to; -1: none).
type fixtureCall struct {
	id, tool, text string
	from, to       int
	background     bool
}

// stamped is a line of a turn's output and its arrival, in seconds from the start.
type stamped struct {
	at   int
	line string
}

// timedClient is a client's output format for the tests: the lines its CLI
// prints for a call, its shell and MCP tool names, and a line no call makes.
type timedClient struct {
	name       string
	timeLine   func(cs *calls, at time.Time, line string)
	lines      func(c fixtureCall) []stamped
	shell      string
	mcp        string // an MCP tool, as the CLI names it
	noCall     string
	hasBg      bool // the CLI has background shells and marks them
	bgEndsSeen bool // the output shows a background shell's end
}

// The lines below have the events' shapes in each pinned CLI's code, with
// the fields the parsers read and some they ignore.
var timedClients = []timedClient{
	{
		name: "claude", timeLine: timeClaude, shell: "Bash", mcp: "mcp__cinderline__get_issue", hasBg: true, bgEndsSeen: true,
		noCall: `{"type":"assistant","message":{"id":"m0","content":[{"type":"text","text":"Done."}]},"session_id":"s1"}`,
		lines: func(c fixtureCall) []stamped {
			bg := ""
			if c.background {
				bg = `,"run_in_background":true`
			}
			out := []stamped{{c.from, fmt.Sprintf(`{"type":"assistant","message":{"id":"m-%s","content":[{"type":"tool_use","id":"%s","name":"%s","input":{"command":%q,"description":"Run it"%s}}]},"parent_tool_use_id":null,"session_id":"s1"}`, c.id, c.id, c.tool, c.text, bg)}}
			if c.background {
				out = append(out, stamped{c.from, fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"%s","type":"tool_result","content":"Command running in background with ID: b%s.","is_error":false}]},"parent_tool_use_id":null,"session_id":"s1","tool_use_result":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"backgroundTaskId":"b%s"}}`, c.id, c.id, c.id)})
				if c.to >= 0 {
					out = append(out, stamped{c.to, fmt.Sprintf(`{"type":"system","subtype":"task_notification","task_id":"b%s","tool_use_id":"%s","status":"completed","output_file":"/tmp/b%s.output","summary":"Background command completed","session_id":"s1"}`, c.id, c.id, c.id)})
				}
				return out
			}
			return append(out, stamped{c.to, fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"%s","type":"tool_result","content":"ok","is_error":false}]},"parent_tool_use_id":null,"session_id":"s1","tool_use_result":{"stdout":"ok","stderr":"","interrupted":false,"isImage":false}}`, c.id)})
		},
	},
	{
		name: "codex", timeLine: timeCodex, shell: "command_execution", mcp: "mcp__cinderline__get_issue",
		bgEndsSeen: true, // a command that outlives its call completes when its process exits
		noCall:     `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Done."}}`,
		lines: func(c fixtureCall) []stamped {
			item := fmt.Sprintf(`"id":"%s","type":"command_execution","command":%q,"aggregated_output":"","exit_code":null`, c.id, c.text)
			if c.tool != "command_execution" {
				item = fmt.Sprintf(`"id":"%s","type":"mcp_tool_call","server":"cinderline","tool":"get_issue","arguments":{},"result":null,"error":null`, c.id)
			}
			out := []stamped{{c.from, `{"type":"item.started","item":{` + item + `,"status":"in_progress"}}`}}
			if c.to >= 0 {
				out = append(out, stamped{c.to, `{"type":"item.completed","item":{` + item + `,"status":"completed"}}`})
			}
			return out
		},
	},
	{
		name: "gemini", timeLine: timeGemini, shell: "run_shell_command", mcp: "get_issue", hasBg: true,
		noCall: `{"type":"message","timestamp":"2026-11-29T09:00:01.000Z","role":"assistant","content":"Done.","delta":true}`,
		lines: func(c fixtureCall) []stamped {
			out := []stamped{{c.from, fmt.Sprintf(`{"type":"tool_use","timestamp":"2026-11-29T09:00:00.000Z","tool_name":"%s","tool_id":"%s","parameters":{"command":%q,"description":"Run it","is_background":%t}}`, c.tool, c.id, c.text, c.background)}}
			to := c.to
			if c.background {
				to = c.from // the call returns at once
			}
			if to >= 0 {
				out = append(out, stamped{to, fmt.Sprintf(`{"type":"tool_result","timestamp":"2026-11-29T09:00:00.000Z","tool_id":"%s","status":"success","output":"ok"}`, c.id)})
			}
			return out
		},
	},
	{
		name: "opencode", timeLine: timeOpenCode, shell: "bash", mcp: "cinderline_get_issue",
		noCall: `{"type":"text","timestamp":1795942800000,"sessionID":"ses_1","part":{"id":"prt_0","messageID":"msg_1","sessionID":"ses_1","type":"text","text":"Done.","time":{"start":1795942800000,"end":1795942801000}}}`,
		lines: func(c fixtureCall) []stamped {
			// Its own clock, an hour off the runner's: only the difference counts.
			ms := func(s int) int64 { return turnStart.Add(time.Hour).UnixMilli() + int64(s)*1000 }
			return []stamped{{c.to, fmt.Sprintf(`{"type":"tool_use","timestamp":%d,"sessionID":"ses_1","part":{"id":"prt_%s","messageID":"msg_1","sessionID":"ses_1","type":"tool","callID":"call_%s","tool":"%s","state":{"status":"completed","input":{"command":%q,"description":"Run it"},"output":"ok","title":"Run it","metadata":{},"time":{"start":%d,"end":%d}}}}`, ms(c.to), c.id, c.id, c.tool, c.text, ms(c.from), ms(c.to))}}
		},
	},
}

// timeTurn times calls as client c prints them, in a turn that ends at ended.
func timeTurn(c timedClient, ended int, fc ...fixtureCall) (*int, []Command) {
	lines := []stamped{{0, c.noCall}}
	for _, f := range fc {
		lines = append(lines, c.lines(f)...)
	}
	slices.SortStableFunc(lines, func(a, b stamped) int { return a.at - b.at })
	var cs calls
	for _, l := range lines {
		c.timeLine(&cs, turnStart.Add(time.Duration(l.at)*time.Second), l.line)
	}
	return cs.report(turnStart, turnStart.Add(time.Duration(ended)*time.Second))
}

func checkTimes(t *testing.T, gotSeconds *int, got []Command, wantSeconds int, want []Command) {
	t.Helper()
	if gotSeconds == nil || *gotSeconds != wantSeconds {
		t.Errorf("command seconds = %v, want %d", gotSeconds, wantSeconds)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("commands =\n%+v\nwant\n%+v", got, want)
	}
}

func TestCommandTimeOneCall(t *testing.T) {
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			s, got := timeTurn(c, 60, fixtureCall{id: "t1", tool: c.shell, text: "go test ./...", from: 5, to: 50})
			checkTimes(t, s, got, 45, []Command{{Tool: c.shell, Text: "go test ./...", Seconds: 45}})
		})
	}
}

// An MCP call, or another without a command, reports its tool's name.
func TestCommandTimeMCPCall(t *testing.T) {
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			s, got := timeTurn(c, 60, fixtureCall{id: "t1", tool: c.mcp, from: 10, to: 45})
			checkTimes(t, s, got, 35, []Command{{Tool: c.mcp, Text: c.mcp, Seconds: 35}})
		})
	}
}

// Overlapping calls count once; calls under 30 seconds count but are not listed.
func TestCommandTimeOverlappingCalls(t *testing.T) {
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			s, got := timeTurn(c, 120,
				fixtureCall{id: "t1", tool: c.shell, text: "make build", from: 0, to: 40},
				fixtureCall{id: "t2", tool: c.shell, text: "make test", from: 20, to: 70},
				fixtureCall{id: "t3", tool: c.shell, text: "make lint", from: 30, to: 35},
				fixtureCall{id: "t4", tool: c.shell, text: "ls", from: 100, to: 110},
			)
			checkTimes(t, s, got, 80, []Command{{Tool: c.shell, Text: "make test", Seconds: 50}, {Tool: c.shell, Text: "make build", Seconds: 40}})
		})
	}
}

// A background shell counts until the end its output shows, or else until
// the turn ends; overlapping calls still count once.
func TestCommandTimeBackgroundShell(t *testing.T) {
	for _, c := range timedClients {
		if c.name == "opencode" {
			continue // no background shells
		}
		t.Run(c.name, func(t *testing.T) {
			s, got := timeTurn(c, 100,
				fixtureCall{id: "t1", tool: c.shell, text: "npm run build", from: 10, to: 50, background: true},
				fixtureCall{id: "t2", tool: c.shell, text: "npm run dev", from: 20, to: -1, background: true},
			)
			build := Command{Tool: c.shell, Text: "npm run build", Seconds: 40, Background: c.hasBg}
			if !c.bgEndsSeen {
				build.Seconds = 90
			}
			dev := Command{Tool: c.shell, Text: "npm run dev", Seconds: 80, Background: c.hasBg}
			want := []Command{dev, build}
			if build.Seconds > dev.Seconds {
				want = []Command{build, dev}
			}
			checkTimes(t, s, got, 90, want)
		})
	}
}

// The slowest 10 of more slow calls are kept, the slowest first.
func TestCommandTimeKeepsTheSlowestTen(t *testing.T) {
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			var fc []fixtureCall
			at, total := 0, 0
			for i, d := range []int{30, 45, 31, 29, 40, 33, 50, 36, 32, 34, 60, 35, 38} {
				fc = append(fc, fixtureCall{id: fmt.Sprint("t", i), tool: c.shell, text: fmt.Sprint("step ", d), from: at, to: at + d})
				at, total = at+d+1, total+d
			}
			s, got := timeTurn(c, at, fc...)
			var want []Command
			for _, d := range []int{60, 50, 45, 40, 38, 36, 35, 34, 33, 32} {
				want = append(want, Command{Tool: c.shell, Text: fmt.Sprint("step ", d), Seconds: d})
			}
			checkTimes(t, s, got, total, want)
		})
	}
}

// A secret in a command is redacted before the text is cut, so the cut
// never leaves a part of it; a long text keeps its first 200 characters.
func TestCommandTimeTextRedactedThenCut(t *testing.T) {
	secret := "sk-test-command-secret-0123456789"
	redact.Add("test key", secret)
	long := strings.Repeat("é", 250)
	cutSecret := strings.Repeat("a", 195) + " " + secret
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			s, got := timeTurn(c, 200,
				fixtureCall{id: "t1", tool: c.shell, text: "curl -H 'Authorization: Bearer " + secret + "' https://x.example", from: 0, to: 50},
				fixtureCall{id: "t2", tool: c.shell, text: cutSecret, from: 60, to: 100},
				fixtureCall{id: "t3", tool: c.shell, text: long, from: 110, to: 140},
			)
			checkTimes(t, s, got, 120, []Command{
				{Tool: c.shell, Text: "curl -H 'Authorization: Bearer [redacted test key]' https://x.example", Seconds: 50},
				{Tool: c.shell, Text: strings.Repeat("a", 195) + " [red", Seconds: 40},
				{Tool: c.shell, Text: strings.Repeat("é", 200), Seconds: 30},
			})
		})
	}
}

// A turn without tool calls leaves both out.
func TestCommandTimeNoCalls(t *testing.T) {
	for _, c := range timedClients {
		t.Run(c.name, func(t *testing.T) {
			if s, got := timeTurn(c, 60); s != nil || got != nil {
				t.Errorf("= %v, %+v; want nil, none", s, got)
			}
		})
	}
}

// A tool name is cut to 100 characters, and a call outside the turn counts
// only inside it.
func TestCommandsReportCutsToolAndTurn(t *testing.T) {
	var cs calls
	tool := strings.Repeat("t", 120)
	cs.start("a", tool, "", turnStart.Add(-10*time.Second))
	cs.end("a", turnStart.Add(40*time.Second))
	s, got := cs.report(turnStart, turnStart.Add(time.Minute))
	checkTimes(t, s, got, 40, []Command{{Tool: tool[:100], Text: tool, Seconds: 40}})
}

// CLI.Run times the calls of the lines its container prints, and still
// hands every line to the turn's OnLine.
func TestTurnTimesItsCommands(t *testing.T) {
	out := `{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]},"session_id":"s1"}
{"type":"user","message":{"role":"user","content":[{"tool_use_id":"t1","type":"tool_result","content":"a.go"}]},"session_id":"s1"}
not json
`
	env := &environment.Fake{Runs: []environment.RunReply{{Output: out}, {Output: "{}\n"}}}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: (&prepares{}).exec}
	var lines int
	res, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", OnLine: func(string) { lines++ }})
	if err != nil {
		t.Fatal(err)
	}
	if lines != 3 || res.CommandSeconds == nil || *res.CommandSeconds != 0 || res.Commands != nil {
		t.Errorf("lines %d, command seconds %v, commands %+v; want 3, 0, none", lines, res.CommandSeconds, res.Commands)
	}
	if res, _ = c.Run(context.Background(), Turn{Dir: "/runs/CSR-7"}); res.CommandSeconds != nil {
		t.Errorf("a turn without calls has command seconds %d", *res.CommandSeconds)
	}
}

// turnSpec is the Spec of a recorded Run without its OnLine, which CLI.Run
// wraps to time the turn's calls; TestTurnOnLine checks the turn's still gets every line.
func turnSpec(c environment.Call) environment.Spec {
	s := c.Args[0].(environment.Spec)
	s.OnLine = nil
	return s
}
