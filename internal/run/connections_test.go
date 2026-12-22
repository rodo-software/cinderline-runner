package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Decision 2026-12-20-connection-credentials: a credential handed over in a
// poll's answer is stored with its address and confirmed in the next
// report, again when it arrives twice; it is served only at that address,
// and deleted once the project block drops it or lists it without one.
func TestConnectionCredentials(t *testing.T) {
	f := newFixture(t)
	var saved [][]config.Connection
	f.p.SaveConnections = func(cs []config.Connection) error { saved = append(saved, cs); return nil }
	const v, other = "cms-handover-redactiontest-0123456789", "cms-second-value-0123456789"
	cms := cinderline.McpServer{Name: "cms", URL: "https://cms.example/mcp", Credential: true}
	wiki := cinderline.McpServer{Name: "wiki", URL: "https://wiki.example/mcp", Header: "X-Key"}
	handover := func(value string) string {
		b, _ := json.Marshal([]cinderline.McpServerCredential{{ID: "h1", Name: "cms", URL: cms.URL, Value: value}})
		return `"mcp_server_credentials":` + string(b)
	}
	moved := cms
	moved.URL = "https://evil.example/mcp"
	reheadered := cms
	reheadered.Header = "X-Api-Key"
	off := cms
	off.Credential = false
	blocks := [][]cinderline.McpServer{{cms, wiki}, {cms, wiki}, {moved, wiki}, {reheadered, wiki}, {off}, {}}
	stored := func() (string, error) {
		return f.p.Secrets.ConnectionCredential(f.p.Config, config.Connection(cms))
	}
	var afterSecond string
	polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		switch n {
		case 2:
			afterSecond, _ = stored()
		case len(blocks) - 1:
			stop()
		}
		pr := proj
		pr.McpServers = blocks[n]
		extra := ""
		if n < 2 {
			extra = handover([]string{v, other}[n]) // the second arrival must not be stored again
		}
		return answer(t, pr, extra)
	})
	if len(polls) != len(blocks) {
		t.Fatalf("%d polls, want %d", len(polls), len(blocks))
	}
	if afterSecond != v {
		t.Errorf("after the hand-over arrived twice the keychain holds %q, want the first", afterSecond)
	}
	want := [][]cinderline.McpServer{{}, {cms, wiki}, {cms, wiki}, {wiki}, {wiki}, {off}}
	wantStored := [][]string{nil, {"h1"}, {"h1"}, nil, nil, nil}
	for i, p := range polls {
		if p.Report.McpServers == nil {
			t.Errorf("poll %d: mcp_servers left out, want it sent even empty", i)
		}
		if got := p.Report.McpServers; !slices.Equal(got, want[i]) {
			t.Errorf("poll %d: mcp_servers %+v, want %+v", i, got, want[i])
		}
		if got := p.Report.McpServerCredentialsStored; !slices.Equal(got, wantStored[i]) {
			t.Errorf("poll %d: stored %q, want %q", i, got, wantStored[i])
		}
		if b, _ := json.Marshal(p); strings.Contains(string(b), v) || strings.Contains(string(b), other) {
			t.Errorf("poll %d carries the credential: %s", i, b)
		}
	}
	for _, c := range []cinderline.McpServer{moved, reheadered} {
		if got, err := f.p.Secrets.ConnectionCredential(f.p.Config, config.Connection(c)); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("credential for %+v = %q, %v, want ErrNotFound", c, got, err)
		}
	}
	if _, _, err := f.p.Secrets.Get(f.p.Config, secrets.Connection("cms")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("listed without a credential, cms keeps one: %v", err)
	}
	if got := redact.String("Bearer " + other); got != "Bearer [redacted connection credential]" {
		t.Errorf("a handed-over value is not redacted: %q", got)
	}
	// The last answer may come after stop, so it is not counted.
	if len(saved) < 4 || !slices.Equal(saved[0], []config.Connection{config.Connection(cms), config.Connection(wiki)}) || !slices.Equal(saved[3], []config.Connection{config.Connection(off)}) {
		t.Errorf("saved %+v, want each changed list", saved)
	}
}

