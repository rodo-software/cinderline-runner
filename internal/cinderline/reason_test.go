package cinderline

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// CLR-245: the reason of a publish report, of a Review fact and of a merge check is sent
// redacted, without URLs (CL-375) and clipped to its first 2,000
// characters; nil, or nothing but spaces, leaves the key out.
func TestReasonFitsAndLosesURLs(t *testing.T) {
	redact.Add("test secret", "secret-value-1234567890")
	s := &server{status: []int{200, 200, 200, 200, 200}, body: `{"state":"x","step":{"kind":"done"}}`}
	c := s.client(t)
	reason := "GitLab answered 405: see https://gitlab.com/g/r/-/merge_requests/5 token secret-value-1234567890 " + strings.Repeat("é", 3000)
	want := func(got *string) {
		t.Helper()
		if got == nil {
			t.Fatal("no reason sent")
		}
		if !strings.HasPrefix(*got, "GitLab answered 405: see <URL> token [redacted test secret] ") || utf8.RuneCountInString(*got) != maxReason || strings.Contains(*got, "http") {
			t.Errorf("reason = %.120q (%d characters)", *got, utf8.RuneCountInString(*got))
		}
	}
	if maxReason != 2000 {
		t.Errorf("maxReason = %d, want the app's 2000", maxReason)
	}

	if _, err := c.Next(context.Background(), "CSR-1", NextRequest{ID: "id", Last: &LastStep{Step: "publish", Outcome: "published", Reason: &reason}}); err != nil {
		t.Fatal(err)
	}
	var next NextRequest
	_ = json.Unmarshal([]byte(s.bodies[0]), &next)
	want(next.Last.Reason)

	if _, err := c.Poll(context.Background(), PollRequest{Review: []ReviewFact{{Ref: "CSR-1", PullRequest: "open", Conflicts: []string{}, Reason: &reason}}}); err != nil {
		t.Fatal(err)
	}
	var poll PollRequest
	_ = json.Unmarshal([]byte(s.bodies[1]), &poll)
	want(poll.Review[0].Reason)
	// A merge check's too (app decision 2026-12-20-merge-check-notes), and its values lose them.
	if _, err := c.Poll(context.Background(), PollRequest{MergeChecks: []MergeCheckFact{{Ref: "CSR-1", PullRequest: "unknown", Reason: &reason,
		ReasonCode: "merge_state_unread", ReasonValues: map[string]any{"error": "see https://x.example token secret-value-1234567890"}}}}); err != nil {
		t.Fatal(err)
	}
	var checked PollRequest
	_ = json.Unmarshal([]byte(s.bodies[2]), &checked)
	want(checked.MergeChecks[0].Reason)
	if f := checked.MergeChecks[0]; f.ReasonCode != "merge_state_unread" || f.ReasonValues["error"] != "see <URL> token [redacted test secret]" {
		t.Errorf("merge check sent %q %v", f.ReasonCode, f.ReasonValues)
	}
	if !strings.Contains(reason, "https://") {
		t.Error("the caller's reason was changed")
	}

	blank := "  \n "
	if _, err := c.Next(context.Background(), "CSR-1", NextRequest{ID: "id", Last: &LastStep{Step: "publish", Outcome: "published", Reason: &blank}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Poll(context.Background(), PollRequest{Review: []ReviewFact{{Ref: "CSR-1", PullRequest: "open", Conflicts: []string{}}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.bodies[3], "reason") || strings.Contains(s.bodies[4], "reason") {
		t.Errorf("sent %s and %s, want no reason", s.bodies[3], s.bodies[4])
	}
}

// A merge check's conflicts go as a review fact's, redacted and cut to the
// limits, and no key without them, as an app before them never asks for a
// trial (app decision 2026-12-22-watched-merge-problems).
func TestMergeCheckConflictsFit(t *testing.T) {
	redact.Add("test secret", "merge-check-secret")
	s := &server{status: []int{200}, body: `{"merge_watches":["CSR-1"]}`}
	c := s.client(t)
	files := []string{"merge-check-secret.txt", strings.Repeat("é", maxText+1)}
	for range maxConflicts {
		files = append(files, "a.go")
	}
	ans, err := c.Poll(context.Background(), PollRequest{MergeChecks: []MergeCheckFact{{Ref: "CSR-1", PullRequest: "open", Conflicts: files}, {Ref: "CSR-2", PullRequest: "open"}}})
	if err != nil || len(ans.MergeWatches) != 1 {
		t.Fatalf("merge_watches = %v, %v; want CSR-1", ans.MergeWatches, err)
	}
	var poll PollRequest
	_ = json.Unmarshal([]byte(s.bodies[0]), &poll)
	got := poll.MergeChecks[0].Conflicts
	if len(got) != maxConflicts || strings.Contains(got[0], "merge-check-secret") || utf8.RuneCountInString(got[1]) != maxText {
		t.Errorf("sent %d conflicts, first %.40q", len(got), got[0])
	}
	if !strings.Contains(s.bodies[0], `{"ref":"CSR-2","pull_request":"open"}`) {
		t.Errorf("sent %.300s, want CSR-2 without conflicts", s.bodies[0])
	}
}

// A merge check's failed checks go as a review fact's: the first 20 with a
// name, each name clipped and without URLs (app decision
// 2026-12-20-merge-check-notes); a fact without them sends no key.
func TestMergeCheckChecksFit(t *testing.T) {
	s := &server{status: []int{200}, body: `{"state":"x"}`}
	c := s.client(t)
	cs := []FailedCheck{{Name: " "}, {Name: "see https://ci.example/1 " + strings.Repeat("é", 500)}}
	for range 30 {
		cs = append(cs, FailedCheck{Name: "ci"})
	}
	if _, err := c.Poll(context.Background(), PollRequest{MergeChecks: []MergeCheckFact{{Ref: "CSR-1", PullRequest: "failed", Running: true, Checks: cs}, {Ref: "CSR-2", PullRequest: "open"}}}); err != nil {
		t.Fatal(err)
	}
	var poll PollRequest
	_ = json.Unmarshal([]byte(s.bodies[0]), &poll)
	got := poll.MergeChecks[0]
	if !got.Running || len(got.Checks) != MaxChecks || !strings.HasPrefix(got.Checks[0].Name, "see <URL> ") || utf8.RuneCountInString(got.Checks[0].Name) != maxCheckName {
		t.Errorf("sent running %v, %d checks, first %.40q", got.Running, len(got.Checks), got.Checks[0].Name)
	}
	if !strings.Contains(s.bodies[0], `{"ref":"CSR-2","pull_request":"open"}`) {
		t.Errorf("sent %s, want CSR-2 without running and checks", s.bodies[0])
	}
}
