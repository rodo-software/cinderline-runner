package daemon

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// The -v view prints container output as `time ISSUE │ line`; the log file
// keeps the cleaned line in its record; other records pass as before.
func TestLoggerShowsContainerOutputAsPlainLines(t *testing.T) {
	var file, view bytes.Buffer
	log := logger(&file, &view, true).With("project", "EMBER", "issue", "CL-244")
	log.Debug(environment.OutputMsg, "line", "\x1b]0;title\x07\x1b[32m✓\x1b[39m ok")
	log.Info("run started")

	lines := strings.Split(strings.TrimSuffix(view.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("view %q, want 2 lines", view.String())
	}
	if got, want := lines[0][len("15:04:05"):], " CL-244 │ \x1b[32m✓\x1b[39m ok\x1b[0m"; got != want {
		t.Errorf("view line %q, want %q after the time", lines[0], want)
	}
	if !strings.Contains(lines[1], `msg="run started"`) || !strings.Contains(lines[1], "issue=CL-244") {
		t.Errorf("other record in view: %q", lines[1])
	}
	if !strings.Contains(file.String(), `"line":"✓ ok"`) || !strings.Contains(file.String(), `"issue":"CL-244"`) {
		t.Errorf("log file %q, want the cleaned line", file.String())
	}
	if strings.Contains(file.String(), `\u001b`) {
		t.Errorf("log file keeps escapes: %q", file.String())
	}
}

// A secret that escapes split is redacted once they are removed.
func TestLoggerRedactsTheCleanedLine(t *testing.T) {
	const secret = "sk-output-test-0123456789"
	redact.Add("test key", secret)
	var file, view bytes.Buffer
	log := logger(&file, &view, false)
	log.Debug(environment.OutputMsg, "line", secret[:8]+"\x1b[0m"+secret[8:])
	for name, out := range map[string]string{"file": file.String(), "view": view.String()} {
		if strings.Contains(out, secret) || !strings.Contains(out, "[redacted test key]") {
			t.Errorf("%s %q, want the key redacted", name, out)
		}
	}
	if !strings.Contains(view.String(), " │ [redacted test key]\n") {
		t.Errorf("view %q, want no issue in the prefix", view.String())
	}
}

// Without -v the log file is at Info and keeps no container output.
func TestLoggerWithoutViewKeepsNoContainerOutput(t *testing.T) {
	var file bytes.Buffer
	logger(&file, nil, false).Debug(environment.OutputMsg, "line", "x")
	if file.Len() != 0 {
		t.Errorf("log file %q", file.String())
	}
}