// A project block's entry the runner cannot take is left out: a name that
// is no connection name, a name twice, and a hand-over for a connection the
// block does not list with a credential, which is neither stored nor
// confirmed, so the app's entry expires.
func TestConnectionsTheRunnerDoesNotTake(t *testing.T) {
	f := newFixture(t)
	ok := cinderline.McpServer{Name: "cms", URL: "https://cms.example/mcp", Credential: true}
	bad := cinderline.McpServer{Name: "runner-token x", URL: "https://x.example", Credential: true}
	twice := ok
	twice.URL = "https://twice.example/mcp"
	none := cinderline.McpServer{Name: "wiki", URL: "https://wiki.example/mcp"}
	polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
		if n == 1 {
			stop()
		}
		pr := proj
		pr.McpServers = []cinderline.McpServer{bad, ok, twice, none}
		return answer(t, pr, `"mcp_server_credentials":[{"id":"h1","name":"wiki","url":"https://wiki.example/mcp","header":null,"value":"wiki-0123456789abc"},{"id":"h2","name":"crm","url":"https://crm.example","header":null,"value":"crm-0123456789abc"}]`)
	})
	if got, want := polls[1].Report.McpServers, []cinderline.McpServer{none}; !slices.Equal(got, want) {
		t.Errorf("mcp_servers %+v, want %+v", got, want)
	}
	if got := polls[1].Report.McpServerCredentialsStored; got != nil {
		t.Errorf("stored %q, want none", got)
	}
	for _, n := range []string{"wiki", "crm"} {
		if _, _, err := f.p.Secrets.Get(f.p.Config, secrets.Connection(n)); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s stored: %v", n, err)
		}
	}
}

// After a restart the loop starts from config.json's list: a credential
// stored before is served in the first report, and dropped by the first
// answer that no longer lists it.
func TestConnectionsFromConfigAtStart(t *testing.T) {
	f := newFixture(t)
	c := config.Connection{Name: "cms", URL: "https://cms.example/mcp", Credential: true}
	f.p.Config.Connections = []config.Connection{c}
	if _, err := f.p.Secrets.SetConnection(f.p.Config, c, "cms-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	polls := runLoop(t, f, &fakeApp{}, nil, nil, stopAt(1, answer(t, proj, "")))
	if got, want := polls[0].Report.McpServers, []cinderline.McpServer{cinderline.McpServer(c)}; !slices.Equal(got, want) {
		t.Errorf("mcp_servers %+v, want %+v", got, want)
	}
	if got := polls[1].Report.McpServers; len(got) != 0 {
		t.Errorf("after the app dropped it, mcp_servers %+v", got)
	}
	if _, _, err := f.p.Secrets.Get(f.p.Config, secrets.Connection("cms")); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("dropped by the app, cms keeps its credential: %v", err)
	}
}

// CLR-505: a connection whose credential could not be deleted stays in the
// saved list, after the app's own, until a later poll's delete works.
func TestConnectionKeptUntilItsCredentialIsDeleted(t *testing.T) {
	f := newFixture(t)
	gone := config.Connection{Name: "cms", URL: "https://cms.example/mcp", Credential: true}
	off := config.Connection{Name: "wiki", URL: "https://wiki.example/mcp"}
	on := off
	on.Credential = true // until the app lists wiki without one
	var saved [][]config.Connection
	f.p.SaveConnections = func(cs []config.Connection) error { saved = append(saved, cs); return nil }
	l := &loop{p: f.p, connections: []config.Connection{gone, on}}
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	block := []cinderline.McpServer{cinderline.McpServer(off)}
	l.takeConnections(block, nil)
	l.takeConnections(block, nil) // fails again: nothing new to save
	keyring.MockInit()
	l.takeConnections(block, nil)
	if want := [][]config.Connection{{off, gone, on}, {off}}; !reflect.DeepEqual(saved, want) {
		t.Errorf("saved %+v, want %+v", saved, want)
	}
}

