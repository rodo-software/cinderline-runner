package cinderline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// Queued is a Next request that could not be delivered: the report of the
// step that ended a run. It is sent again, unchanged, and its answer ignored.
type Queued struct {
	Ref     string      `json:"ref"`
	Request NextRequest `json:"request"`
	// ServerErrors counts the replays the app answered with a 500, or with a
	// 200 that cannot be read, while it answered the poll after them.
	ServerErrors int `json:"server_errors,omitempty"`
}

// maxServerErrors is how many answers of a 500, or of a 200 that cannot be
// read, drop a queued request: one the app fails on every time must not block
// the outbox for good. Only one followed by an answered poll counts: an app
// that fails on every request, as with its database down, no answer at all,
// or a proxy's or maintenance page's 502, 503 or 504 never drops one, so a
// long outage loses no report.
const maxServerErrors = 10

// Queue keeps r for ref in the outbox, also across a restart. The file is a
// cache of a report already decided, not workflow state (decision 0091).
func (c *Client) Queue(ref string, r NextRequest) {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	c.load()
	c.queued = append(c.queued, Queued{Ref: ref, Request: redacted(r)}) // the file must not hold a secret either
	c.save()
}

// Queued returns the refs with requests in the outbox, each once, in order.
func (c *Client) Queued() []string {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	c.load()
	var refs []string
	for _, q := range c.queued {
		if !slices.Contains(refs, q.Ref) {
			refs = append(refs, q.Ref)
		}
	}
	return refs
}

// Replay sends the outbox's requests in order. The first that is Undelivered
// stops the replay: it and the later ones wait for the next. One the app
// refuses for good is dropped and logged; one it answers with a 500 or with a
// 200 that cannot be read is counted, and dropped in the end, by countFailed.
func (c *Client) Replay(ctx context.Context) {
	c.outMu.Lock()
	defer c.outMu.Unlock() // one replay at a time; Queue waits for it
	c.load()
	c.failed = nil
	changed := false
	defer func() {
		if changed {
			c.save()
		}
	}()
	for len(c.queued) > 0 {
		q := c.queued[0]
		_, err := c.Next(ctx, q.Ref, q.Request)
		var api *APIError
		var unreadable *unreadableError
		switch {
		case err == nil:
			c.Log.Info("queued report delivered", "issue", q.Ref)
		case Undelivered(err) || ctx.Err() != nil:
			if errors.As(err, &unreadable) || errors.As(err, &api) && api.StatusCode == http.StatusInternalServerError {
				c.failed = err
			}
			return
		default:
			c.Log.Warn("queued report refused, dropped", "issue", q.Ref, "err", err)
		}
		c.queued = c.queued[1:]
		changed = true
	}
}

// countFailed counts the failure the last replay stopped at, once a poll was
// answered after it: the app fails on that request, not on every one. The
// maxServerErrors-th drops the request, which is still the first: only
// Replay and this remove any.
func (c *Client) countFailed() {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	if c.failed == nil {
		return
	}
	q := &c.queued[0]
	q.ServerErrors++
	if q.ServerErrors >= maxServerErrors {
		c.Log.Error("queued report dropped: the app failed on it every time", "issue", q.Ref, "answers", q.ServerErrors, "err", c.failed)
		c.queued = c.queued[1:]
	}
	c.failed = nil
	c.save()
}

// load reads the outbox file once; a missing file is an empty outbox. The caller holds outMu.
func (c *Client) load() {
	if c.loaded || c.Outbox == "" {
		return
	}
	c.loaded = true
	b, err := os.ReadFile(c.Outbox)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &c.queued)
	}
	if err != nil {
		c.Log.Error("outbox not read", "file", c.Outbox, "err", err)
	}
}

// save writes the outbox file whole and atomically, so a crash leaves the
// old file or the new one. A failure keeps the requests in memory only.
// The caller holds outMu.
func (c *Client) save() {
	if c.Outbox == "" {
		return
	}
	var err error
	if len(c.queued) == 0 {
		if err = os.Remove(c.Outbox); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		b, _ := json.Marshal(c.queued)
		err = config.WriteFile(c.Outbox, b)
	}
	if err != nil {
		c.Log.Error("outbox not written", "file", c.Outbox, "err", err)
	}
}
