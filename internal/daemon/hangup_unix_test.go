//go:build unix

package daemon

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
)

// Run each case in its own process: an unhandled SIGHUP or SIGPIPE kills it.
func TestHangup(t *testing.T) {
	mode := os.Getenv("TEST_DAEMON_HANGUP")
	if mode == "" {
		for _, name := range []string{"terminal", "nohup", "broken-stderr"} {
			t.Run(name, func(t *testing.T) {
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHangup$")
				cmd.Env = append(os.Environ(), "TEST_DAEMON_HANGUP="+name)
				if name == "broken-stderr" {
					r, w, err := os.Pipe()
					if err != nil {
						t.Fatal(err)
					}
					r.Close()
					defer w.Close()
					cmd.Stderr = w
				}
				if out, err := cmd.Output(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			})
		}
		return
	}

	if mode == "nohup" {
		signal.Ignore(syscall.SIGHUP)
	}
	a := newApp(t)
	_, c, done := two(t, a, os.Stderr)
	if mode == "nohup" && !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("Run subscribed to an ignored SIGHUP")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if mode == "nohup" {
		stopAndWait(t, false, c, done)
	} else {
		waitStopped(t, done)
	}
	checkLeavingPolls(t, a)
}
