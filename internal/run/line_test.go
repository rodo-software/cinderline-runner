package run

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
)

// lineJob is a job of a team of three steps, A the lead, on clients.
func lineJob(clients ...string) cinderline.Job {
	jb := soloJob()
	jb.Team.Agents = nil
	for i, name := range []string{"A", "B", "C"} {
		jb.Team.Agents = append(jb.Team.Agents, cinderline.TeamAgent{Name: name, Client: clients[i]})
	}
	return jb
}

// turnOf is a run step of agent on the run's issue, in session (new or resume).
func turnOf(agent, session string) string {
	return strings.NewReplacer(`"agent":"Coder"`, `"agent":"`+agent+`"`, `"session":"new"`, `"session":"`+session+`"`).Replace(runNew)
}

// In a line where A, then B, then C had a turn on the run's issue, the run
// holds all three sessions: next names them, the lead's first, later steps
// resume A's and B's, and the kept note has every one (CLR-430).
func TestEachAgentOnTheRunsIssueKeepsItsSession(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("sess-a", "A."), ok("sess-b", "B."), ok("sess-c", "C."), ok("sess-a", "A again."), ok("sess-b", "B again.")}
	app := &fakeApp{onNext: stepsOf(turnOf("A", "new"), turnOf("B", "new"), turnOf("C", "new"), turnOf("A", "resume"), turnOf("B", "resume"))}
	if _, err := f.p.run(t.Context(), app.client(t), proj, lineJob("claude", "claude", "claude"), 0); err != nil {
		t.Fatal(err)
	}
	got := turns(f.cl)
	if len(got) != 5 || got[3].SessionID != "sess-a" || got[4].SessionID != "sess-b" {
		t.Fatalf("turns = %+v; want A's and B's sessions resumed", got)
	}
	want := []cinderline.Session{{Issue: "CSR-1", Agent: "A", Origin: "turn"}, {Issue: "CSR-1", Agent: "B", Origin: "turn"}, {Issue: "CSR-1", Agent: "C", Origin: "turn"}}
	if s := app.requests()[3].Sessions; !slices.Equal(s, want) {
		t.Errorf("sessions = %+v, want %+v", s, want)
	}
	n, ok := f.p.readNote("CSR-1")
	if !ok || n.Session != "sess-a" || n.Origin != "kept" || len(n.Others) != 2 || n.Others[0].Agent != "B" || n.Others[0].Session != "sess-b" || n.Others[1].Session != "sess-c" {
		t.Errorf("note = %+v, %v; want A's session with B's and C's", n, ok)
	}
}

