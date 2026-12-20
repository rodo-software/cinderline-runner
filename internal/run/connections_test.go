package run

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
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
