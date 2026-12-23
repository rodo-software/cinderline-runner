package main

// Acceptance tests for CLR-476: the gateway forwards an agent's MCP requests
// to a connection's own address with its credential added, streams both
// ways, follows no redirect, and serves only the connections the turn's host
// policy lets it reach.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// seen is what a backend received: the last request's URL and headers.
type seen struct {
	mu     sync.Mutex
	count  int
	uri    string
	header http.Header
}

func (s *seen) record(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	s.uri, s.header = r.URL.RequestURI(), r.Header.Clone()
}

func (s *seen) last() (int, string, http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count, s.uri, s.header
}

// backend is a local MCP server that records each request and answers with
// its own session header.
func backend(t *testing.T) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		w.Header().Set("Mcp-Session-Id", "from-server")
		io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

// startGateway serves config with allow as the proxy's list, and returns
// its base URL and its log.
func startGateway(t *testing.T, config gatewayConfig, allow ...string) (string, *syncBuffer) {
	t.Helper()
	set, err := parseAllow(allow)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(config)
	log := &syncBuffer{}
	g, err := newGateway(string(b), set, newLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return srv.URL, log
}

func hostOf(srv *httptest.Server) string { return srv.Listener.Addr().String() }

// gatewayRefusals are the gateway's log lines of refused requests and connections.
func gatewayRefusals(t *testing.T, log string) []map[string]any {
	t.Helper()
	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if m["msg"] == "connection refused" {
			if m["time"] == nil {
				t.Errorf("refusal %v has no time", m)
			}
			got = append(got, m)
		}
	}
	return got
}

func get(t *testing.T, u string, header ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func TestGatewayAddsTheCredentialAndDropsTheClients(t *testing.T) {
	srv, s := backend(t)
	gw, _ := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{
		{Name: "default", URL: srv.URL + "/mcp?team=a", Credential: "secret-1"},
		{Name: "named", URL: srv.URL + "/v1/", Header: "X-Api-Key", Credential: "secret-2"},
		{Name: "open", URL: srv.URL + "/mcp"},
	}}, hostOf(srv))
	clients := []string{"Authorization", "Bearer agent", "X-Api-Key", "agent", "Mcp-Session-Id", "from-client"}

	for _, tc := range []struct {
		path, uri, header, value, absent string
	}{
		{"/default", "/mcp?team=a", "Authorization", "Bearer secret-1", ""},
		{"/default/sub/p%2Fq?x=1", "/mcp/sub/p%2Fq?team=a&x=1", "Authorization", "Bearer secret-1", ""},
		{"/named/tools?x=1", "/v1/tools?x=1", "X-Api-Key", "secret-2", "Authorization"},
		{"/named/", "/v1/", "X-Api-Key", "secret-2", "Authorization"},
	} {
		resp := get(t, gw+tc.path, clients...)
		_, uri, h := s.last()
		if resp.StatusCode != http.StatusOK || uri != tc.uri {
			t.Errorf("%s: %d, arrived as %q, want %q", tc.path, resp.StatusCode, uri, tc.uri)
		}
		if got := h.Values(tc.header); len(got) != 1 || got[0] != tc.value {
			t.Errorf("%s: %s = %q, want %q", tc.path, tc.header, got, tc.value)
		}
		if got := h.Get(tc.absent); tc.absent != "" && got != "" {
			t.Errorf("%s: the client's %s arrived: %q", tc.path, tc.absent, got)
		}
		if got := h.Get("Mcp-Session-Id"); got != "from-client" {
			t.Errorf("%s: Mcp-Session-Id = %q, want the client's", tc.path, got)
		}
		if got := resp.Header.Get("Mcp-Session-Id"); got != "from-server" {
			t.Errorf("%s: answer's Mcp-Session-Id = %q, want the server's", tc.path, got)
		}
	}

	// Without a credential no header is added, and the client's are still dropped.
	get(t, gw+"/open", clients...)
	if _, uri, h := s.last(); uri != "/mcp" || h.Get("Authorization") != "" || h.Get("X-Api-Key") != "agent" {
		t.Errorf("no credential: %q with %v", uri, h)
	}
}

