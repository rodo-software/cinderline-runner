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

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// WindowsFile is the file of client's subscription windows last seen, such
// as claude-windows.json, next to the session notes in the host state folder.
func WindowsFile(client string) string { return client + "-windows.json" }

// Subscription is what the runner last saw of each sign-in's 5-hour and
// weekly windows of one client, and the runner-wide limits at which no run
// with an agent of that client starts: Claude's from its turns (CLR-362),
// Codex's from its model lists (decision 2026-12-08-codex-usage-limits) and
// after a failed turn (decision 2026-12-24-codex-limit-hold). It
// also keeps the limit holds, which need no such limit (decision
// 2026-12-24-limit-hold).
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
	// LimitHolds are, by window (five_hour, seven_day), the subscription's
	// own limits a turn hit (decision 2026-12-24-limit-hold).
	LimitHolds map[string]LimitHold `json:"limit_holds,omitempty"`
	// ModelHolds are, by model, the models' own weekly limits a turn hit
	// (the same decision, point 8): the sign-in's other models run.
	ModelHolds map[string]LimitHold `json:"model_holds,omitempty"`
	// Forgotten is when the sign-in's credential last changed: a turn that
	// started before says nothing about the new one.
	Forgotten time.Time `json:"forgotten,omitzero"`
}

// LimitHold keeps new runs off a sign-in, or off one model on it, from
// SetAt, when a turn hit the subscription's limit, until that limit resets.
type LimitHold struct {
	ResetsAt time.Time `json:"resets_at"`
	SetAt    time.Time `json:"set_at"`
}

// AtLimit are the limit holds in force at now, each at 100% of 100%.
func (e Seen) AtLimit(now time.Time) []Hold {
	var holds []Hold
	for _, w := range []string{"five_hour", "seven_day"} {
		if l := e.LimitHolds[w]; now.Before(l.ResetsAt) {
			holds = append(holds, Hold{w, client.Window{Utilization: 1, ResetsAt: l.ResetsAt}, 100})
		}
	}
	return holds
}