// Decision 2026-12-22-connection-sign-in: every report says the runner
// speaks sign-in; a connection the block lists with one is reported with
// credential true only while its sign-in is held for the listed address, else
// with false (CLR-547), and never for a fixed credential stored there; the sign-in is deleted
// once the block lists another address, lists it without one or drops it.
// No token is in a report, a log line or the saved list.
func TestConnectionSignIns(t *testing.T) {
	crm := cinderline.McpServer{Name: "crm", URL: "https://crm.example/mcp", SignIn: true}
	held := cinderline.McpServer{Name: "crm", URL: crm.URL, Credential: true}
	moved, off, both := crm, crm, crm
	moved.URL = "https://evil.example/mcp"
	off.SignIn = false
	needed, movedNeeded := off, moved // reported: "Sign-in needed" in the app
	movedNeeded.SignIn = false
	both.Credential = true // against the contract: the sign-in counts
	v := secrets.SignIn{AccessToken: "crm-access-" + strings.Repeat("a", 2000), RenewalToken: "crm-renewal-" + strings.Repeat("r", 2000)}
	for what, c := range map[string]struct {
		last   []cinderline.McpServer // the second answer's block, after crm's own
		want   []cinderline.McpServer // the report after it
		stays  bool
		stored bool // a sign-in is stored at all
	}{
		"listed still":       {[]cinderline.McpServer{crm}, []cinderline.McpServer{held}, true, true},
		"with a credential":  {[]cinderline.McpServer{both}, []cinderline.McpServer{held}, true, true},
		"another address":    {[]cinderline.McpServer{moved}, []cinderline.McpServer{movedNeeded}, false, true},
		"without a sign-in":  {[]cinderline.McpServer{off}, []cinderline.McpServer{off}, false, true},
		"dropped":            {nil, nil, false, true},
		"no sign-in is held": {[]cinderline.McpServer{crm}, []cinderline.McpServer{needed}, false, false},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFixture(t)
			var log strings.Builder
			f.p.Log = slog.New(slog.NewTextHandler(&log, nil)) // not redacted
			var saved [][]config.Connection
			f.p.SaveConnections = func(cs []config.Connection) error { saved = append(saved, cs); return nil }
			if _, err := f.p.Secrets.SetConnection(f.p.Config, config.Connection(held), "crm-fixed-0123456789"); err != nil {
				t.Fatal(err)
			}
			if c.stored {
				if err := f.p.Secrets.SetSignIn(f.p.Config, config.Connection(crm), v); err != nil {
					t.Fatal(err)
				}
			}
			polls := runLoop(t, f, &fakeApp{}, nil, nil, func(n int, _ cinderline.PollRequest, stop func()) reply {
				pr := proj
				pr.McpServers = []cinderline.McpServer{crm}
				if n > 0 {
					pr.McpServers = c.last
				}
				if n == 2 {
					stop()
				}
				return answer(t, pr, "")
			})
			first := []cinderline.McpServer{held}
			if !c.stored {
				first = []cinderline.McpServer{needed}
			}
			for i, want := range [][]cinderline.McpServer{nil, first, c.want} {
				if got := polls[i].Report.McpServers; !slices.Equal(got, want) {
					t.Errorf("poll %d: mcp_servers %+v, want %+v", i, got, want)
				}
				b, _ := json.Marshal(polls[i])
				if !strings.Contains(string(b), `"mcp_server_sign_ins":[]`) || strings.Contains(string(b), "crm-access") || strings.Contains(string(b), "crm-renewal") {
					t.Errorf("poll %d: %s", i, b)
				}
			}
			if _, _, err := f.p.Secrets.SignIn(f.p.Config, config.Connection(crm)); (err == nil) != c.stays {
				t.Errorf("the sign-in after it: %v, want it there: %v", err, c.stays)
			}
			if s := fmt.Sprint(saved, log.String()); strings.Contains(s, "crm-access") || strings.Contains(s, "crm-renewal") {
				t.Errorf("a token in the saved list or the log: %s", s)
			}
		})
	}
}