func TestGatewayStreamsBothWays(t *testing.T) {
	gotFirst, release := make(chan string), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 5)
		n, _ := io.ReadFull(r.Body, buf)
		gotFirst <- string(buf[:n]) // before the client sent the rest
		rest, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-release // the second event only once the client read the first
		io.WriteString(w, "data: 2 "+string(rest)+"\n\n")
	}))
	t.Cleanup(srv.Close)
	gw, _ := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{{Name: "mcp", URL: srv.URL, Credential: "c"}}}, hostOf(srv))

	pr, pw := io.Pipe()
	done := make(chan *http.Response)
	go func() {
		resp, err := http.Post(gw+"/mcp", "application/json", pr)
		if err != nil {
			t.Error(err)
			close(done)
			return
		}
		done <- resp
	}()
	io.WriteString(pw, "first")
	select {
	case got := <-gotFirst:
		if got != "first" {
			t.Fatalf("first part = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the body's first part did not arrive before its end")
	}
	io.WriteString(pw, "second")
	pw.Close()
	resp := <-done
	if resp == nil {
		return
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	read := make(chan string)
	go func() { line, _ := r.ReadString('\n'); read <- line }()
	select {
	case line := <-read:
		if line != "data: 1\n" {
			t.Errorf("first event = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first event did not arrive before the answer's end")
	}
	close(release)
	rest, _ := io.ReadAll(r)
	if string(rest) != "\ndata: 2 second\n\n" {
		t.Errorf("rest = %q", rest)
	}
}

func TestGatewayFollowsNoRedirect(t *testing.T) {
	var other atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	t.Cleanup(elsewhere.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	gw, _ := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{{Name: "mcp", URL: srv.URL, Credential: "c"}}},
		hostOf(srv), hostOf(elsewhere))
	resp := get(t, gw+"/mcp")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != elsewhere.URL+"/steal" {
		t.Errorf("answer = %d to %q, want the 302 as it is", resp.StatusCode, resp.Header.Get("Location"))
	}
	if n := other.Load(); n != 0 {
		t.Errorf("the other host got %d requests", n)
	}
}

func TestGatewayRefusesUnknownNamesAndPathsOutside(t *testing.T) {
	srv, s := backend(t)
	gw, log := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{{Name: "mcp", URL: srv.URL + "/base/mcp", Credential: "c"}}}, hostOf(srv))
	for path, want := range map[string]int{
		"/other/x":           http.StatusNotFound,
		"/":                  http.StatusNotFound,
		"/mcp/../admin":      http.StatusBadRequest,
		"/mcp/%2e%2e/admin":  http.StatusBadRequest,
		"/mcp/a/./b":         http.StatusBadRequest,
		"/mcp/..%2Fadmin":    http.StatusBadRequest,
		"/mcp/fine..name/ok": http.StatusOK,
	} {
		// A raw request line, so no client cleans the path first.
		c, err := net.Dial("tcp", strings.TrimPrefix(gw, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: proxy\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		c.Close()
		if resp.StatusCode != want {
			t.Errorf("%s = %d, want %d", path, resp.StatusCode, want)
		}
	}
	if n, uri, _ := s.last(); n != 1 || uri != "/base/mcp/fine..name/ok" {
		t.Errorf("backend got %d requests, last %q; want only the one inside", n, uri)
	}
	reasons := map[string]int{}
	for _, r := range gatewayRefusals(t, log.String()) {
		reasons[r["reason"].(string)]++
	}
	if reasons[unknownConnection] != 2 || reasons[badPath] != 4 {
		t.Errorf("refusals = %v", reasons)
	}
}

// A server may answer TRACE with the request it received, the credential
// included, so neither method reaches it (CLR-495).
func TestGatewayRefusesTraceAndConnect(t *testing.T) {
	srv, s := backend(t)
	gw, log := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{{Name: "mcp", URL: srv.URL, Credential: "c"}}}, hostOf(srv))
	for _, method := range []string{http.MethodTrace, http.MethodConnect} {
		// A raw request line: Go's client sends a CONNECT without its path.
		c, err := net.Dial("tcp", strings.TrimPrefix(gw, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c, method+" /mcp/ HTTP/1.1\r\nHost: proxy\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		c.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", method, resp.StatusCode)
		}
	}
	if n, _, _ := s.last(); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	got := gatewayRefusals(t, log.String())
	if len(got) != 2 || got[0]["reason"] != badMethod || got[1]["reason"] != badMethod {
		t.Errorf("refusals = %v, want two %s", got, badMethod)
	}
}

