//go:build !windows

package cli

import (
	"errors"
	"testing"

	"github.com/kardianos/service"
)

// fakeLaunchd acts like launchctl: load fails on a loaded job, unload on one that is not.
type fakeLaunchd struct {
	service.Service
	loaded, running bool
	starts          int
}

func (f *fakeLaunchd) Status() (service.Status, error) {
	if f.running {
		return service.StatusRunning, nil
	}
	return service.StatusStopped, nil
}

func (f *fakeLaunchd) Start() error {
	if f.loaded {
		return errors.New("already loaded")
	}
	f.loaded, f.running = true, true
	f.starts++
	return nil
}

func (f *fakeLaunchd) Stop() error {
	if !f.loaded {
		return errors.New("not loaded")
	}
	f.loaded, f.running = false, false
	return nil
}

// CLR-524: a daemon that exited cleanly leaves its job loaded; starting it
// works all the same, and a running one is left alone.
func TestEnsureStarted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      fakeLaunchd
		starts int
	}{
		{"exited, still loaded", fakeLaunchd{loaded: true}, 1},
		{"not loaded", fakeLaunchd{}, 1},
		{"running", fakeLaunchd{loaded: true, running: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ensureStarted(&tc.s); err != nil {
				t.Fatal(err)
			}
			if !tc.s.running || tc.s.starts != tc.starts {
				t.Errorf("running %v after %d starts, want running after %d", tc.s.running, tc.s.starts, tc.starts)
			}
		})
	}
}
