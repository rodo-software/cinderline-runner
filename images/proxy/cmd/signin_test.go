package main

// Acceptance tests for CLR-548: the gateway serves a sign-in connection with
// the access token the daemon gives it over the token channel. They run
// environment.Docker's own turn against this gateway, with only the docker
// command replaced: what the two say to each other is both sides' real code.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// daemon is a sign-in as run's accessToken serves it: a token is renewed
// when it ended or was refused.
type daemon struct {
	mu       sync.Mutex
	life     time.Duration
	n        int // the token now is access-<n>
	ends     time.Time
	renewals int
	out      bool // signed out
}

func (d *daemon) current() string { return fmt.Sprintf("access-%d", d.n) }

func (d *daemon) token(_ context.Context, c environment.Connection, refused string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.out {
		return "", environment.ErrSignedOut
	}
	if refused == d.current() || time.Now().After(d.ends) {
		d.n++
		d.renewals++
		d.ends = time.Now().Add(d.life)
	}
	return d.current(), nil
}

// signInServer is an MCP server that takes d's current token until its end.
func signInServer(t *testing.T, d *daemon) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		d.mu.Lock()
		ok := r.Header.Get("Authorization") == "Bearer "+d.current() && time.Now().Before(d.ends)
		d.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
		io.WriteString(w, "from the server")
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