// A run paused during B's turn keeps B's session on B's client, and the run
// that continues it resumes B there (CLR-430).
func TestARunPausedInBsTurnResumesBsSessionOnItsClient(t *testing.T) {
	f := newFixture(t)
	codex := &client.Fake{Runs: []client.RunReply{ok("th-b", "A question."), ok("th-b", "Answered.")}}
	f.p.Clients["codex"] = codex
	f.cl.Runs = []client.RunReply{ok("sess-a", "A.")}
	jb := lineJob("claude", "codex", "claude")
	app := &fakeApp{onNext: stepsOf(turnOf("A", "new"), turnOf("B", "new"), `{"kind":"done","session":"paused"}`)}
	if _, err := f.p.run(t.Context(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	n, ok := f.p.readNote("CSR-1")
	if !ok || len(n.Others) != 1 || n.Others[0] != (NoteSession{Agent: "B", Session: "th-b", Client: "codex"}) {
		t.Fatalf("note = %+v, %v; want B's session on codex", n, ok)
	}
	n.Dir = t.TempDir() // the clone, still there
	f.p.saveNote("CSR-1", n)

	app = &fakeApp{onNext: stepsOf(turnOf("B", "resume"))}
	if _, err := f.p.run(t.Context(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	want := []cinderline.Session{{Issue: "CSR-1", Agent: "A", Origin: "paused"}, {Issue: "CSR-1", Agent: "B", Origin: "paused"}}
	if s := app.requests()[0].Sessions; !slices.Equal(s, want) {
		t.Errorf("sessions = %+v, want %+v", s, want)
	}
	if got := turns(codex); len(got) != 2 || got[1].SessionID != "th-b" || got[1].Dir != n.Dir {
		t.Errorf("codex turns = %+v; want B's session resumed in the clone", got)
	}
}

// A run whose lead ended on a lineup entry of another client leaves the
// lead's session on that client. The next run holds only the sessions whose
// client the job still gives their agent, and goes on in the clone: the app
// sends an agent without a session the full prompt (decision
// 2026-12-22-sessions-by-client).
func TestANextRunHoldsTheSessionsOfItsAgentsClients(t *testing.T) {
	a, b := cinderline.Session{Issue: "CSR-1", Agent: "A", Origin: "kept"}, cinderline.Session{Issue: "CSR-1", Agent: "B", Origin: "kept"}
	for _, tc := range []struct {
		name    string
		clients []string // the next job's
		want    []cinderline.Session
	}{
		{"the lead back on its first entry", []string{"claude", "claude", "claude"}, []cinderline.Session{b}},
		{"the lead on the entry it ended on", []string{"codex", "claude", "claude"}, []cinderline.Session{a, b}},
		{"another agent on another client", []string{"codex", "codex", "claude"}, []cinderline.Session{a}},
		{"every agent on another client", []string{"claude", "codex", "claude"}, []cinderline.Session{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.p.Clients["codex"] = &client.Fake{Runs: []client.RunReply{ok("th-a", "Moved.")}}
			f.cl.Runs = []client.RunReply{ok("sess-a", "A."), ok("sess-b", "B.")}
			moved := strings.Replace(turnOf("A", "new"), `"agent":"A"`, `"agent":"A","client":"codex","model":"gpt-x","effort":null`, 1)
			app := &fakeApp{onNext: stepsOf(turnOf("A", "new"), turnOf("B", "new"), moved)}
			if _, err := f.p.run(t.Context(), app.client(t), proj, lineJob("claude", "claude", "claude"), 0); err != nil {
				t.Fatal(err)
			}
			n, ok := f.p.readNote("CSR-1")
			if !ok || n.Session != "th-a" || n.Client != "codex" || len(n.Others) != 1 {
				t.Fatalf("note = %+v, %v; want A's codex session with B's", n, ok)
			}
			n.Dir = t.TempDir() // the clone, still there
			f.p.saveNote("CSR-1", n)
			f.ws.FastForwards = []error{nil}
			before := len(methods(f.ws))

			app = &fakeApp{onNext: stepsOf()}
			if _, err := f.p.run(t.Context(), app.client(t), proj, lineJob(tc.clients...), 0); err != nil {
				t.Fatal(err)
			}
			if s := app.requests()[0].Sessions; !slices.Equal(s, tc.want) {
				t.Errorf("sessions = %+v, want %+v", s, tc.want)
			}
			if fresh := slices.Contains(methods(f.ws)[before:], "Prepare"); fresh != (len(tc.want) == 0) {
				t.Errorf("fresh clone = %v with sessions %+v", fresh, tc.want)
			}
		})
	}
}

// A note written before CLR-430, without others, still resumes the lead's session.
func TestAnOldNoteResumesTheLeadsSession(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	old := `{"dir":"` + dir + `","session":"old","client":"claude","origin":"paused","time":"2026-12-01T10:00:00Z"}`
	if err := os.MkdirAll(PausedDir(f.p.State, f.p.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.p.noteFile("CSR-1"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cl.Runs = []client.RunReply{ok("old", "Again.")}
	app := &fakeApp{onNext: stepsOf(turnOf("Coder", "resume"))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Sessions; len(s) != 1 || s[0] != (cinderline.Session{Issue: "CSR-1", Agent: "Coder", Origin: "paused"}) {
		t.Errorf("sessions = %+v", s)
	}
	if got := turns(f.cl); len(got) != 1 || got[0].SessionID != "old" || got[0].Dir != dir {
		t.Errorf("turns = %+v", got)
	}
}

// Tidying deletes every session a note keeps, and expires a note that keeps
// only another agent's (CLR-430).
func TestTidyForgetsEveryKeptSession(t *testing.T) {
	f := newFixture(t)
	p := f.p
	p.KeepFor = time.Hour
	var forgotten []string
	p.deleteSession = func(_ context.Context, ref, s string) error { forgotten = append(forgotten, ref+"/"+s); return nil }
	old := time.Now().Add(-2 * time.Hour)
	writeNote(t, p, "CSR-1", Note{Dir: "/runs/CSR-1", Session: "s-a", Client: "claude", Origin: "kept", Others: []NoteSession{{Agent: "B", Session: "s-b", Client: "codex"}}}, old)
	writeNote(t, p, "CSR-2", Note{Dir: "/runs/CSR-2", Client: "claude", Origin: "kept", Others: []NoteSession{{Agent: "B", Session: "s-c", Client: "claude"}}}, old)
	f.ws.Removes = fill(2, error(nil))
	p.tidy(t.Context(), proj, []string{"CSR-1", "CSR-2"}, []cinderline.HeldItem{{Ref: "CSR-1", Session: "expire"}, {Ref: "CSR-2", Session: "expire"}}, nil)
	if want := []string{"CSR-1/s-a", "CSR-1/s-b", "CSR-2/s-c"}; !slices.Equal(forgotten, want) {
		t.Errorf("sessions deleted %v, want %v", forgotten, want)
	}
	for _, ref := range []string{"CSR-1", "CSR-2"} {
		if n, _ := p.readNote(ref); n.Pruned != prunedAge {
			t.Errorf("%s note = %+v; want why it was pruned", ref, n)
		}
	}
}
