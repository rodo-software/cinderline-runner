package run

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// SubscriptionFile is the file of the Claude subscription windows last seen,
// next to the session notes in the host state folder.
const SubscriptionFile = "claude-windows.json"

// Subscription is what the runner's Claude turns last saw of each sign-in's
// 5-hour and weekly windows, and the runner-wide limits at which no run
// with a Claude agent starts (CLR-362). It is a cache on disk, like the
// session notes: lost, starts are not held back until the next turn. It is
// safe for concurrent use: every project's runs report to it.
//
// What was seen is read from the file at each use, not kept: the CLI and
// the page forget a sign-in's entry there when its credential changes
// (ForgetClaudeWindows), and a running runner takes that at once (CLR-384).
type Subscription struct {
	file string
	log  *slog.Logger

	mu       sync.Mutex
	fiveHour int // percent; 0: no limit
	week     int
	warned   bool // the windows' absence was logged
}

// fileMu serialises this process's changes of the file: a page's
// ForgetClaudeWindows and the runs' saw.
var fileMu sync.Mutex

// Seen is the windows a sign-in's last turn reported.
type Seen struct {
	Label string `json:"label"` // "runner", or the project's label
	client.Windows
	// Unknown says the last turn's rate-limit event had no windows: Claude
	// Code no longer prints them, so nothing is held back.
	Unknown bool      `json:"unknown,omitempty"`
	At      time.Time `json:"at"`
}

// NewSubscription keeps what the turns see in file, which an earlier
// process may have written.
func NewSubscription(file string, log *slog.Logger) *Subscription {
	return &Subscription{file: file, log: log}
}

// readSeen is what file holds, by account (Project.claudeAccount): empty
// when there is none, or with the error when it cannot be read.
func readSeen(file string) (map[string]Seen, error) {
	seen := map[string]Seen{}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return seen, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &seen)
	}
	if err != nil || seen == nil { // a null file too
		return map[string]Seen{}, err
	}
	return seen, nil
}

// seen is what file holds; one it cannot read is logged and holds nothing.
func (s *Subscription) seen() map[string]Seen {
	seen, err := readSeen(s.file)
	if err != nil {
		s.log.Warn("Claude subscription windows not read", "err", err)
	}
	return seen
}

// ForgetClaudeWindows forgets the windows last seen for p's own Claude
// sign-in or token, or with the zero p the runner's, in the state folder:
// a new one, or none, may be another subscription (CLR-384). A file that
// cannot be read holds nothing back, so it is left as it is.
//
// shortcut: a turn of a run started on the old key that ends after this
// records the old subscription's windows again; stamp the forget and the
// turn's start if a hold comes back after a key change.
func ForgetClaudeWindows(state string, p config.Project) error {
	file := filepath.Join(state, SubscriptionFile)
	fileMu.Lock()
	defer fileMu.Unlock()
	seen, err := readSeen(file)
	if _, ok := seen[claudeSlot(p)]; !ok || err != nil {
		return nil
	}
	delete(seen, claudeSlot(p))
	b, _ := json.Marshal(seen)
	return config.WriteFile(file, b)
}

// SetLimits sets the percents of the 5-hour and weekly windows at which no
// run with a Claude agent starts; 0 is no limit. A config's, at once.
func (s *Subscription) SetLimits(fiveHour, week int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fiveHour, s.week = fiveHour, week
}

// saw records the windows a turn of account reported, w nil being none.
func (s *Subscription) saw(account, label string, w *client.Windows) {
	if w == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unknown := w.FiveHour == nil && w.SevenDay == nil
	if unknown && !s.warned {
		s.log.Warn("the Claude subscription limits could not be read: Claude Code's rate-limit event has no unifiedWindows, so no start is held back for them", "label", label)
	}
	s.warned = s.warned || unknown
	fileMu.Lock()
	defer fileMu.Unlock()
	seen := s.seen()
	seen[account] = Seen{Label: label, Windows: *w, Unknown: unknown, At: time.Now()}
	b, _ := json.Marshal(seen)
	if err := config.WriteFile(s.file, b); err != nil {
		s.log.Warn("Claude subscription windows not written", "err", err)
	}
}

// Hold is a window at or over its limit.
type Hold struct {
	Name string // five_hour or seven_day
	client.Window
	Limit int // percent
}

// held is the first window of account at or over its limit at now, if
// any; a window whose reset has passed counts as 0.
func (s *Subscription) held(account string, now time.Time) (Hold, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.seen()[account]
	// Compared as parsed: a utilization of 0.29 is 29/100.
	for _, h := range []Hold{{"five_hour", deref(seen.FiveHour), s.fiveHour}, {"seven_day", deref(seen.SevenDay), s.week}} {
		if h.Limit > 0 && now.Before(h.ResetsAt) && h.Utilization >= float64(h.Limit)/100 {
			return h, true
		}
	}
	return Hold{}, false
}

// Status is the limits and what each sign-in's turns last saw, for the page.
func (s *Subscription) Status() (fiveHour, week int, seen []Seen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen = slices.Collect(maps.Values(s.seen()))
	slices.SortFunc(seen, func(a, b Seen) int { return strings.Compare(a.Label, b.Label) })
	return s.fiveHour, s.week, seen
}

// sawWindows records the windows a Claude turn of the project reported.
func (p *Project) sawWindows(w *client.Windows) {
	if p.Subscription == nil || p.claudeAccount == "" {
		return
	}
	label := "runner"
	if p.claudeAccount != label {
		label = p.Config.Label()
	}
	p.Subscription.saw(p.claudeAccount, label, w)
}
