package main

// CLR-341: in log mode the proxy lets the agent reach any public host,
// logging each one on no allowlist once, and still refuses the runner's own
// machine and private addresses.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// opened parses the proxy's log into the host:port of its "opened" lines.
func opened(t *testing.T, log string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "opened" {
			out = append(out, m["host"].(string)+":"+m["port"].(string))
		}
	}
	return out
}

// An unlisted public host is reached over CONNECT and plain http, through
// the public-only dial, and logged once by host:port; a listed one is not
// logged.
func TestLogModeOpensAnyPublicHostAndLogsItOnce(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "outside") }))
	t.Cleanup(backend.Close)
	saved := dialPublic
	t.Cleanup(func() { dialPublic = saved })
	dialPublic = func(ctx context.Context, network, _ string, control func(string, string, syscall.RawConn) error) (net.Conn, error) {
		if control == nil {
			t.Error("dialed without the public-address check")
		}
		return (&net.Dialer{}).DialContext(ctx, network, backend.Listener.Addr().String())
	}
	proxy, log := startOpenProxy(t, "public:listed.example:443")
	for range 2 {
		status, c, _ := connect(t, proxy, "Any.Example:443")
		c.Close()
		if status != http.StatusOK {
			t.Errorf("CONNECT = %d, want 200", status)
		}
	}
	resp, err := viaProxy(proxy).Get("http://other.example/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "outside" {
		t.Errorf("HTTP = %d %q", resp.StatusCode, body)
	}
	status, c, _ := connect(t, proxy, "listed.example:443")
	c.Close()
	if status != http.StatusOK {
		t.Errorf("listed CONNECT = %d, want 200", status)
	}
	if got := opened(t, log.String()); strings.Join(got, " ") != "any.example:443 other.example:80" {
		t.Errorf("opened = %q, want any.example:443 then other.example:80, once each", got)
	}
	if got := refusals(t, log.String()); len(got) != 0 {
		t.Errorf("refusals = %v, want none", got)
	}
}

// The runner's own machine stays refused, by name or loopback address, and
// a name that resolves to a private address too; neither is logged opened.
func TestLogModeStillRefusesTheRunnersMachineAndPrivateAddresses(t *testing.T) {
	resolver := loopbackResolver(t, 192, 168, 1, 1)
	saved := dialPublic
	t.Cleanup(func() { dialPublic = saved })
	dialPublic = func(ctx context.Context, network, target string, control func(string, string, syscall.RawConn) error) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second, Resolver: resolver, Control: control}).DialContext(ctx, network, target)
	}
	port := strconv.Itoa(echoServer(t))
	proxy, log := startOpenProxy(t)
	for _, target := range []string{"localhost:" + port, "127.0.0.1:" + port, "host.docker.internal:" + port, "internal.example:80"} {
		if status, _, _ := connect(t, proxy, target); status != http.StatusForbidden {
			t.Errorf("CONNECT %s = %d, want 403", target, status)
		}
	}
	resp, err := viaProxy(proxy).Get("http://127.0.0.1:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("HTTP to loopback = %d, want 403", resp.StatusCode)
	}
	var reasons []string
	for _, r := range refusals(t, log.String()) {
		reasons = append(reasons, r["reason"].(string))
	}
	if strings.Join(reasons, " ") != "runner_machine runner_machine runner_machine private_address runner_machine" {
		t.Errorf("reasons = %q", reasons)
	}
	if got := opened(t, log.String()); len(got) != 0 {
		t.Errorf("opened = %q, want none", got)
	}
}
