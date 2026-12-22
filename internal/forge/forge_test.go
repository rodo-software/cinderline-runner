package forge

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/loopback"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// TestMain sends every read once, as the recorded cases expect;
// TestReadRetries turns the retries on. It keeps the tests off the network
// (CLR-202).
func TestMain(m *testing.M) {
	readWaits = nil
	os.Exit(loopback.Run(m))
}

func withReadWaits(t *testing.T) {
	readWaits = []time.Duration{0, 0}
	t.Cleanup(func() { readWaits = nil })
}

// CSR-181: a read that fails and then answers succeeds; a write is sent once.
func TestReadRetries(t *testing.T) {
	withReadWaits(t)
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git",
		reply{502, `<html>Bad Gateway</html>`}, reply{429, `{"message":"slow down"}`}, reply{200, `{"default_branch":"main"}`})
	if b, err := g.DefaultBranch(context.Background()); b != "main" || err != nil {
		t.Errorf("DefaultBranch = %q, %v; want main", b, err)
	}
	if len(*reqs) != 3 {
		t.Errorf("%d requests, want 3", len(*reqs))
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{502, ""}, reply{502, ""}, reply{503, ""})
	if _, err := g.DefaultBranch(context.Background()); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("DefaultBranch = %v, want the third answer's 503", err)
	}

	g, reqs = recorded(t, "https://github.com/willem/cinderline.git", reply{502, ""})
	if _, err := g.OpenPullRequest(context.Background(), PullRequestInput{Branch: "cinderline/EMBER-1", Base: "main"}); err == nil {
		t.Error("OpenPullRequest succeeded, want the 502")
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests for a write, want 1", len(*reqs))
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{404, `{"message":"Not Found"}`})
	if _, err := g.DefaultBranch(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("DefaultBranch = %v, want the 404 at once", err)
	}
}

// CLR-201: a check's log is read from its end with a Range request; a
// server that ignores the range sends it whole and only its end is kept,
// without a character the cut split. An error answer is an error.
func TestLogTail(t *testing.T) {
	g, reqs := recorded(t, "https://github.com/willem/cinderline.git", reply{206, "the end"})
	if s, err := logTail(context.Background(), g.HTTP, "GitHub", "https://api.github.com/x", map[string]string{"Authorization": "Bearer t"}); s != "the end" || err != nil {
		t.Errorf("logTail = %q, %v", s, err)
	}
	if h := (*reqs)[0].header; h.Get("Range") != "bytes=-16384" || h.Get("Authorization") != "Bearer t" || h.Get("Accept") != "text/plain, */*" {
		t.Errorf("header = %v", h)
	}

	whole := "é" + strings.Repeat("x", 3*logBytes-2) + "€" + strings.Repeat("y", logBytes-4) + "END" // € cut in two
	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{200, whole})
	s, err := logTail(context.Background(), g.HTTP, "GitHub", "https://api.github.com/x", nil)
	if err != nil || !strings.HasSuffix(s, "END") || len(s) > logBytes || strings.ContainsAny(s, "�x") {
		t.Errorf("logTail of a whole log = %d bytes ending %q, %v", len(s), s[max(0, len(s)-5):], err)
	}

	g, _ = recorded(t, "https://github.com/willem/cinderline.git", reply{404, "Not Found"})
	if _, err := logTail(context.Background(), g.HTTP, "GitHub", "https://api.github.com/x", nil); status(err) != 404 || !strings.Contains(err.Error(), "404: Not Found") {
		t.Errorf("logTail on a 404 = %v", err)
	}
}

