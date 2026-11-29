package run

import (
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
)

// now is the clock of the step times; a variable so tests can move it.
// time.Now carries the monotonic reading, so a sleeping machine or a
// clock that jumps gives no wrong or negative time.
var now = time.Now

// stepClock times one step for its report (app decision
// 2026-11-29-time-per-prompt): the whole step from start, and its parts.
type stepClock struct {
	start                  time.Time
	setup, wait, mergeWait part
	// The agent turn's time inside its tool calls, as StepTime's.
	commandSeconds *int
	commands       []cinderline.StepCommand
}

// part is time spent inside a step on one thing; timed: the step had it.
type part struct {
	took  time.Duration
	timed bool
}

// lap starts timing p; the func it returns ends it, once: later calls change nothing.
func lap(p *part) func() {
	from, done := now(), false
	return func() {
		if !done {
			done, p.timed = true, true
			p.took += now().Sub(from)
		}
	}
}

// time is the step's time so far, for its report.
func (c *stepClock) time() *cinderline.StepTime {
	return &cinderline.StepTime{Seconds: seconds(now().Sub(c.start)), SetupSeconds: c.setup.seconds(), WaitSeconds: c.wait.seconds(), MergeWaitSeconds: c.mergeWait.seconds(), CommandSeconds: c.commandSeconds, Commands: c.commands}
}

// seconds is p in whole seconds; nil when the step did not have it.
func (p part) seconds() *int {
	if !p.timed {
		return nil
	}
	return ptr(seconds(p.took))
}

// seconds is d in whole seconds, cut, so parts never add up to more than their step.
func seconds(d time.Duration) int { return int(d / time.Second) }
