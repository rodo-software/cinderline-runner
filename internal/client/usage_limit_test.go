package client

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// CL-267's recorded fields, with unrelated fields omitted. The weekly case
// uses the same event shape; the duration is not part of detection.
const claudeUsageResult = `{"type":"result","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 10:40am (UTC)","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}`

func TestParseClaudeUsageLimit(t *testing.T) {
	event := func(status, limit, reset string) string {
		return `{"type":"rate_limit_event","rate_limit_info":{"status":"` + status + `","rateLimitType":"` + limit + `"` + reset + `}}`
	}
	for _, tc := range []struct {
		name, out string
		hit       bool
		reset     int64
		limit     string // the contract's kind (decision 2026-12-07-claude-limit-kind)
	}{
		{"five hour", event("rejected", "five_hour", `,"resetsAt":1795084800`) + "\n" + claudeUsageResult, true, 1795084800, "session"},
		{"weekly event alone", event("rejected", "seven_day", `,"resetsAt":1795084800`), true, 1795084800, "week"},
		{"opus week", event("rejected", "seven_day_opus", ""), true, 0, "model_week"},
		{"sonnet week", event("rejected", "seven_day_sonnet", ""), true, 0, "model_week"},
		{"included model week", event("rejected", "seven_day_overage_included", ""), true, 0, "model_week"},
		{"credits", event("rejected", "overage", `,"resetsAt":1798761600`), true, 1798761600, "credits"},
		{"credits off, no limit named", event("rejected", "", `,"overageDisabledReason":"seat_tier_level_disabled"`), true, 0, "credits"},
		{"window wins over credits off", event("rejected", "seven_day", `,"overageDisabledReason":"out_of_credits"`), true, 0, "week"},
		{"unknown reason", event("rejected", "", `,"overageDisabledReason":"fetch_error"`), true, 0, ""},
		{"unknown limit", event("rejected", "seven_day_cowork", `,"overageDisabledReason":"out_of_credits"`), true, 0, ""},
		{"without reset", claudeUsageResult, true, 0, ""},
		{"invalid reset", event("rejected", "five_hour", `,"resetsAt":9223372036854775807`), true, 0, "session"},
		{"event without reset", event("rejected", "five_hour", ""), true, 0, "session"},
		{"ordinary 429", `{"type":"result","is_error":true,"api_error_status":429,"api_error":"rate_limit_error"}`, false, 0, ""},
		{"last event wins", event("rejected", "five_hour", `,"resetsAt":1795084800`) + "\n" + event("allowed", "five_hour", ""), false, 0, ""},
		{"reset does not leak", event("allowed", "five_hour", `,"resetsAt":1795084800`) + "\n" + event("rejected", "seven_day", ""), true, 0, "week"},
		{"allowed reset with explicit error", event("allowed", "five_hour", `,"resetsAt":1795084800`) + "\n" + claudeUsageResult, true, 1795084800, ""}, // the event did not refuse
		// Served on overage (decision 2026-12-07-claude-overage); false is a hit, as are the
		// events above without the field.
		{"rejected on overage", event("rejected", "five_hour", `,"resetsAt":1795084800,"isUsingOverage":true`), false, 0, ""},
		{"rejected not on overage", event("rejected", "five_hour", `,"resetsAt":1795084800,"isUsingOverage":false`), true, 1795084800, "session"},
		{"overage with explicit error", event("rejected", "five_hour", `,"resetsAt":1795084800,"isUsingOverage":true`) + "\n" + claudeUsageResult, true, 1795084800, ""},
		{"text is not a signal", `{"type":"result","result":"usage_limit_reached"}`, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseClaude(tc.out)
			if got.HitUsageLimit != tc.hit {
				t.Fatalf("result = %+v", got)
			}
			if tc.reset == 0 {
				if !got.ResetsAt.IsZero() {
					t.Errorf("unexpected reset %v", got.ResetsAt)
				}
			} else if !got.ResetsAt.Equal(time.Unix(tc.reset, 0)) || got.ResetsAt.Location() != time.UTC {
				t.Errorf("reset = %v", got.ResetsAt)
			}
			if l := got.RateLimit.Limit(); l != tc.limit {
				t.Errorf("limit = %q, want %q", l, tc.limit)
			}
		})
	}
}

func TestClaudeUsageLimitKeepsSession(t *testing.T) {
	for _, session := range []string{"", "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"} {
		for _, exitErr := range []error{nil, errors.New("exit status 1")} {
			// A resumed CLI can reject before printing a session ID.
			out := claudeUsageResult
			if session != "" {
				out = strings.ReplaceAll(out, `,"session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"`, "")
			}
			env := &environment.Fake{Runs: []environment.RunReply{{Output: out, Err: exitErr}}}
			c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
			got, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-1", SessionID: session})
			if err == nil || !got.HitUsageLimit || got.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" || got.Tail != out {
				t.Errorf("Run = %+v, %v", got, err)
			}
			if exitErr != nil && !errors.Is(err, exitErr) {
				t.Errorf("lost exit error: %v", err)
			}
			if want := (text.Coded{Code: "usage_limit", Values: text.Values{"client": "claude"}}); exitErr == nil && (!reflect.DeepEqual(text.Of(err), want) || err.Error() != "claude: usage limit reached") {
				t.Errorf("Run's error %q has code %+v, want %+v", err, text.Of(err), want)
			}
		}
	}
}