// HeldModels are the models with a limit hold in force at now, sorted.
func (e Seen) HeldModels(now time.Time) []string {
	var models []string
	for _, m := range slices.Sorted(maps.Keys(e.ModelHolds)) {
		if now.Before(e.ModelHolds[m].ResetsAt) {
			models = append(models, m)
		}
	}
	return models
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

// ForgetWindows forgets the windows last seen and the limit holds of p's own
// sign-in or token of client, or with the zero p the runner's, in the state
// folder: a new one, or none, may be another subscription (CLR-384). A file
// that cannot be read holds nothing back, so it is left as it is. It leaves
// the time, so a turn still going on the old one brings nothing back.
func ForgetWindows(state, client string, p config.Project) error {
	file := filepath.Join(state, WindowsFile(client))
	fileMu.Lock()
	defer fileMu.Unlock()
	seen, err := readSeen(file)
	if err != nil {
		return nil
	}
	seen[signInSlot(p)] = Seen{Forgotten: time.Now()}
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

// change has f change what the file holds of account, for a turn or a list
// that started at started, and reports whether that is written: not when f
// says there is nothing to change, or the credential changed since started.
func (s *Subscription) change(account, label string, started time.Time, f func(*Seen) bool) bool {
	fileMu.Lock()
	defer fileMu.Unlock()
	seen := s.seen()
	e := seen[account]
	if started.Before(e.Forgotten) || !f(&e) {
		return false
	}
	e.Label, e.At = label, time.Now()
	seen[account] = e
	b, err := json.Marshal(seen)
	if err == nil { // else an empty file would replace every account's windows
		err = config.WriteFile(s.file, b)
	}
	if err != nil {
		s.log.Warn("subscription windows not written", "client", s.client, "err", err)
	}
	return err == nil
}

// saw records the windows seen of account by a turn or a list that started
// at started, w nil being none.
func (s *Subscription) saw(account, label string, w *client.Windows, started time.Time) {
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
	s.change(account, label, started, func(e *Seen) bool {
		e.Windows, e.Unknown = *w, unknown
		return true
	})
}

// hitLimit sets the limit hold of account for the limit (LastStep.Limit) a
// turn on model that started at started hit, until resets, and reports
// whether it is stored: only for the 5-hour and weekly limits and, for that
// model alone, a model's weekly limit, with a reset to come. A turn on the
// client's default (model "") names no model to hold.
func (s *Subscription) hitLimit(account, label, limit, model string, resets, started time.Time) bool {
	window, now := map[string]string{"session": "five_hour", "week": "seven_day"}[limit], time.Now()
	if window == "" && (limit != "model_week" || model == "") || !now.Before(resets) {
		return false
	}
	return s.change(account, label, started, func(e *Seen) bool {
		holds, key := &e.LimitHolds, window
		if window == "" {
			holds, key = &e.ModelHolds, model
		}
		if *holds == nil {
			*holds = map[string]LimitHold{}
		}
		(*holds)[key] = LimitHold{ResetsAt: resets, SetAt: now}
		return true
	})
}

// served ends the limit holds of account set before started, the start of a
// turn on model that finished: the subscription serves turns again. It says
// nothing about another model's hold.
func (s *Subscription) served(account, label, model string, started time.Time) {
	s.change(account, label, started, func(e *Seen) bool {
		n := len(e.LimitHolds) + len(e.ModelHolds)
		maps.DeleteFunc(e.LimitHolds, func(_ string, l LimitHold) bool { return l.SetAt.Before(started) })
		maps.DeleteFunc(e.ModelHolds, func(m string, l LimitHold) bool { return m == model && l.SetAt.Before(started) })
		return len(e.LimitHolds)+len(e.ModelHolds) < n
	})
}

// Hold is a window at or over its limit.
type Hold struct {
	Name string // five_hour or seven_day
	client.Window
	Limit int // percent
}

// held is what holds account back at now, if anything: the first window at
// or over its limit, or with a limit hold the one of all that resets last.
// A window whose reset has passed counts as 0.
func (s *Subscription) held(account string, now time.Time) (Hold, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.seen()[account]
	holds := seen.AtLimit(now) // first: of equal resets, the app wants 100% of 100%
	limitHold := len(holds) > 0
	// Compared as parsed: a utilization of 0.29 is 29/100.
	for _, h := range []Hold{{"five_hour", deref(seen.FiveHour), s.fiveHour}, {"seven_day", deref(seen.SevenDay), s.week}} {
		if h.Limit > 0 && now.Before(h.ResetsAt) && h.Utilization >= float64(h.Limit)/100 {
			holds = append(holds, h)
		}
	}
	switch {
	case len(holds) == 0:
		return Hold{}, false
	case !limitHold:
		return holds[0], true
	}
	return slices.MaxFunc(holds, func(a, b Hold) int { return a.ResetsAt.Compare(b.ResetsAt) }), true
}

// heldModels are the models of account held at now, as the report has them.
func (s *Subscription) heldModels(account string, now time.Time) []cinderline.HeldModel {
	seen := s.seen()[account]
	var held []cinderline.HeldModel
	for _, m := range seen.HeldModels(now) {
		if len(held) < cinderline.MaxHeldModels {
			held = append(held, cinderline.HeldModel{Model: m, ResetsAt: seen.ModelHolds[m].ResetsAt.UTC().Format(time.RFC3339)})
		}
	}
	return held
}

// Status is the limits and what each sign-in's turns last saw, for the page
// and the CLI.
func (s *Subscription) Status() (fiveHour, week int, seen []Seen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.seen()
	maps.DeleteFunc(all, func(_ string, e Seen) bool { return e.Label == "" }) // forgotten
	seen = slices.Collect(maps.Values(all))
	slices.SortFunc(seen, func(a, b Seen) int { return strings.Compare(a.Label, b.Label) })
	return s.fiveHour, s.week, seen
}

// subscription is what is kept of account, a sign-in of client name as
// Project.accounts names it, and the account's label; nil: nothing, as for a
// key (account "").
func (p *Project) subscription(name, account string) (*Subscription, string) {
	switch account {
	case "":
		return nil, ""
	case "runner":
		return p.Subscriptions[name], account
	}
	return p.Subscriptions[name], p.Config.Label()
}

// sawWindows records the windows seen of account, a sign-in of client name,
// by a turn or a list that started at started.
func (p *Project) sawWindows(name, account string, w *client.Windows, started time.Time) {
	if s, label := p.subscription(name, account); s != nil {
		s.saw(account, label, w, started)
	}
}
