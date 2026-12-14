package run

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/client"
)

// resumeOnEntry is a run step of Coder that resumes its session on the entry named
// by fields, such as `"client":"codex","model":"gpt-x"` (CL-766).
func resumeOnEntry(fields string) string {
	return strings.Replace(strings.Replace(runNew, `"new"`, `"resume"`, 1), `"agent":"Coder"`, `"agent":"Coder",`+fields, 1)
}

// A step that moves the agent to another client runs the turn there, in a
// new session, reports usage for the entry's model, and keeps that session
// as its client's.
func TestAStepOnAnotherClientRunsThereInANewSession(t *testing.T) {
	f := newFixture(t)
	codex := &client.Fake{Runs: []client.RunReply{ok("th-1", "Moved.")}}
	f.p.Clients["codex"] = codex
	f.cl.Runs = []client.RunReply{ok("sess-1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew, resumeOnEntry(`"client":"codex","model":"gpt-x","effort":"high"`))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if n := len(turns(f.cl)); n != 1 {
		t.Fatalf("%d Claude Code turns, want the first only", n)
	}
	got := turns(codex)
	if len(got) != 1 || got[0].SessionID != "" || got[0].Model != "gpt-x" || got[0].Effort != "high" {
		t.Fatalf("codex turns = %+v; want one in a new session on gpt-x, high", got)
	}
	lasts := app.lasts()
	if len(lasts) != 2 || lasts[1].Outcome != "finished" || lasts[1].Usage == nil || deref(lasts[1].Usage.Model) != "gpt-x" {
		t.Fatalf("lasts = %+v", lasts)
	}
	if n, ok := f.p.readNote("CSR-1"); !ok || n.Session != "th-1" || n.Client != "codex" || n.Model != "gpt-x" {
		t.Errorf("note = %+v, %v; want the codex session", n, ok)
	}
}

// A step on the same client and another model resumes the session on it
// where the client can, and starts a new one where it keeps a resumed
// session's model (Vibe); the log says which.
func TestAStepOnAnotherModelResumesWhereTheClientCan(t *testing.T) {
	for _, tc := range []struct {
		client, session, log string
	}{
		{"claude", "sess-1", `msg="session resumed on another model"`},
		{"vibe", "", `msg="new session started in place of the one the step resumes"`},
	} {
		t.Run(tc.client, func(t *testing.T) {
			f := newFixture(t)
			var logs bytes.Buffer
			f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
			f.p.Clients = map[string]client.Client{tc.client: f.cl}
			f.cl.Runs = []client.RunReply{ok("sess-1", "Done."), ok("sess-2", "Again.")}
			jb := soloJob()
			jb.Team.Agents[0].Client, jb.Team.Agents[0].Model = tc.client, ptr("model-a")
			app := &fakeApp{onNext: stepsOf(runNew, resumeOnEntry(`"client":"`+tc.client+`","model":"model-b","effort":null`))}
			if _, err := f.p.run(t.Context(), app.client(t), proj, jb, 0); err != nil {
				t.Fatal(err)
			}
			got := turns(f.cl)
			if len(got) != 2 || got[0].Model != "model-a" || got[1].Model != "model-b" || got[1].SessionID != tc.session {
				t.Fatalf("turns = %+v; want the second on model-b in session %q", got, tc.session)
			}
			if !strings.Contains(logs.String(), tc.log) {
				t.Errorf("log lacks %s:\n%s", tc.log, logs.String())
			}
			if lasts := app.lasts(); len(lasts) != 2 || lasts[1].Usage == nil || deref(lasts[1].Usage.Model) != "model-b" {
				t.Errorf("lasts = %+v", lasts)
			}
		})
	}
}

// An entry on a client the runner does not run is not started, as an agent
// of the job's on one is.
func TestAStepOnAClientNotRunIsNotStarted(t *testing.T) {
	f := newFixture(t)
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"agent":"Coder"`, `"agent":"Coder","client":"gemini","model":"g-1","effort":null`, 1))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "not_started" || lasts[0].ErrorCode != "client_not_run" {
		t.Fatalf("lasts = %+v", lasts)
	}
	if n := len(turns(f.cl)); n != 0 {
		t.Errorf("%d turns, want none", n)
	}
}