// Generic HTTP failures in each client's event shape must not pause a run
// as a subscription limit. These are synthetic boundary cases.
func TestGeneric429IsNotUsageLimit(t *testing.T) {
	for name, out := range map[string]string{
		"claude":   `{"type":"result","is_error":true,"api_error_status":429,"api_error":"rate_limit_error","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}`,
		"codex":    `{"type":"thread.started","thread_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}` + "\n" + `{"type":"turn.failed","error":{"message":"unexpected status 429 Too Many Requests"}}`,
		"gemini":   `{"type":"init","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}` + "\n" + `{"type":"result","status":"error","error":{"type":"APIError","message":"429 Too Many Requests"}}`,
		"opencode": `{"type":"error","sessionID":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10","error":{"name":"APIError","data":{"statusCode":429,"message":"Too Many Requests"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			boom := errors.New("exit 1")
			env := &environment.Fake{Runs: []environment.RunReply{{Output: out, Err: boom}}}
			c := &CLI{Name: name, Project: "CSR", Credential: "test-key", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
			got, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-1"})
			if !errors.Is(err, boom) || got.HitUsageLimit || !got.ResetsAt.IsZero() || got.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" {
				t.Errorf("Run = %+v, %v", got, err)
			}
		})
	}
}

func TestClaudeUsageLimitEventKeepsEarlierSession(t *testing.T) {
	out := `{"type":"system","subtype":"init","session_id":"5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10"}` + "\n" + `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`
	got := parseClaude(out)
	if !got.HitUsageLimit || got.SessionID != "5f0c4ad6-1b0e-4c1e-9a43-0d1c2e1b7a10" {
		t.Fatalf("result = %+v", got)
	}
}

// The event Claude Code 2.1.33x printed on a subscription (CLR-362).
const claudeWindowsEvent = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796445000,"rateLimitType":"five_hour",` +
	`"overageStatus":"rejected","overageDisabledReason":"org_level_disabled","isUsingOverage":false,` +
	`"unifiedWindows":{"five_hour":{"utilization":0.26,"resetsAt":1796445000,"status":"allowed"},` +
	`"seven_day":{"utilization":0.17,"resetsAt":1796547600,"status":"allowed"}}},"uuid":"u","session_id":"s1"}`

func TestParseClaudeWindows(t *testing.T) {
	got := parseClaude(claudeWindowsEvent + "\n" + `{"type":"result","result":"done","session_id":"s1"}`)
	want := &Windows{
		FiveHour: &Window{Utilization: 0.26, ResetsAt: time.Unix(1796445000, 0).UTC()},
		SevenDay: &Window{Utilization: 0.17, ResetsAt: time.Unix(1796547600, 0).UTC()},
	}
	if !reflect.DeepEqual(got.Windows, want) || got.HitUsageLimit {
		t.Errorf("windows = %+v, %+v", got.Windows.FiveHour, got.Windows.SevenDay)
	}
	// Without unifiedWindows: an event, but no window to read.
	got = parseClaude(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796445000,"rateLimitType":"five_hour"}}`)
	if got.Windows == nil || got.Windows.FiveHour != nil || got.Windows.SevenDay != nil {
		t.Errorf("without unifiedWindows = %+v", got.Windows)
	}
	// No event at all, as on an API key.
	if got := parseClaude(`{"type":"result","result":"done"}`); got.Windows != nil {
		t.Errorf("without an event = %+v", got.Windows)
	}
}

// At a usage limit the last event's fields are kept for the log (CLR-386).
func TestParseClaudeRateLimit(t *testing.T) {
	rejected := strings.Replace(claudeWindowsEvent, `"status":"allowed","resetsAt"`, `"status":"rejected","unifiedRateLimitFallbackAvailable":true,"resetsAt"`, 1)
	got := parseClaude(rejected + "\n" + claudeUsageResult).RateLimit
	if got == nil {
		t.Fatal("no rate limit")
	}
	var logs strings.Builder
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "rate_limit", got)
	want := "rate_limit.status=rejected rate_limit.rateLimitType=five_hour rate_limit.resetsAt=1796445000 rate_limit.overageStatus=rejected " +
		"rate_limit.overageDisabledReason=org_level_disabled rate_limit.isUsingOverage=false rate_limit.unifiedRateLimitFallbackAvailable=true " +
		"rate_limit.five_hour_utilization=0.26 rate_limit.seven_day_utilization=0.17 rate_limit.api_error_usage_limit_reached=true\n"
	if !strings.HasSuffix(logs.String(), want) {
		t.Errorf("log = %s", logs.String())
	}
	if got := parseClaude(claudeWindowsEvent + "\n" + `{"type":"result","result":"done"}`); got.RateLimit != nil {
		t.Errorf("ordinary turn = %+v", got.RateLimit)
	}
	// The result line alone: no event, but its api_error is said.
	if got := parseClaude(claudeUsageResult).RateLimit; got == nil || !got.UsageLimitReached || got.Status != "" {
		t.Errorf("result alone = %+v", got)
	}
}

// cutEnv hands its output over a line at a time and stops delivering when
// the turn's context ends, as the docker client's stream does when the
// runner cancels it: the lines not yet handed over are lost (CLR-459).
// Then, as a Claude Code kept alive by a background task or another agent,
// it waits until the context ends.
type cutEnv struct {
	environment.Fake
	out string
}

func (h *cutEnv) Run(ctx context.Context, s environment.Spec) (string, error) {
	var got strings.Builder
	for l := range strings.Lines(h.out) {
		if ctx.Err() != nil {
			return got.String(), ctx.Err()
		}
		got.WriteString(l)
		s.OnLine(strings.TrimSuffix(l, "\n"))
	}
	select {
	case <-ctx.Done():
		return got.String(), ctx.Err()
	case <-time.After(limitGrace + 500*time.Millisecond): // the runner ends the turn within its grace
		return got.String(), errors.New("turn not ended at the limit")
	}
}

// Claude Code that printed its limit message but does not exit is ended
// there, as a usage limit with its reset; an error message under an allowed
// or overage event is not (CLR-435).
func TestClaudeTurnEndsAtUsageLimit(t *testing.T) {
	shortenGrace(t)
	msg := `{"type":"assistant","error":"rate_limit","is_api_error_message":true,"message":{"id":"msg_1","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit · resets 3pm (UTC)"}]},"session_id":"s1"}`
	event := func(info string) string {
		return `{"type":"rate_limit_event","rate_limit_info":{` + info + `},"session_id":"s1"}`
	}
	for _, tc := range []struct {
		name, out string
		ended     bool
	}{
		{"session limit", event(`"status":"rejected","rateLimitType":"five_hour","resetsAt":1795084800`) + "\n" + msg, true},
		{"allowed", event(`"status":"allowed","rateLimitType":"five_hour"`) + "\n" + msg, false},
		{"on overage", event(`"status":"rejected","rateLimitType":"five_hour","isUsingOverage":true`) + "\n" + msg, false},
		{"refused, no message yet", event(`"status":"rejected","rateLimitType":"five_hour"`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := &cutEnv{out: tc.out}
			c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
			got, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-1"})
			if !tc.ended {
				if err == nil || text.Of(err).Code == "usage_limit" {
					t.Errorf("Run = %+v, %v; want the turn left running", got, err)
				}
				return
			}
			if !got.HitUsageLimit || !got.ResetsAt.Equal(time.Unix(1795084800, 0)) || got.RateLimit.Limit() != "session" || text.Of(err).Code != "usage_limit" {
				t.Errorf("Run = %+v, %v; want a session usage limit", got, err)
			}
		})
	}
}

// A turn ended at the usage limit keeps its result line, which follows the
// limit message and holds the usage, the cost and the session (CLR-459):
// the turn is ended when that line arrives, not at the message.
func TestClaudeLimitTurnKeepsResult(t *testing.T) {
	shortenGrace(t)
	out := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1795084800},"session_id":"s1"}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_0","model":"claude","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},"session_id":"s1"}` + "\n" +
		`{"type":"assistant","error":"rate_limit","is_api_error_message":true,"message":{"id":"msg_1","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit · resets 3pm (UTC)"}]},"session_id":"s1"}` + "\n" +
		`{"type":"result","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","result":"You've hit your 5-hour limit","session_id":"s1","total_cost_usd":1.25,"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":10,"cache_creation_input_tokens":5}}`
	env := &cutEnv{out: out}
	c := &CLI{Name: "claude", Project: "CSR", Env: env, Exec: func(context.Context, []string, ...string) (string, error) { return "", nil }}
	got, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-1"})
	if !got.HitUsageLimit || text.Of(err).Code != "usage_limit" {
		t.Fatalf("Run = %+v, %v; want a usage limit", got, err)
	}
	if got.Usage == nil || got.Usage.InputTokens != 100 || got.Usage.OutputTokens != 50 ||
		got.Usage.CacheReadTokens != 10 || got.Usage.CacheWriteTokens != 5 ||
		got.Usage.CostUSD == nil || *got.Usage.CostUSD != 1.25 {
		t.Errorf("usage = %+v; want the result line's tokens and cost", got.Usage)
	}
	if got.Tools["Bash"] != 1 {
		t.Errorf("tools = %v; want the tool call counted", got.Tools)
	}
}

// shortenGrace shortens the grace period of a limit turn so a test does not
// wait it out.
func shortenGrace(t *testing.T) {
	t.Helper()
	old := limitGrace
	limitGrace = 20 * time.Millisecond
	t.Cleanup(func() { limitGrace = old })
}
