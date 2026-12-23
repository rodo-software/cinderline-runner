package run

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-443: a ticket returns to its own server, the server of its last run,
// when the pick alone would give another: the note names it and it has a
// free place.
func TestATicketReturnsToItsOwnServer(t *testing.T) {
	var turns ProviderTurns
	lan := twoServers(4, 1)
	turns.enter("X", lan, "") // X in play on a, so the pick alone gives b
	s, why := turns.enter("R1", lan, "http://a:1/v1")
	if s.BaseURL != "http://a:1/v1" || why != "its own" {
		t.Errorf("R1 on %s (%q), want its own a", s.BaseURL, why)
	}
}

// CLR-443 (Willem, question 5 A on CL-800): with the own server full and
// another free, the run moves there, and that server becomes the ticket's
// own: a third run goes to it.
func TestATicketMovesWhenItsOwnServerIsFull(t *testing.T) {
	var turns ProviderTurns
	lan := twoServers(1, 2)
	turns.enter("X", lan, "") // X holds a's one place
	s, why := turns.enter("R1", lan, "http://a:1/v1")
	if s.BaseURL != "http://b:1/v1" || why != "moved: full" {
		t.Errorf("R1 on %s (%q), want the move to b", s.BaseURL, why)
	}
	if s, why := turns.enter("R2", lan, "http://b:1/v1"); s.BaseURL != "http://b:1/v1" || why != "its own" {
		t.Errorf("R2 on %s (%q), want its own b, the server the ticket moved to", s.BaseURL, why)
	}
}

// CLR-443: with the own server left out, the run picks by the rule.
func TestATicketMovesFromAServerLeftOut(t *testing.T) {
	out := &ServerOut{}
	turns := &ProviderTurns{Out: out}
	lan := twoServers(1, 1)
	out.drop("lan", "http://a:1/v1")
	if s, why := turns.enter("R1", lan, "http://a:1/v1"); s.BaseURL != "http://b:1/v1" || why != "moved: left out" {
		t.Errorf("R1 on %s (%q), want the move to b", s.BaseURL, why)
	}
}

// CLR-443: with the own server gone from the config, the run picks by the
// rule, and the new server replaces the old one in the note.
func TestATicketMovesFromAServerGoneFromTheConfig(t *testing.T) {
	var turns ProviderTurns
	s, why := turns.enter("R1", twoServers(1, 1), "http://gone:1/v1")
	if s.BaseURL != "http://a:1/v1" || why != "moved: gone from the config" {
		t.Errorf("R1 on %s (%q), want the pick a", s.BaseURL, why)
	}
}

// CLR-443: the note names the ticket's own server per provider, while it
// names a session; a note that names no session names no own server, and a
// note from before the ticket loads without one. The note is the cache: it
// survives a restart of the runner.
func TestOwnServerComesFromTheNote(t *testing.T) {
	f := newFixture(t)
	lan, ahead := config.Provider{Name: "lan"}, config.Provider{Name: "ahead"}
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s1", Client: "claude", Origin: "kept",
		Servers: map[string]string{"lan": "http://a:1/v1", "ahead": "http://c:1/v1"}})
	if got := f.p.ownServer("CSR-1", lan); got != "http://a:1/v1" {
		t.Errorf("lan's own server %q, want http://a:1/v1", got)
	}
	if got := f.p.ownServer("CSR-1", ahead); got != "http://c:1/v1" {
		t.Errorf("ahead's own server %q, want http://c:1/v1: one per provider", got)
	}
	// A note that names no session (dropped, expired or pruned) names no
	// own server: the ticket picks like a new one.
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Origin: "kept", Servers: map[string]string{"lan": "http://a:1/v1"}})
	if got := f.p.ownServer("CSR-1", lan); got != "" {
		t.Errorf("own server %q from a note without a session, want none", got)
	}
	// A note written before this ticket loads without error and names no
	// server: the JSON on disk has no "servers" field.
	b, _ := json.Marshal(Note{Dir: "/runs/CSR-1", Session: "s1", Client: "claude", Origin: "kept"})
	if err := os.WriteFile(f.p.noteFile("CSR-1"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	n, ok := f.p.readNote("CSR-1")
	if !ok || n.Session != "s1" || len(n.Servers) != 0 {
		t.Fatalf("note = %+v, %v; want it loaded without servers", n, ok)
	}
	if got := f.p.ownServer("CSR-1", lan); got != "" {
		t.Errorf("own server %q from an older note, want none", got)
	}
	// The servers survive a restart of the runner with the note.
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s1", Client: "claude", Origin: "kept",
		Servers: map[string]string{"lan": "http://a:1/v1"}})
	if got := f.p.ownServer("CSR-1", lan); got != "http://a:1/v1" {
		t.Errorf("own server %q after the note was written again, want http://a:1/v1", got)
	}
	if _, err := os.Stat(f.p.noteFile("CSR-1")); err != nil {
		t.Errorf("the note is not on disk: %v", err)
	}
}

