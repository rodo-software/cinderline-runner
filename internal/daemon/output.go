package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync"

	"github.com/rodo-software/cinderline-runner/internal/ansi"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// logger is the daemon's log: JSON to file, and with view (run -v) also text
// to view, both at Debug. Container output is untrusted and full of terminal
// escapes, so its lines are cleaned: the file keeps the plain text, the view
// prints each as `15:04:05 ISSUE │ line` with colours when color is set
// (decision 2026-11-18-verbose-agent-output).
func logger(file, view io.Writer, color bool) *slog.Logger {
	if view == nil {
		return slog.New(redact.Handler(slog.NewJSONHandler(file, nil)))
	}
	debug := &slog.HandlerOptions{Level: slog.LevelDebug}
	return slog.New(redact.Handler(slog.NewMultiHandler(
		output{Handler: slog.NewJSONHandler(file, debug)},
		output{Handler: slog.NewTextHandler(view, debug), view: view, color: color, mu: &sync.Mutex{}},
	)))
}

// output passes every record on to its Handler except container output: it
// cleans that line and, with a view, prints it there itself.
type output struct {
	slog.Handler
	view  io.Writer // nil: pass the cleaned line on in the record
	color bool
	mu    *sync.Mutex // serializes writes to view
	issue string
}

func (h output) Handle(ctx context.Context, r slog.Record) error {
	if r.Message != environment.OutputMsg {
		return h.Handler.Handle(ctx, r)
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	line := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "line" {
			// Redacted again: removing escapes may join a value they split.
			line = redact.String(ansi.Clean(a.Value.String(), h.color))
			a = slog.String("line", line)
		}
		out.AddAttrs(a)
		return true
	})
	if h.view == nil {
		return h.Handler.Handle(ctx, out)
	}
	prefix := r.Time.Format("15:04:05") + " "
	if h.issue != "" {
		prefix += h.issue + " "
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.view, prefix+"│ "+line+"\n")
	return err
}

func (h output) WithAttrs(as []slog.Attr) slog.Handler {
	for _, a := range as {
		if a.Key == "issue" {
			h.issue = a.Value.String()
		}
	}
	h.Handler = h.Handler.WithAttrs(as)
	return h
}

func (h output) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}