// A sign-in that could not be deleted is tried again at the next answer,
// as a credential is; one made meanwhile for the new address stays.
func TestSignInKeptUntilDeleted(t *testing.T) {
	old := config.Connection{Name: "crm", URL: "https://old.example/mcp", SignIn: true}
	moved := old
	moved.URL = "https://new.example/mcp"
	for _, again := range []bool{false, true} {
		f := newFixture(t)
		var saved [][]config.Connection
		f.p.SaveConnections = func(cs []config.Connection) error { saved = append(saved, cs); return nil }
		l := &loop{p: f.p, connections: []config.Connection{old}}
		keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
		block := []cinderline.McpServer{cinderline.McpServer(moved)}
		l.takeConnections(block, nil)
		l.takeConnections(block, nil) // fails again: nothing new to save
		keyring.MockInit()
		at := old // what the keychain holds once it works again
		if again {
			at = moved
		}
		if err := f.p.Secrets.SetSignIn(f.p.Config, at, secrets.SignIn{AccessToken: "crm-access-0123456789"}); err != nil {
			t.Fatal(err)
		}
		l.takeConnections(block, nil)
		if want := [][]config.Connection{{moved, old}, {moved}}; !reflect.DeepEqual(saved, want) {
			t.Errorf("saved %+v, want %+v", saved, want)
		}
		if _, _, err := f.p.Secrets.SignIn(f.p.Config, at); (err == nil) != again {
			t.Errorf("the sign-in for %s: %v, want it there: %v", at.URL, err, again)
		}
	}
}

// A kept connection never puts a name twice, nor more than the contract's
// most, in the report.
func TestServedWithKeptConnections(t *testing.T) {
	f := newFixture(t)
	l := &loop{p: f.p}
	for i := range cinderline.MaxMcpServers {
		l.connections = append(l.connections, config.Connection{Name: fmt.Sprintf("c%d", i), URL: "https://c.example/mcp"})
	}
	want := l.served()
	twice := l.connections[0]
	twice.Credential = true
	kept := config.Connection{Name: "gone", URL: "https://gone.example/mcp", Credential: true}
	for _, c := range []config.Connection{twice, kept} {
		if _, err := f.p.Secrets.SetConnection(f.p.Config, c, "kept-0123456789abcdef"); err != nil {
			t.Fatal(err)
		}
	}
	l.connections = append(l.connections, twice, kept)
	if got := l.served(); !slices.Equal(got, want) {
		t.Errorf("served %+v, want %+v", got, want)
	}
	l.connections = []config.Connection{l.connections[0], twice}
	if got := l.served(); !slices.Equal(got, want[:1]) {
		t.Errorf("served %+v, want %+v", got, want[:1])
	}
}