// CLR-569: a job's ref that is no issue reference reads no file, also when
// the path it makes holds a note.
func TestOwnServerReadsNoNoteOutsideItsFolder(t *testing.T) {
	f := newFixture(t)
	f.p.saveNote("../../x", Note{Session: "s1", Servers: map[string]string{"lan": "http://a:1/v1"}})
	if _, ok := f.p.readNote("../../x"); !ok {
		t.Fatal("no note outside the folder to read")
	}
	if got := f.p.ownServer("../../x", config.Provider{Name: "lan"}); got != "" {
		t.Errorf("own server %q from a file outside the notes folder, want none", got)
	}
}

// CLR-443: a moved ticket resumes its session on the server it moved to:
// the model string stays <provider>/<model id>, so the turn resumes the
// session the note names, and the note then names the server it moved to.
// The log line says why the run got its server.
func TestAMovedTicketResumesItsSession(t *testing.T) {
	first, _ := modelServer(t, 200, openAIList)
	second, _ := modelServer(t, 200, openAIList)
	f := newFixture(t)
	f.p.Clients["opencode"] = f.cl
	lan := config.Provider{Name: "lan", BaseURL: first.URL + "/v1", MaxAgents: 1, More: []config.Server{{BaseURL: second.URL + "/v1", MaxAgents: 1}}}
	f.p.Providers = []config.Provider{lan}
	f.p.Turns = &ProviderTurns{}
	var logs bytes.Buffer
	var logMu sync.Mutex
	f.p.Log = slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	f.p.Turns.enter("elsewhere", lan, "") // a run of another project holds the first server's place
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s1", Client: "opencode", Origin: "kept",
		Servers: map[string]string{"lan": first.URL + "/v1"}})
	f.ws.FastForwards = []error{nil}
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	model := "lan/qwen3"
	jb := soloJob()
	jb.Team.Agents[0].Client, jb.Team.Agents[0].Model = "opencode", &model
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"new"`, `"resume"`, 1))}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	ts := turns(f.cl)
	if len(ts) != 1 || ts[0].SessionID != "s1" {
		t.Fatalf("turns %+v; want the one turn resuming the session s1, not a new one", ts)
	}
	if ts[0].Server == nil || ts[0].Server.BaseURL != second.URL+"/v1" {
		t.Errorf("turn on %+v, want the second server the ticket moved to", ts[0].Server)
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Servers["lan"] != second.URL+"/v1" || n.Session != "s1" {
		t.Errorf("note = %+v, %v; want the session kept with lan on the second server", n, ok)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if got := logs.String(); !strings.Contains(got, "run gets a server") || !strings.Contains(got, "moved") {
		t.Errorf("the log lacks why the run got its server:\n%s", got)
	}
}

// CLR-443: the own server is the ticket's, taken from its note at prepare:
// a run that cannot resume the note's session (its client changed) still
// goes to the server the note names, and the servers go on in its note.
func TestTheOwnServerOutlivesANoteTheRunCannotResume(t *testing.T) {
	first, _ := modelServer(t, 200, openAIList)
	second, _ := modelServer(t, 200, openAIList)
	f := newFixture(t)
	f.p.Clients["opencode"] = f.cl
	lan := config.Provider{Name: "lan", BaseURL: first.URL + "/v1", MaxAgents: 1, More: []config.Server{{BaseURL: second.URL + "/v1", MaxAgents: 1}}}
	f.p.Providers = []config.Provider{lan}
	f.p.Turns = &ProviderTurns{}
	f.p.Turns.enter("elsewhere", lan, "") // a run of another project holds the first server's place
	// The note's session is another client's, so this run starts a new one.
	f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "s1", Client: "claude", Origin: "kept",
		Servers: map[string]string{"lan": first.URL + "/v1"}})
	f.cl.Runs = []client.RunReply{ok("s2", "Done.")}
	model := "lan/qwen3"
	jb := soloJob()
	jb.Team.Agents[0].Client, jb.Team.Agents[0].Model = "opencode", &model
	app := &fakeApp{onNext: stepsOf(runNew)}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	ts := turns(f.cl)
	if len(ts) != 1 || ts[0].SessionID != "" {
		t.Fatalf("turns %+v; want the one turn of a new session", ts)
	}
	if ts[0].Server == nil || ts[0].Server.BaseURL != second.URL+"/v1" {
		t.Errorf("turn on %+v, want the second server the note's own server moved to", ts[0].Server)
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "s2" || n.Servers["lan"] != second.URL+"/v1" {
		t.Errorf("note = %+v, %v; want the new session with lan on the second server", n, ok)
	}
}
