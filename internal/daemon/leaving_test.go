package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
)

// stopAndWait stops the daemon, drained or at once, and returns how long Run took to return.
func stopAndWait(t *testing.T, drain bool, c localapi.Client, done <-chan error) time.Duration {
	t.Helper()
	start := time.Now()
	var err error
	if drain {
		err = c.Drain(ctxT(t))
	} else {
		err = c.Stop(ctxT(t))
	}
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	return time.Since(start)
}

// two starts the daemon with projects A and B on a and waits for both to poll.
func two(t *testing.T, a *app) (config.Paths, localapi.Client, <-chan error) {
	t.Helper()
	keyring.MockInit()
	p := paths(t)
	pa, pb := project(a.url, "A"), project(a.url, "B")
	writeConfig(t, p, pa, pb)
	setToken(t, p, pa)
	setToken(t, p, pb)
	c, done := start(t, p)
	waitFor(t, "both projects to poll", func() bool { return a.countOf("A") > 0 && a.countOf("B") > 0 })
	return p, c, done
}

// CLR-376: a clean stop, at once or drained, ends with one leaving poll per
// project, after its loop's last poll, with the instance id and no report.
func TestCleanStopLeaves(t *testing.T) {
	for _, drain := range []bool{false, true} {
		a := newApp(t)
		_, c, done := two(t, a)
		stopAndWait(t, drain, c, done)
		for _, key := range []string{"A", "B"} {
			got := a.leavingOf(key)
			if slices.Index(got, "leaving") != len(got)-1 || slices.ContainsFunc(got[:len(got)-1], func(s string) bool { return s != "poll" }) {
				t.Errorf("drain %v: %s's polls %q, want polls and one leaving poll last", drain, key, got)
			}
		}
	}
}

// CLR-376: a project standing by is not the active instance and sends none.
func TestStandingByDoesNotLeave(t *testing.T) {
	a := newApp(t)
	a.locked = "A"
	_, c, done := two(t, a)
	waitFor(t, "A to stand by", func() bool { return status(t, c)["A"].StandingBy != "" })
	stopAndWait(t, false, c, done)
	if got := a.leavingOf("A"); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "leaving") }) {
		t.Errorf("A, standing by, sent %q", got)
	}
	if got := a.leavingOf("B"); got[len(got)-1] != "leaving" {
		t.Errorf("B's polls %q, want a leaving poll last", got)
	}
}

// CLR-376: a leaving poll the app does not answer delays the stop by no more
// than its timeout; one answered 423 or 5xx is logged; the stop succeeds.
func TestLeavingPollFailureOnlyLogs(t *testing.T) {
	old := leaveTimeout
	leaveTimeout = 300 * time.Millisecond
	t.Cleanup(func() { leaveTimeout = old })
	for _, leave := range []int{-1, 423, 503} {
		a := newApp(t)
		a.leave = leave
		p, c, done := two(t, a)
		took := stopAndWait(t, false, c, done)
		if took > leaveTimeout+2*time.Second {
			t.Errorf("answer %d: the stop took %v", leave, took)
		}
		raw, _ := os.ReadFile(p.Log)
		for _, key := range []string{"A", "B"} {
			if !strings.Contains(string(raw), `"msg":"leaving poll failed: the next start may stand by for up to two minutes","project":"`+key+`"`) {
				t.Errorf("answer %d: no failure logged for %s:\n%s", leave, key, raw)
			}
		}
	}
}