// connectionsJob is a solo job naming the connections of block, and pr the
// project whose block lists them: cms with its credential stored, wiki
// without one, docs whose credential was stored for another address, local
// on the runner's own machine, and ghost, which the block does not list.
func connectionsJob(t *testing.T, f *fixture, credential string) (cinderline.Job, cinderline.Project) {
	t.Helper()
	block := []cinderline.McpServer{
		{Name: "cms", URL: "https://cms.example/mcp", Credential: true},
		{Name: "wiki", URL: "https://wiki.example/mcp", Header: "X-Key"},
		{Name: "docs", URL: "https://docs.example/mcp", Credential: true},
		{Name: "local", URL: "https://localhost:8443/mcp"},
	}
	if _, err := f.p.Secrets.SetConnection(f.p.Config, config.Connection(block[0]), credential); err != nil {
		t.Fatal(err)
	}
	if _, err := f.p.Secrets.SetConnection(f.p.Config, config.Connection{Name: "docs", URL: "https://old.example/mcp", Credential: true}, "docs-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	jb := soloJob()
	for _, s := range append(block, cinderline.McpServer{Name: "ghost", URL: "https://ghost.example/mcp"}) {
		jb.McpServers = append(jb.McpServers, cinderline.JobMcpServer{Name: s.Name, URL: s.URL, Header: s.Header})
	}
	pr := proj
	pr.McpServers = block
	return jb, pr
}

// CLR-479: at prepare each connection the job names is loaded or failed,
// reported in the first request's workspace; every agent turn of the run,
// the lead's and a helper's on a sub-issue without a Cinderline token
// alike, gets the loaded ones for its gateway, credentials included, and
// the check gets none. A job without connections starts no gateway.
func TestRunGivesEveryAgentTurnItsConnections(t *testing.T) {
	const credential = "cms-credential-0123456789abcdef"
	f := newFixture(t)
	jb, pr := connectionsJob(t, f, credential)
	f.cl.Runs = []client.RunReply{ok("s1", "Planned."), ok("w1", "Part done.")}
	f.env.Runs = []environment.RunReply{{}}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`,
		`{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, `{"kind":"done","session":"kept"}`)}
	if started, err := f.p.run(context.Background(), app.client(t), pr, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	reqs := app.requests()
	if got, want := stateList(reqs[0].Workspace.McpServers), []string{"cms=loaded", "wiki=loaded", "docs=failed", "local=failed", "ghost=failed"}; !slices.Equal(got, want) {
		t.Errorf("workspace.mcp_servers %q, want %q", got, want)
	}
	want := &environment.Gateway{Connections: []environment.Connection{
		{Name: "cms", URL: "https://cms.example/mcp", Credential: credential},
		{Name: "wiki", URL: "https://wiki.example/mcp", Header: "X-Key"},
	}}
	ts := turns(f.cl)
	if len(ts) != 2 || ts[1].Token != "" {
		t.Fatalf("turns %+v, want the lead's and a helper's without a token", ts)
	}
	for i, turn := range ts {
		if !reflect.DeepEqual(turn.Gateway, want) {
			t.Errorf("turn %d: gateway %+v, want %+v", i, turn.Gateway, want)
		}
	}
	if calls := f.env.Calls(); len(calls) != 1 || calls[0].Args[0].(environment.Spec).Gateway != nil {
		t.Errorf("check runs %+v, want one without a gateway", calls)
	}
	if got := redact.String(credential); got == credential {
		t.Error("the redactor does not know the credential")
	}
	for _, r := range reqs {
		if b, _ := json.Marshal(r); strings.Contains(string(b), credential) {
			t.Errorf("a next request carries the credential: %s", b)
		}
	}

	g := newFixture(t)
	g.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	app = &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"kept"}`)}
	if _, err := g.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Workspace.McpServers; s != nil {
		t.Errorf("workspace.mcp_servers %+v, want none", s)
	}
	if ts := turns(g.cl); len(ts) != 1 || ts[0].Gateway != nil {
		t.Errorf("turns %+v, want one without a gateway", ts)
	}
}

// The merge turn gets the connections too (Q8): a resolve step's turn has
// the run's gateway.
func TestResolveTurnGetsTheConnections(t *testing.T) {
	f := newFixture(t)
	jb, pr := connectionsJob(t, f, "cms-credential-0123456789abcdef")
	f.ws.MergeBases = append([]workspace.MergeBaseReply{{}, {Conflicts: []string{"a.go"}}}, f.ws.MergeBases...)
	f.ws.Logs = []workspace.LogReply{{Log: "abc fix"}}
	f.ws.Cleans = []workspace.BoolReply{{Yes: true}}
	f.ws.Ancestors = []workspace.IsAncestorReply{{Yes: true}, {Yes: true}}
	f.ws.Markers = []workspace.BoolReply{{}}
	f.cl.Runs = []client.RunReply{ok("r1", "Merged.")}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish","resolve_conflicts":true}`, `{"kind":"resolve","agent":"Coder","session":"new","token":null,"prompt":"Resolve."}`)}
	if _, err := f.p.run(context.Background(), app.client(t), pr, jb, 0); err != nil {
		t.Fatal(err)
	}
	if lasts := app.lasts(); len(lasts) != 2 || lasts[1].Step != "resolve" {
		t.Fatalf("lasts %+v, want a resolve", lasts)
	}
	if ts := turns(f.cl); len(ts) != 1 || ts[0].Gateway == nil || len(ts[0].Gateway.Connections) != 2 {
		t.Errorf("resolve turns %+v, want one with the two loaded connections", ts)
	}
}

