package client

import (
	"cmp"
	"slices"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// Command is one of a turn's slow tool calls (app decision
// 2026-11-29-time-per-prompt). Text is the one exception to counts only
// (decision 2026-11-24-tool-use-counts): redacted, then cut.
type Command struct {
	Tool, Text string
	Seconds    int
	Background bool // a shell the agent started in the background
}

// The commands a turn reports: at most maxCommands, each of at least
// slowCommand, its tool and text cut to their contract lengths.
const (
	maxCommands = 10
	slowCommand = 30 * time.Second
	maxToolLen  = 100
	maxTextLen  = 200
)

// call is one tool call a turn's output showed, timed by its lines'
// arrival on the runner; a zero end is still running.
type call struct {
	tool, text string
	start, end time.Time
	background bool
}

// calls are a turn's tool calls by the client's ID for them, in the order
// they started. A client's timeLine adds to them one output line at a time.
type calls struct {
	byID  map[string]*call
	order []*call
}

// start records the call id from at; a call seen before keeps its start.
// Its text is the command line of a shell call, else the tool's name: no
// other argument leaves the runner (decision 2026-11-24-tool-use-counts).
func (cs *calls) start(id, tool, text string, at time.Time) *call {
	if c := cs.byID[id]; c != nil || id == "" || tool == "" {
		return c
	}
	if cs.byID == nil {
		cs.byID = map[string]*call{}
	}
	c := &call{tool: tool, text: cmp.Or(text, tool), start: at}
	cs.byID[id] = c
	cs.order = append(cs.order, c)
	return c
}

// end ends the call id at at, unless it is a background shell, which a
// client ends with endBackground; an unknown id changes nothing.
func (cs *calls) end(id string, at time.Time) {
	if c := cs.byID[id]; c != nil && !c.background && c.end.IsZero() {
		c.end = at
	}
}

// report is the time inside the calls, overlapping ones counted once, and
// the slowest, from began to the turn's end, which ends every call still
// running; nil and none for a turn without calls.
func (cs *calls) report(began, ended time.Time) (*int, []Command) {
	if len(cs.order) == 0 {
		return nil, nil
	}
	type span struct{ from, to time.Time }
	spans := make([]span, 0, len(cs.order))
	var slow []Command
	for _, c := range cs.order {
		from, to := c.start, c.end
		if to.IsZero() || to.After(ended) {
			to = ended
		}
		if from.Before(began) {
			from = began
		}
		if !to.After(from) {
			continue
		}
		spans = append(spans, span{from, to})
		if d := to.Sub(from); d >= slowCommand {
			slow = append(slow, Command{Tool: cut(c.tool, maxToolLen), Text: cut(redact.String(c.text), maxTextLen), Seconds: seconds(d), Background: c.background})
		}
	}
	slices.SortFunc(spans, func(a, b span) int { return a.from.Compare(b.from) })
	var inside time.Duration
	var last time.Time // the end of the spans so far
	for _, s := range spans {
		if s.from.Before(last) {
			s.from = last
		}
		if s.to.After(s.from) {
			inside += s.to.Sub(s.from)
			last = s.to
		}
	}
	slices.SortStableFunc(slow, func(a, b Command) int { return b.Seconds - a.Seconds })
	n := seconds(inside)
	return &n, slow[:min(len(slow), maxCommands)]
}

// cut is s's first n characters.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// seconds is d in whole seconds, cut, so the calls never add up to more than their turn.
func seconds(d time.Duration) int { return int(d / time.Second) }
