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

// WindowsFile is the file of client's subscription windows last seen, such
// as claude-windows.json, next to the session notes in the host state folder.
func WindowsFile(client string) string { return client + "-windows.json" }

// Subscription is what the runner last saw of each sign-in's 5-hour and
// weekly windows of one client, and the runner-wide limits at which no run
// with an agent of that client starts: Claude's from its turns (CLR-362),
// Codex's from its model lists (decision 2026-12-08-codex-usage-limits).
// It is a cache on disk, like the session notes: lost, starts are not held
// back until the next sight. It is safe for concurrent use: every
// project's runs report to it.
//
// What was seen is read from the file at each use, not kept: the CLI and
// the page forget a sign-in's entry there when its credential changes
// (ForgetWindows), and a running runner takes that at once (CLR-384).
type Subscription struct {
	file   string
	client string
	log    *slog.Logger

	mu       sync.Mutex
	fiveHour int // percent; 0: no limit
	week     int
	warned   bool // the windows' absence was logged
}

// fileMu serialises this process's changes of the files: a page's
// ForgetWindows and the runs' saw.
var fileMu sync.Mutex

// Seen is the windows a sign-in's last turn reported.
type Seen struct {
	Label string `json:"label"` // "runner", or the project's label
	client.Windows
	// Unknown says the windows could not be read: Claude Code's last
	// rate-limit event had none, or Codex's answer had neither, so nothing
	// is held back.
	Unknown bool      `json:"unknown,omitempty"`
	At      time.Time `json:"at"`
}

// NewSubscription keeps what is seen of client's sign-ins in its
// WindowsFile in state, which an earlier process may have written.
func NewSubscription(state, client string, log *slog.Logger) *Subscription {
	return &Subscription{file: filepath.Join(state, WindowsFile(client)), client: client, log: log}
}

// readSeen is what file holds, by account (Project.accounts): empty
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
		s.log.Warn("subscription windows not read", "client", s.client, "err", err)
	}
	return seen
}

// ForgetWindows forgets the windows last seen for p's own sign-in or token
// of client, or with the zero p the runner's, in the state folder: a new
// one, or none, may be another subscription (CLR-384). A file that cannot
// be read holds nothing back, so it is left as it is.
//
// shortcut: a turn of a run started on the old key that ends after this
// records the old subscription's windows again; stamp the forget and the
// turn's start if a hold comes back after a key change.
func ForgetWindows(state, client string, p config.Project) error {
	file := filepath.Join(state, WindowsFile(client))
	fileMu.Lock()
	defer fileMu.Unlock()
	seen, err := readSeen(file)
	if _, ok := seen[signInSlot(p)]; !ok || err != nil {
		return nil
	}
	delete(seen, signInSlot(p))
	b, _ := json.Marshal(seen)
	return config.WriteFile(file, b)
}

// SetLimits sets the percents of the 5-hour and weekly windows at which no
// run with an agent of the client starts; 0 is no limit. A config's, at once.
func (s *Subscription) SetLimits(fiveHour, week int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fiveHour, s.week = fiveHour, week
}

// saw records the windows seen of account, w nil being none.
func (s *Subscription) saw(account, label string, w *client.Windows) {
	if w == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unknown := w.FiveHour == nil && w.SevenDay == nil
	if unknown && !s.warned {
		s.log.Warn("the subscription windows could not be read, so no start is held back for them", "client", s.client, "label", label)
	}
	s.warned = s.warned || unknown
	fileMu.Lock()
	defer fileMu.Unlock()
	seen := s.seen()
	seen[account] = Seen{Label: label, Windows: *w, Unknown: unknown, At: time.Now()}
	b, err := json.Marshal(seen)
	if err == nil { // else an empty file would replace every account's windows
		err = config.WriteFile(s.file, b)
	}
	if err != nil {
		s.log.Warn("subscription windows not written", "client", s.client, "err", err)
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

// sawWindows records the windows seen of the project's sign-in of name.
func (p *Project) sawWindows(name string, w *client.Windows) {
	p.sawWindowsOf(name, p.accounts[name], w)
}

// sawWindowsOf records the windows seen of account, a sign-in of name as
// Project.accounts names it; "": none, as for a key.
func (p *Project) sawWindowsOf(name, account string, w *client.Windows) {
	s := p.Subscriptions[name]
	if s == nil || account == "" {
		return
	}
	label := "runner"
	if account != label {
		label = p.Config.Label()
	}
	s.saw(account, label, w)
}
