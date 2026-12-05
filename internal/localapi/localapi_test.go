package localapi

import (
	"strings"
	"testing"
	"time"
)

// CLR-373: the status carries one sentence for the person at the machine
// when the runner is behind with auto-update off, or when an update failed
// with auto-update on, and none otherwise (decision 2026-12-05-auto-update).
func TestSnapshotUpdateSentence(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	behind := &Release{Latest: "1.3.0", Published: at, Behind: true}
	latest := &Release{Latest: "1.2.3", Published: at}
	for _, c := range []struct {
		name    string
		version string
		release *Release
		auto    bool
		update  string
		want    []string // "": no sentence
	}{
		{"behind and off", "1.2.3", behind, false, "", []string{"1.3.0", "auto-update is off", "click Update in Settings", "switch auto-update on"}},
		{"behind and off, a failed update", "1.2.3", behind, false, "failed: exit status 1", []string{"1.3.0", "auto-update is off", "click Update in Settings"}},
		{"failed", "1.2.3", behind, true, "failed: install.sh: exit status 22", []string{"1.3.0", "failed: install.sh: exit status 22", "tries again within the hour"}},
		{"behind and on, waiting", "1.2.3", behind, true, "", nil},
		{"behind and off, updating", "1.2.3", behind, false, "running", nil},
		{"at the latest, off", "1.2.3", latest, false, "", nil},
		{"at the latest, on", "1.2.3", latest, true, "", nil},
		{"dev, off", "dev", nil, false, "", nil},
		{"before the first check, failed", "1.2.3", nil, true, "failed: boom", nil},
	} {
		h := Handlers{Version: c.version, Status: func() []ProjectStatus { return nil },
			Release: func() *Release { return c.release }, AutoUpdate: func() bool { return c.auto }, Update: func() string { return c.update }}
		got := h.Snapshot().UpdateSentence
		if c.want == nil {
			if got != "" {
				t.Errorf("%s: sentence %q, want none", c.name, got)
			}
			continue
		}
		for _, s := range c.want {
			if !strings.Contains(got, s) {
				t.Errorf("%s: sentence %q lacks %q", c.name, got, s)
			}
		}
	}
}