// signInTurn runs one turn with srv as the sign-in connection crm and calls
// agent, in place of the agent's container, with the gateway's address. It
// returns the gateway's log and what each docker command was started with:
// its arguments, environment and input.
func signInTurn(t *testing.T, srv *httptest.Server, d *daemon, agent func(gw string)) (log string, commands []string) {
	t.Helper()
	var gw *gateway
	var gwURL string
	var mu sync.Mutex
	record := func(argv, env []string, stdin string) {
		mu.Lock()
		defer mu.Unlock()
		commands = append(commands, strings.Join(slices.Concat(argv, env, []string{stdin}), " "))
	}
	buf := &syncBuffer{}
	docker := &environment.Docker{Project: "CSR", Memory: 1 << 30, Log: slog.New(slog.DiscardHandler),
		Exec: func(_ context.Context, env []string, argv ...string) (string, error) {
			record(argv, env, "")
			for _, kv := range env {
				if config, ok := strings.CutPrefix(kv, "PROXY_GATEWAY="); ok {
					var err error
					if gw, err = newGateway(config, map[string]bool{hostOf(srv): true}, newLogger(buf)); err != nil {
						return "", err
					}
					s := httptest.NewServer(gw)
					t.Cleanup(s.Close)
					gwURL = s.URL
				}
			}
			return "", nil
		},
		Pipe: func(ctx context.Context, talk func(io.Reader, io.Writer), argv ...string) error {
			record(argv, nil, "")
			ours, theirs := net.Pipe()
			defer context.AfterFunc(ctx, func() { ours.Close() })()
			go gw.askOver(theirs)
			talk(ours, ours)
			return ctx.Err()
		},
		Stream: func(_ context.Context, env []string, stdin string, _ io.Writer, argv ...string) error {
			record(argv, env, stdin)
			agent(gwURL)
			return nil
		},
	}
	_, err := docker.Run(t.Context(), environment.Spec{Issue: "CSR-1", Dir: "/runs/CSR-1", Cmd: []string{"agent"}, Gateway: &environment.Gateway{
		Connections: []environment.Connection{{Name: "crm", URL: srv.URL + "/mcp", SignIn: true}}, Token: d.token}})
	if err != nil {
		t.Fatal(err)
	}
	return buf.String(), commands
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Requests before and after the token's end succeed with one renewal, the
// client's own Authorization is dropped, and no container is started with a
// token.
func TestSignInTurnOutlastsItsToken(t *testing.T) {
	d := &daemon{life: time.Hour, n: 1, ends: time.Now().Add(time.Second)}
	srv, s := signInServer(t, d)
	log, commands := signInTurn(t, srv, d, func(gw string) {
		for i, want := range []string{"access-1", "access-2", "access-2"} {
			if i == 1 {
				time.Sleep(time.Until(d.ends) + 10*time.Millisecond)
			}
			resp := get(t, gw+"/crm", "Authorization", "Bearer agent", "Mcp-Session-Id", "from-client")
			_, uri, h := s.last()
			if resp.StatusCode != http.StatusOK || uri != "/mcp" || !slices.Equal(h.Values("Authorization"), []string{"Bearer " + want}) || h.Get("Mcp-Session-Id") != "from-client" {
				t.Errorf("request %d = %d, arrived at %s with %v, want %s", i, resp.StatusCode, uri, h, want)
			}
		}
	})
	if d.renewals != 1 {
		t.Errorf("%d renewals, want one", d.renewals)
	}
	for _, c := range append(commands, log) {
		if strings.Contains(c, "access-") {
			t.Errorf("a token in a docker command or the gateway's log: %s", c)
		}
	}
	if !slices.Contains(commands, "docker exec --interactive cinderline-CSR-CSR-1-proxy /proxy tokens ") {
		t.Errorf("no token channel in the proxy's container among %q", commands)
	}
}

// A 401 reaches the agent as the server sent it, no request goes twice, and
// the next one carries the token of one forced renewal.
func TestSignInRefusedToken(t *testing.T) {
	d := &daemon{life: time.Hour, n: 1, ends: time.Now().Add(time.Hour)}
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		if len(got) == 1 {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, "revoked")
		}
	}))
	t.Cleanup(srv.Close)
	signInTurn(t, srv, d, func(gw string) {
		resp := get(t, gw+"/crm")
		if b := body(t, resp); resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Bearer error="invalid_token"` || b != "revoked" {
			t.Errorf("refused = %d %v %q, want the server's own answer", resp.StatusCode, resp.Header, b)
		}
		// The daemon hears of it without another request.
		for range 500 {
			d.mu.Lock()
			n := d.renewals
			d.mu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for range 2 {
			if resp := get(t, gw+"/crm"); resp.StatusCode != http.StatusOK {
				t.Errorf("next = %d", resp.StatusCode)
			}
		}
	})
	if want := []string{"Bearer access-1", "Bearer access-2", "Bearer access-2"}; !slices.Equal(got, want) || d.renewals != 1 {
		t.Errorf("the server got %q with %d renewals, want %q with one", got, d.renewals, want)
	}
}

// Without a sign-in any more the gateway refuses, with one line each, and
// serves again once an admin signed in.
func TestSignInSignedOut(t *testing.T) {
	d := &daemon{life: time.Hour, n: 1, ends: time.Now().Add(time.Hour), out: true}
	srv, s := signInServer(t, d)
	log, _ := signInTurn(t, srv, d, func(gw string) {
		if resp := get(t, gw+"/crm", "Mcp-Session-Id", "session-value"); resp.StatusCode != http.StatusForbidden || !strings.Contains(body(t, resp), "sign in again") {
			t.Errorf("signed out = %d", resp.StatusCode)
		}
		if n, _, _ := s.last(); n != 0 {
			t.Errorf("the server got %d requests", n)
		}
		d.mu.Lock()
		d.out = false
		d.mu.Unlock()
		if resp := get(t, gw+"/crm"); resp.StatusCode != http.StatusOK {
			t.Errorf("signed in again = %d", resp.StatusCode)
		}
	})
	if got := gatewayRefusals(t, log); len(got) != 1 || got[0]["connection"] != "crm" || got[0]["reason"] != signedOut || len(got[0]) != 5 {
		t.Errorf("refusals = %v, want one %s with the time, level, message, connection and reason only", got, signedOut)
	}
}

// "proxy tokens" joins its input and output to the gateway's socket, and
// again after it ended; an ask that was out when it ended fails and does not
// hang, and one before the channel is there waits for it.
func TestTokenChannelRelay(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the proxy's container is Linux, and abstract sockets are only there")
	}
	g, err := newGateway(`{"connections":[{"name":"crm","url":"https://crm.example","sign_in":true}]}`, nil, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	relay := func(first bool) (asks *io.PipeReader, answers *io.PipeWriter, ended chan error) {
		in, answers := io.Pipe()
		asks, out := io.Pipe()
		ended = make(chan error, 1)
		go func() { ended <- relayTokens(in, out) }()
		if first { // the relay may be there before the gateway
			time.Sleep(20 * time.Millisecond)
			ln, err := net.Listen("unix", tokenAddr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			go g.takeTokens(ln)
		}
		return asks, answers, ended
	}
	for i, answer := range []string{"", `{"id":1,"token":"access-1"}` + "\n"} {
		got := make(chan tokenAnswer, 1)
		go func() { got <- g.token(t.Context(), "crm", "old") }()
		asks, answers, ended := relay(i == 0)
		b := make([]byte, 200)
		n, _ := asks.Read(b)
		if want := `{"id":1,"connection":"crm","refused":"old"}` + "\n"; string(b[:n]) != want {
			t.Errorf("asked %q, want %q", b[:n], want)
		}
		io.WriteString(answers, answer)
		if i == 0 {
			answers.Close()
		}
		if a := <-got; (a.Token == "access-1") != (i == 1) || a.SignedOut {
			t.Errorf("answer %d = %+v", i, a)
		}
		answers.Close()
		if err := <-ended; err != nil {
			t.Errorf("relay = %v", err)
		}
	}
}