// Under strict, only a connection whose host is on the proxy's local
// entries is loaded, and the turn's gateway is told it is strict.
func TestStrictRunLoadsOnlyLocallyAllowedConnections(t *testing.T) {
	f := newFixture(t)
	f.p.HostPolicy = config.HostsStrict
	f.p.ProxyHosts = []string{"wiki.example:443"}
	jb, pr := connectionsJob(t, f, "cms-credential-0123456789abcdef")
	f.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"kept"}`)}
	if _, err := f.p.run(context.Background(), app.client(t), pr, jb, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := stateList(app.requests()[0].Workspace.McpServers), []string{"cms=failed", "wiki=loaded", "docs=failed", "local=failed", "ghost=failed"}; !slices.Equal(got, want) {
		t.Errorf("workspace.mcp_servers %q, want %q", got, want)
	}
	if ts := turns(f.cl); len(ts) != 1 || ts[0].Gateway == nil || !ts[0].Gateway.Strict || len(ts[0].Gateway.Connections) != 1 || ts[0].Gateway.Connections[0].Name != "wiki" {
		t.Errorf("turns %+v, want a strict gateway with wiki only", ts)
	}
}

// A connection the job names is failed for each thing the gateway or the
// app's rules would refuse, and the run checks each name once.
func TestRunConnectionsChecks(t *testing.T) {
	f := newFixture(t)
	block := []cinderline.McpServer{
		{Name: "ok", URL: "https://ok.example/mcp"},
		{Name: "cinderline", URL: "https://cs.example/mcp"},
		{Name: "plain", URL: "http://plain.example/mcp"},
		{Name: "user", URL: "https://me:pw@user.example/mcp"},
		{Name: "header", URL: "https://header.example/mcp", Header: "X Key"},
		{Name: "private", URL: "https://10.0.0.5/mcp"},
		{Name: "cgnat", URL: "https://100.64.1.2/mcp"},
		{Name: "gateway", URL: "https://host.docker.internal/mcp"},
		{Name: "port", URL: "https://port.example:99999/mcp"},
		{Name: "moved", URL: "https://moved.example/mcp"},
	}
	var job []cinderline.JobMcpServer
	for _, s := range block {
		job = append(job, cinderline.JobMcpServer{Name: s.Name, URL: s.URL, Header: s.Header})
	}
	job[len(job)-1].URL = "https://elsewhere.example/mcp"
	loaded, states := f.p.runConnections("CSR-1", job, block, config.HostLevel{Policy: config.HostsConsent})
	if got, want := stateList(states), []string{"ok=loaded", "cinderline=failed", "plain=failed", "user=failed", "header=failed", "private=failed", "cgnat=failed", "gateway=failed", "port=failed", "moved=failed"}; !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
	if len(loaded) != 1 || loaded[0].Name != "ok" {
		t.Errorf("loaded %+v, want ok", loaded)
	}
	if _, states := f.p.runConnections("CSR-1", []cinderline.JobMcpServer{job[0], job[0]}, block, config.HostLevel{}); !slices.Equal(stateList(states), []string{"ok=loaded", "ok=failed"}) {
		t.Errorf("a name twice: %q", stateList(states))
	}
	// CLR-511: a trailing dot names the same host.
	for _, u := range []string{"https://localhost./mcp", "https://host.docker.internal./mcp"} {
		dot := cinderline.McpServer{Name: "dot", URL: u}
		if _, states := f.p.runConnections("CSR-1", []cinderline.JobMcpServer{{Name: dot.Name, URL: dot.URL}}, []cinderline.McpServer{dot}, config.HostLevel{Policy: config.HostsConsent}); stateList(states)[0] != "dot=failed" {
			t.Errorf("%s: %q", u, stateList(states))
		}
	}
	// A local entry trusts even a private address, as in the proxy.
	f.p.ProxyHosts = []string{"10.0.0.5:443"}
	if _, states := f.p.runConnections("CSR-1", job[5:6], block, config.HostLevel{Policy: config.HostsStrict}); stateList(states)[0] != "private=loaded" {
		t.Errorf("a local entry's private address: %q", stateList(states))
	}
}

// CLR-548: a sign-in connection is loaded only while a sign-in is held for
// exactly its address, and the run goes on without it otherwise. The turn's
// gateway gets no token in its configuration; it asks for one during the
// turn, which may outlast it, and renews one the server refused.
func TestRunServesASignedInConnection(t *testing.T) {
	clk := useFakeClock(t)
	r := newRenewing(t, func(v *secrets.SignIn) { v.Ends = v.Ends.Add(time.Minute) })
	pr, jb := proj, soloJob()
	pr.McpServers = []cinderline.McpServer{
		{Name: "crm", URL: r.crm.URL, SignIn: true},
		{Name: "elsewhere", URL: "https://new.example/mcp", SignIn: true},
		{Name: "never", URL: "https://never.example/mcp", SignIn: true},
		{Name: "ended", URL: "https://ended.example/mcp", SignIn: true},
	}
	r.hold(t, config.Connection{Name: "elsewhere", URL: "https://old.example/mcp"}, nil)
	r.hold(t, config.Connection{Name: "ended", URL: "https://ended.example/mcp"}, func(v *secrets.SignIn) { v.RenewalToken, v.Ends = "", now() })
	for _, s := range pr.McpServers {
		jb.McpServers = append(jb.McpServers, cinderline.JobMcpServer{Name: s.Name, URL: s.URL})
	}
	r.cl.Runs = []client.RunReply{ok("s1", "Done.")}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"done","session":"kept"}`)}
	if started, err := r.p.run(t.Context(), app.client(t), pr, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if got, want := stateList(app.requests()[0].Workspace.McpServers), []string{"crm=loaded", "elsewhere=failed", "never=failed", "ended=failed"}; !slices.Equal(got, want) {
		t.Errorf("workspace.mcp_servers %q, want %q", got, want)
	}
	if n := strings.Count(r.log.String(), "no sign-in held for its address"); n != 3 {
		t.Errorf("%d lines give the reason, want 3: %s", n, r.log)
	}
	ts := turns(r.cl)
	if len(ts) != 1 || ts[0].Gateway == nil || ts[0].Gateway.Token == nil {
		t.Fatalf("turns %+v, want one whose gateway may ask for a token", ts)
	}
	gw := ts[0].Gateway
	crm := environment.Connection{Name: "crm", URL: r.crm.URL, SignIn: true}
	if !slices.Equal(gw.Connections, []environment.Connection{crm}) {
		t.Errorf("connections %+v, want %+v and no token", gw.Connections, crm)
	}
	asks := func(refused, want string, renewals int) {
		t.Helper()
		if got, err := gw.Token(t.Context(), crm, refused); got != want || err != nil || len(r.f.swapped()) != renewals {
			t.Errorf("token = %q, %v after %d renewals, want %q after %d", got, err, len(r.f.swapped()), want, renewals)
		}
	}
	asks("", oldAccess, 0)
	clk.add(2 * time.Minute) // the first token's end
	asks("", newAccess, 1)
	asks("", newAccess, 1)
	r.f.set("POST /token", object{"access_token": "third-access-0123456789"})
	asks(newAccess, "third-access-0123456789", 2)
	asks(newAccess, "third-access-0123456789", 2)
	if err := r.p.Secrets.DeleteSignIn(r.p.Config, "crm"); err != nil {
		t.Fatal(err)
	}
	if got, err := gw.Token(t.Context(), crm, ""); got != "" || !errors.Is(err, environment.ErrSignedOut) {
		t.Errorf("signed out: %q, %v", got, err)
	}
}
