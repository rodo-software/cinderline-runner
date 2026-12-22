package run

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// maxGuardedBody is the most of an answer's body a guarded client reads.
const maxGuardedBody = 256 << 10

// Variables only so TestMain can shorten the one and trust httptest's
// certificate with the other.
var (
	guardedTimeout = 10 * time.Second // one request, its body included
	guardedTLS     *tls.Config        // nil: the machine's roots
)

// guardedClient is the HTTP client for everything the daemon itself asks of
// an MCP server or a sign-in server (decision 2026-12-22-connection-sign-in):
// a third party names those addresses, and the daemon runs on a developer's
// machine. It asks https addresses only, at public addresses only, checked at
// each dial as the gateway does, except a host:port of local, the proxy's
// local entries; it follows no redirect. Both refusals are
// refusedAddress. Any error of it may quote what a server sent, so it goes in
// no log line: see asked.
func guardedClient(local []string) *http.Client {
	return &http.Client{
		Timeout: guardedTimeout,
		Transport: guard{local, &http.Transport{
			// No Proxy: behind one the dial check would see only the proxy.
			DialContext:            guardedDial(local),
			TLSClientConfig:        guardedTLS,
			DisableKeepAlives:      true, // a few requests, then none for weeks
			MaxResponseHeaderBytes: 64 << 10,
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return refusedAddress },
	}
}

type guard struct {
	local []string
	next  http.RoundTripper
}

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if mayNotAsk(r.URL, g.local) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, refusedAddress
	}
	resp, err := g.next.RoundTrip(r)
	if err == nil {
		resp.Body = http.MaxBytesReader(nil, resp.Body, maxGuardedBody)
	}
	return resp, err
}

// mayNotAsk says u is not https without user info, or names the
// runner's own machine or a private address that local does not list. What a
// name resolves to is checked at the dial.
func mayNotAsk(u *url.URL, local []string) bool {
	return u.Scheme != "https" || u.Hostname() == "" || u.User != nil || gatewayRefuses(environment.HostPort(u.String()), local, false)
}

// guardedDial connects as the proxy's dialPublicOnly: Control sees the
// resolved address before each connect, so no DNS answer gets around it.
func guardedDial(local []string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if slices.Contains(local, strings.ToLower(addr)) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		var refused atomic.Bool
		d := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !public(ap.Addr().Unmap().WithZone("")) {
				refused.Store(true)
				return refusedAddress
			}
			return nil
		}}
		c, err := d.DialContext(ctx, network, addr)
		if err != nil && refused.Load() {
			// Dial may return another address's error; the refusal is what counts.
			return nil, refusedAddress
		}
		return c, err
	}
}