// Under strict only the runner's own allowlist counts; under log or consent
// a host is approved as from the app: never the runner's machine and never
// a private address.
func TestGatewayServesOnlyHostsThePolicyAllows(t *testing.T) {
	srv, s := backend(t)
	for _, tc := range []struct {
		name   string
		strict bool
		url    string
		allow  []string
		reason string
	}{
		{"strict-unlisted", true, srv.URL, nil, notAllowed},
		{"strict-app-approved", true, srv.URL, []string{"public:" + hostOf(srv)}, notAllowed},
		{"strict-other-port", true, "http://mcp.example:8080/", []string{"mcp.example:80"}, notAllowed},
		{"consent-loopback", false, srv.URL, nil, runnerMachine},
		{"consent-docker-host", false, "https://host.docker.internal/mcp", nil, runnerMachine},
		{"consent-private-ip", false, "https://10.0.0.5/mcp", nil, privateAddress},
		{"consent-private-ipv6", false, "https://[fc00::1]:8443/mcp", nil, privateAddress},
	} {
		gw, log := startGateway(t, gatewayConfig{Strict: tc.strict, Connections: []connection{{Name: "mcp", URL: tc.url, Credential: "c"}}}, tc.allow...)
		atStart := log.String()
		got := gatewayRefusals(t, atStart)
		if len(got) != 1 || got[0]["connection"] != "mcp" || got[0]["reason"] != tc.reason {
			t.Errorf("%s: refusals at start = %v, want one %s", tc.name, got, tc.reason)
		}
		if resp := get(t, gw+"/mcp"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: served with %d", tc.name, resp.StatusCode)
		}
		if log.String() != atStart {
			t.Errorf("%s: a request logged the refusal again: %s", tc.name, log)
		}
	}
	if n, _, _ := s.last(); n != 0 {
		t.Errorf("a refused connection reached the server %d times", n)
	}
	// A local entry is trusted under any policy, as in the proxy.
	gw, _ := startGateway(t, gatewayConfig{Connections: []connection{{Name: "mcp", URL: srv.URL, Credential: "c"}}}, hostOf(srv))
	if resp := get(t, gw+"/mcp"); resp.StatusCode != http.StatusOK {
		t.Errorf("listed under consent = %d", resp.StatusCode)
	}
}

func TestGatewayReachesAnApprovedHostAtPublicAddressesOnly(t *testing.T) {
	srv, s := backend(t)
	saved := dialPublic
	t.Cleanup(func() { dialPublic = saved })
	var targets []string
	dialPublic = func(ctx context.Context, network, target string, _ func(string, string, syscall.RawConn) error) (net.Conn, error) {
		targets = append(targets, target)
		return (&net.Dialer{}).DialContext(ctx, network, hostOf(srv))
	}
	gw, _ := startGateway(t, gatewayConfig{Connections: []connection{{Name: "mcp", URL: "http://MCP.example/mcp", Credential: "c"}}})
	if resp := get(t, gw+"/mcp"); resp.StatusCode != http.StatusOK {
		t.Fatalf("approved host = %d", resp.StatusCode)
	}
	if n, _, h := s.last(); n != 1 || h.Get("Authorization") != "Bearer c" || len(targets) != 1 || targets[0] != "MCP.example:80" {
		t.Errorf("got %d requests via %q with %v", n, targets, h)
	}

	// A name that resolves to a private address is refused at the dial.
	resolver := loopbackResolver(t, 192, 168, 1, 1)
	dialPublic = func(ctx context.Context, network, target string, control func(string, string, syscall.RawConn) error) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second, Resolver: resolver, Control: control}).DialContext(ctx, network, target)
	}
	gw, log := startGateway(t, gatewayConfig{Connections: []connection{{Name: "internal", URL: "http://internal.example/mcp", Credential: "c"}}})
	if resp := get(t, gw+"/internal"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("private address = %d, want 403", resp.StatusCode)
	}
	if got := gatewayRefusals(t, log.String()); len(got) != 1 || got[0]["connection"] != "internal" || got[0]["reason"] != privateAddress {
		t.Errorf("refusals = %v", got)
	}
}

func TestGatewayLogsNoHeaderOrBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "server-body-text")
	}))
	t.Cleanup(srv.Close)
	gw, log := startGateway(t, gatewayConfig{Strict: true, Connections: []connection{
		{Name: "mcp", URL: srv.URL, Credential: "credential-value"},
		{Name: "refused", URL: "http://elsewhere.example/", Header: "X-Key", Credential: "refused-credential"},
	}}, hostOf(srv))
	for _, path := range []string{"/mcp/x", "/refused/x", "/unknown/x", "/mcp/../x"} {
		req, _ := http.NewRequest(http.MethodPost, gw+path, strings.NewReader("client-body-text"))
		req.Header.Set("Authorization", "Bearer client-token")
		req.Header.Set("Mcp-Session-Id", "session-value")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if len(gatewayRefusals(t, log.String())) != 3 {
		t.Errorf("want three refusals in %s", log)
	}
	for _, secret := range []string{"credential-value", "refused-credential", "client-token", "session-value", "client-body-text", "server-body-text", "X-Key"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("log holds %q: %s", secret, log)
		}
	}
}

// The configuration, credentials included, comes from the environment,
// which the proxy then clears; the arguments take only host:port entries.
func TestGatewayConfigComesFromTheEnvironmentOnly(t *testing.T) {
	t.Setenv("PROXY_GATEWAY", "")
	if g, err := gatewayFromEnv(nil, newLogger(io.Discard)); g != nil || err != nil {
		t.Fatalf("unset = %v, %v; want no gateway", g, err)
	}
	t.Setenv("PROXY_GATEWAY", `{"connections":[{"name":"mcp","url":"https://mcp.example/mcp","credential":"secret"}]}`)
	g, err := gatewayFromEnv(nil, newLogger(io.Discard))
	if err != nil || g == nil || g.routes["mcp"] == nil {
		t.Fatalf("gateway = %v, %v", g, err)
	}
	if v, ok := os.LookupEnv("PROXY_GATEWAY"); ok {
		t.Errorf("PROXY_GATEWAY still set: %q", v)
	}
	if _, err := parseAllow([]string{`{"connections":[]}`}); err == nil {
		t.Error("a configuration was accepted as an argument")
	}
}

func TestGatewayRefusesABadConfiguration(t *testing.T) {
	for name, config := range map[string]string{
		"not json":      `credential-secret`,
		"bad name":      `{"connections":[{"name":"Has Space","url":"https://a.example","credential":"credential-secret"}]}`,
		"long name":     `{"connections":[{"name":"` + strings.Repeat("a", 41) + `","url":"https://a.example"}]}`,
		"twice":         `{"connections":[{"name":"a","url":"https://a.example"},{"name":"a","url":"https://b.example"}]}`,
		"twice refused": `{"strict":true,"connections":[{"name":"a","url":"https://a.example"},{"name":"a","url":"https://b.example"}]}`,
		"user info":     `{"connections":[{"name":"a","url":"https://user:credential-secret@a.example","credential":"credential-secret"}]}`,
		"scheme":        `{"connections":[{"name":"a","url":"ftp://a.example"}]}`,
		"no host":       `{"connections":[{"name":"a","url":"https:///mcp"}]}`,
		"relative":      `{"connections":[{"name":"a","url":"/mcp"}]}`,
		"bad port":      `{"connections":[{"name":"a","url":"https://a.example:0/"}]}`,
		"bad header":    `{"connections":[{"name":"a","url":"https://a.example","header":"X Key: v"}]}`,
	} {
		_, err := newGateway(config, nil, newLogger(io.Discard))
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "credential-secret") {
			t.Errorf("%s: error holds the credential: %v", name, err)
		}
	}
}
