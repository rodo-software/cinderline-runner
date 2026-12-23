package cinderline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// CLR-344: a code and its values go beside the text of a step's error and
// reason and of a failed check's description and log, each string value
// redacted and without URLs as the text is. Without a text, or with values
// over the text's cap, neither goes: the app shows the text.
// A blank value never goes: the app would refuse the request (CLR-577).
func TestNextSendsCodesBesideTexts(t *testing.T) {
	redact.Add("test secret", "secret-value-1234567890")
	s := &server{status: []int{200, 200, 200}, body: `{"state":"x","step":{"kind":"done"}}`}
	c := s.client(t)
	words := "push https://git.example/o/r.git failed: secret-value-1234567890"
	last := LastStep{Step: "publish", Outcome: "failed", Error: new("Pushing failed: " + words), ErrorCode: "push_failed", ErrorValues: map[string]any{"branch": "b", "error": words},
		Reason: new("The forge refused: 405"), ReasonCode: "merge_refused", ReasonValues: map[string]any{"forge": "GitLab", "status": 405, "message": "no", "blank": " \n"},
		Checks: []FailedCheck{{Name: "pipeline", Description: "pipeline failed", DescriptionCode: "pipeline_status", DescriptionValues: map[string]any{"status": "failed"},
			Log: "No log", LogCode: "no_log_failed_only"}}}
	if _, err := c.Next(context.Background(), "CSR-1", NextRequest{ID: "id", Last: &last}); err != nil {
		t.Fatal(err)
	}
	var next NextRequest
	_ = json.Unmarshal([]byte(s.bodies[0]), &next)
	l, ch := next.Last, next.Last.Checks[0]
	for _, tc := range []struct{ field, code, values, wantCode, wantValues string }{
		{"error", l.ErrorCode, fmt.Sprint(l.ErrorValues), "push_failed", "map[branch:b error:push <URL> failed: [redacted test secret]]"},
		{"reason", l.ReasonCode, fmt.Sprint(l.ReasonValues), "merge_refused", "map[forge:GitLab message:no status:405]"},
		{"description", ch.DescriptionCode, fmt.Sprint(ch.DescriptionValues), "pipeline_status", "map[status:failed]"},
		{"log", ch.LogCode, fmt.Sprint(ch.LogValues), "no_log_failed_only", "map[]"},
	} {
		if tc.code != tc.wantCode || tc.values != tc.wantValues {
			t.Errorf("%s: sent %q %s, want %q %s", tc.field, tc.code, tc.values, tc.wantCode, tc.wantValues)
		}
	}
	if !strings.Contains(last.ErrorValues["error"].(string), "secret-value") {
		t.Error("the caller's values were changed")
	}

	// Values longer than the text's cap, and a code without its text, are not sent.
	long := strings.Repeat("x", maxReason+1)
	if _, err := c.Next(context.Background(), "CSR-1", NextRequest{ID: "id", Last: &LastStep{Step: "publish", Outcome: "published",
		Reason: new("r"), ReasonCode: "base_conflicts", ReasonValues: map[string]any{"base": "main", "files": long},
		ErrorCode: "push_failed", ErrorValues: map[string]any{"error": "e"}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.bodies[1], "_code") || strings.Contains(s.bodies[1], "_values") {
		t.Errorf("sent %.300s, want no code", s.bodies[1])
	}

	// A review fact's reason has its code too.
	if _, err := c.Poll(context.Background(), PollRequest{Review: []ReviewFact{{Ref: "CSR-1", PullRequest: "open", Conflicts: []string{},
		Reason: new("refused"), ReasonCode: "merge_refused", ReasonValues: map[string]any{"forge": "GitHub", "status": 200, "message": "see https://x.example"}}}}); err != nil {
		t.Fatal(err)
	}
	var poll PollRequest
	_ = json.Unmarshal([]byte(s.bodies[2]), &poll)
	if f := poll.Review[0]; f.ReasonCode != "merge_refused" || fmt.Sprint(f.ReasonValues) != "map[forge:GitHub message:see <URL> status:200]" {
		t.Errorf("review fact sent %q %v", f.ReasonCode, f.ReasonValues)
	}
}

// An app that ignores the new fields gets the same report: without codes, a
// step's report has none of them.
func TestNextWithoutCodesIsAsBefore(t *testing.T) {
	s := &server{status: []int{200}, body: `{"state":"x","step":{"kind":"done"}}`}
	c := s.client(t)
	last := LastStep{Step: "publish", Outcome: "failed", Error: new("denied"), Reason: new("r"), Checks: []FailedCheck{{Name: "t", Log: "FAIL"}}}
	if _, err := c.Next(context.Background(), "CSR-1", NextRequest{ID: "id", Last: &last}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.bodies[0], "_code") || strings.Contains(s.bodies[0], "_values") {
		t.Errorf("sent %s", s.bodies[0])
	}
}
