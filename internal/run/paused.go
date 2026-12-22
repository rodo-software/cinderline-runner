package run

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// Note is a kept or paused session's note: only a cache of where to resume
// (decision 0091). Without it a run starts a fresh session.
type Note struct {
	Dir     string    `json:"dir"`             // the issue's clone
	Session string    `json:"session"`         // the lead's client session; "": none, though others may have one
	Client  string    `json:"client"`          // the lead's: a session resumes only in its own client
	Model   string    `json:"model,omitempty"` // the session's last turn's; "": the client's default, or a note from before CL-766
	Origin  string    `json:"origin"`          // the word of the done step: paused or kept
	Time    time.Time `json:"time"`            // when it was written
	// Manager is a run in the Project Manager slot: its clone is read-only,
	// so it is replaced fresh on every run and never pushed (CLR-194).
	Manager bool `json:"manager,omitempty"`
	// OwnState says the sessions are in the issue's own folder of the state
	// volume; a note from before CLR-516 says not.
	OwnState bool `json:"own_state,omitempty"`
	// Pruned says why tidying deleted the session, for the next run's
	// workspace notes; such a note names no session.
	Pruned string `json:"pruned,omitempty"`
	// Total is the session's usage total so far, for a client that reports
	// one (Codex): a resumed turn's usage is its difference (CLR-232).
	Total *client.Usage `json:"total,omitempty"`
	// Others are the other agents' sessions on the issue, each with its
	// client (CLR-430); a note from before has none.
	Others []NoteSession `json:"others,omitempty"`
	// Servers are the servers of the issue's last run, by provider name
	// (CLR-443): the issue returns to them while its note names a session;
	// a note from before this ticket names none.
	Servers map[string]string `json:"servers,omitempty"`
}

// NoteSession is another agent's session in a note, as the lead's fields are.
type NoteSession struct {
	Agent   string        `json:"agent"`
	Session string        `json:"session"`
	Client  string        `json:"client"`
	Model   string        `json:"model,omitempty"`
	Total   *client.Usage `json:"total,omitempty"`
}

// on is n without the sessions on another client than team gives their agent:
// they cannot resume there, and the app sends the full prompt only to an agent
// whose session the runner does not report (decision 2026-12-22-sessions-by-client).
func (n Note) on(team cinderline.Team) Note {
	if n.Client != team.Agents[0].Client {
		n.Session, n.Client, n.Model, n.Total = "", "", "", nil
	}
	n.Others = slices.DeleteFunc(n.Others, func(o NoteSession) bool {
		return slices.ContainsFunc(team.Agents, func(a cinderline.TeamAgent) bool { return a.Name == o.Agent && a.Client != o.Client })
	})
	return n
}

// sessions are the IDs of every session n keeps, the lead's first.
func (n Note) sessions() []string {
	var out []string
	if n.Session != "" {
		out = append(out, n.Session)
	}
	for _, o := range n.Others {
		if o.Session != "" {
			out = append(out, o.Session)
		}
	}
	return out
}

// Why tidying deleted a session, as Note.Pruned.
const (
	prunedAge  = "it was not used for longer than keep_sessions_for"
	prunedDisk = "free disk space was below min_free_disk"
)

// prunedCodes are the workspace note codes of each Note.Pruned (CL-521).
var prunedCodes = map[string]string{prunedAge: "session_pruned_unused", prunedDisk: "session_pruned_disk"}

func (p *Project) noteFile(ref string) string {
	return filepath.Join(PausedDir(p.State, p.Config), ref+".json")
}

// saveNote writes issue ref's note atomically, stamped with the time now:
// a crash must not leave a torn note, which would lose the session.
func (p *Project) saveNote(ref string, n Note) {
	n.Time = time.Now()
	b, _ := json.Marshal(n)
	if err := config.WriteFile(p.noteFile(ref), b); err != nil {
		p.Log.Warn("session note not written", "project", p.Config.Key, "issue", ref, "err", err)
	}
}

// readNote returns issue ref's note, if there is one it can read.
func (p *Project) readNote(ref string) (Note, bool) {
	b, err := os.ReadFile(p.noteFile(ref))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.Log.Warn("session note not read", "project", p.Config.Key, "issue", ref, "err", err)
		}
		return Note{}, false
	}
	var n Note
	if err := json.Unmarshal(b, &n); err != nil {
		p.Log.Warn("session note not read", "project", p.Config.Key, "issue", ref, "err", err)
		return Note{}, false
	}
	return n, true
}

func (p *Project) dropNote(ref string) {
	if err := os.Remove(p.noteFile(ref)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.Log.Warn("session note not dropped", "project", p.Config.Key, "issue", ref, "err", err)
	}
}

// forget deletes ref's client session files: its own state folder and those
// of each session, if any. A failure only logs, and reports false.
func (p *Project) forget(ctx context.Context, ref string, sessions ...string) bool {
	if p.deleteSession == nil {
		return true
	}
	if len(sessions) == 0 {
		sessions = []string{""}
	}
	for _, s := range sessions {
		if err := p.deleteSession(ctx, ref, s); err != nil {
			p.Log.Warn("session files not deleted", "project", p.Config.Key, "issue", ref, "err", err)
			return false
		}
	}
	return true
}