// CLR-244: Log is the check's log, read a second time when the first read
// fails; without one, a line saying why and the forge's text, else the
// check's description, else a line that says so. Never "". Without a log,
// the text has its code and values, the forge's words a value (CLR-344).
func TestLog(t *testing.T) {
	ctx := context.Background()
	const external = "No log of this check can be read through the forge's API; its full log, if any, is with the CI that reported it.\n\n"
	forbidden := &apiError{forge: "GitLab", method: "GET", url: "https://gitlab.com/api/v4/x", status: 403, message: "403 Forbidden"}
	pipeline := text.Coded{Code: "no_log_pipeline", Values: text.Values{"status": "failed"}}
	for _, tc := range []struct {
		name    string
		check   Check
		replies []CheckLogReply
		want    string
		err     bool
		code    text.Coded
	}{
		{"log", Check{Name: "test"}, []CheckLogReply{{Log: "FAIL"}}, "FAIL", false, text.Coded{}},
		{"second read", Check{Name: "test"}, []CheckLogReply{{Err: errors.New("timeout")}, {Log: "FAIL"}}, "FAIL", false, text.Coded{}},
		{"text", Check{Name: "codecov", Description: "d", text: "Coverage fell 3%"}, []CheckLogReply{{}}, external + "Coverage fell 3%", false,
			text.Coded{Code: "no_log", Values: text.Values{"text": "Coverage fell 3%"}}},
		{"description", Check{Name: "jenkins", Description: "Build #4 failed"}, []CheckLogReply{{Log: " \n"}}, external + "Build #4 failed", false,
			text.Coded{Code: "no_log", Values: text.Values{"text": "Build #4 failed"}}},
		{"nothing", Check{Name: "x"}, []CheckLogReply{{}}, external + "The forge says only that this check failed.", false, text.Coded{Code: "no_log_failed_only"}},
		{"no log, read once", Check{Name: "test", Description: "exit 1"}, []CheckLogReply{{Err: &NoLog{"no run"}}}, external + "exit 1", true, // CLR-343
			text.Coded{Code: "no_log", Values: text.Values{"text": "exit 1"}}},
		{"pipeline", Check{Name: "pipeline", Description: "pipeline failed", text: "The head pipeline's status is failed without a failed job.", noLog: pipeline}, []CheckLogReply{{}},
			external + "The head pipeline's status is failed without a failed job.", false, pipeline},
		{"read fails twice", Check{Name: "test", Description: "exit 1"}, []CheckLogReply{{Err: errors.New("one")}, {Err: forbidden}},
			"Reading this check's log failed: GitLab answered 403: 403 Forbidden\n\nexit 1", true,
			text.Coded{Code: "log_failed", Values: text.Values{"error": "GitLab answered 403: 403 Forbidden", "text": "exit 1"}}},
		{"read fails, nothing", Check{Name: "x"}, []CheckLogReply{{Err: errors.New("one")}, {Err: forbidden}},
			"Reading this check's log failed: GitLab answered 403: 403 Forbidden\n\nThe forge says only that this check failed.", true,
			text.Coded{Code: "log_failed_failed_only", Values: text.Values{"error": "GitLab answered 403: 403 Forbidden"}}},
	} {
		f := &Fake{CheckLogs: tc.replies}
		got, code, err := Log(ctx, f, tc.check)
		if got != tc.want || (err != nil) != tc.err || len(f.CheckLogs) != 0 {
			t.Errorf("%s: Log = %q, %v with %d replies left; want %q", tc.name, got, err, len(f.CheckLogs), tc.want)
		}
		if !reflect.DeepEqual(code, tc.code) {
			t.Errorf("%s: Log code = %+v, want %+v", tc.name, code, tc.code)
		}
	}
}

// CLR-392: a project's own forge wins; without one the host tells it, and
// every kind config.json allows is one New builds (Bitbucket on bitbucket.org only).
func TestKind(t *testing.T) {
	for _, tt := range []struct{ kind, repository, want string }{
		{"", "https://github.com/o/r", "github"},
		{"", "https://GitLab.com/o/r.git", "gitlab"},
		{"", "https://bitbucket.org/o/r", "bitbucket"},
		{"", "https://git.example.com/o/r", "forgejo"},
		{"", "https://github.com:8443/o/r", "forgejo"},
		{"gitlab", "https://git.example.com/o/r", "gitlab"},
		{"github", "https://gitlab.com/o/r", "github"},
	} {
		if got, err := Kind(tt.kind, tt.repository); err != nil || got != tt.want {
			t.Errorf("Kind(%q, %q) = %q, %v; want %q", tt.kind, tt.repository, got, err, tt.want)
		}
	}
	if _, err := Kind("", "http://github.com/o/r"); err == nil {
		t.Error("Kind of an http repository: no error")
	}
	for _, k := range config.ForgeKinds {
		if _, err := New(k, "https://bitbucket.org/o/r", "token"); err != nil {
			t.Errorf("New(%q): %v", k, err)
		}
	}
}

// CLR-510: a repository the kind refuses gives a Forge that is nil itself,
// not one holding a nil *GitHub: tidy checks it with fg == nil.
func TestNewRefused(t *testing.T) {
	for _, k := range config.ForgeKinds {
		if f, err := New(k, "https://bitbucket.org/o", "token"); err == nil || f != nil {
			t.Errorf("New(%q) = %#v, %v; want nil and an error", k, f, err)
		}
	}
}

// CL-771: each forge's compare page from a start commit to a branch.
func TestCompareURL(t *testing.T) {
	const start, branch = "0123abc", "cinderline/CSR-1"
	for _, tt := range []struct{ kind, repository, want string }{
		{"github", "https://github.com/o/r.git", "https://github.com/o/r/compare/0123abc...cinderline/CSR-1"},
		{"github", "https://ghe.example:8443/o/r", "https://ghe.example:8443/o/r/compare/0123abc...cinderline/CSR-1"},
		{"gitlab", "https://gitlab.com/g/sub/r", "https://gitlab.com/g/sub/r/-/compare/0123abc...cinderline/CSR-1"},
		{"forgejo", "https://git.example/o/r", "https://git.example/o/r/compare/0123abc...cinderline/CSR-1"},
		{"bitbucket", "https://bitbucket.org/w/r", "https://bitbucket.org/w/r/branches/compare/cinderline%2FCSR-1%0D0123abc"},
	} {
		f, err := New(tt.kind, tt.repository, "token")
		if err != nil {
			t.Fatal(err)
		}
		if got := f.CompareURL(start, branch); got != tt.want {
			t.Errorf("%s %s: CompareURL = %q, want %q", tt.kind, tt.repository, got, tt.want)
		}
	}
}
