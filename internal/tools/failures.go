package tools

import (
	"errors"
	"sync"
)

// ErrNotAsked is Updater.NewModels' error when no project could ask a Claude
// Code for its models, as none has a live one that is ready and has listed
// some: it may have new ones, and its update did not fail.
var ErrNotAsked = errors.New("the live Claude Code is not ready or has listed no models")

// Failure is why the last update of an agent CLI failed (decision
// 2026-12-22-cli-updates-per-vendor).
type Failure struct {
	Version string // the release that did not go live; "": it could not be read
	Live    string // the version the runner stays at; "": none yet
	Err     error  // why it could not be read or checked; nil: it failed its check
}

// Failures are, by agent CLI, its failed updates in a row and the last one's
// Failure: one for the process, so a reload, which makes a new Updater,
// keeps them. A restart starts at none.
type Failures struct {
	mu   sync.Mutex
	row  map[string]int
	last map[string]Failure
}

// Record counts one update, after which live is live, for every CLI: one in
// failed failed once more, and any other's row ends.
func (f *Failures) Record(live Versions, failed map[string]Failure) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.row == nil {
		f.row, f.last = map[string]int{}, map[string]Failure{}
	}
	for _, c := range Clients {
		fl, ok := failed[c]
		if !ok {
			delete(f.row, c)
			delete(f.last, c)
			continue
		}
		fl.Live = live.Version(c)
		f.row[c]++
		f.last[c] = fl
	}
}

// Repeated is client's last Failure once two or more of its updates in a row
// failed: a vendor's one-off hiccup is none (Willem, CL-1079 question 5).
func (f *Failures) Repeated(client string) (Failure, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last[client], f.row[client] >= 2
}
