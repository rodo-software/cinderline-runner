// Command proxy is the egress proxy of an agent run (CSR-63). It sits on the
// run's internal network and on an outside one, and lets the agent reach
// exactly the host:port pairs given as its arguments: CONNECT tunnels for
// HTTPS, never decrypted, forwarded requests for plain HTTP. It resolves
// names itself. Every refusal, up to maxRefusals, is one JSON line on
// standard output with the host, the port, the reason, the time and, when
// the proxy saw it, the first request's method and URL without its query
// (app decision 2026-11-25-blocked-host-urls); headers and bodies are never
// logged.
//
// To see that URL over HTTPS, a refused CONNECT is answered 200 and its TLS
// is ended with a certificate for the host, signed by the turn's
// intermediate of the runner's CA in $PROXY_CA; without one it is refused
// with 403 as before. The runner's own machine is never intercepted.
//
// With PROXY_OPEN=1, the runner's log-only host policy (CLR-341), it also
// lets the agent reach any host on no allowlist but the runner's own
// machine, at public addresses only as for an app approval, and logs each
// such host:port once as "opened".
//
// With $PROXY_GATEWAY it also runs the gateway on its own port, which
// forwards MCP requests to the run's connections and adds their credentials
// (CLR-476): see gatewayConfig. Run as "proxy tokens" in the container of a
// running proxy, it is the way in of that gateway's token channel instead:
// see tokenAddr.
//
// It is built from this one file with the standard library only
// (images/proxy/Dockerfile), so it holds everything it needs.
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// proxyAddr and gatewayAddr are on the run's internal network only: "proxy"
// is this container's alias there (internal/environment), and no name on the
// bridge that is its way out, whose containers must reach neither port
// (CLR-558). Resolved, not read from the interfaces, as the bridge may or may
// not be there yet. A name that does not resolve here ends the proxy.
const (
	proxyAddr   = "proxy:3128"
	gatewayAddr = "proxy:3129"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "tokens" { // no host:port, so never an allowlist
		if err := relayTokens(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "proxy: tokens:", err)
			os.Exit(1)
		}
		return
	}
	allow, err := parseAllow(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		os.Exit(2)
	}
	iss, err := newIssuer(os.Getenv("PROXY_CA"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		os.Exit(2)
	}
	os.Unsetenv("PROXY_CA")
	open := os.Getenv("PROXY_OPEN") == "1"
	log := newLogger(os.Stdout)
	gw, err := gatewayFromEnv(allow, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		os.Exit(2)
	}
	if gw != nil {
		ln, err := net.Listen("unix", tokenAddr)
		if err != nil {
			fmt.Fprintln(os.Stderr, "proxy: tokens:", err)
			os.Exit(1)
		}
		go gw.takeTokens(ln)
		go func() {
			srv := &http.Server{Addr: gatewayAddr, Handler: gw, ReadHeaderTimeout: 30 * time.Second}
			fmt.Fprintln(os.Stderr, "proxy: gateway:", srv.ListenAndServe())
			os.Exit(1)
		}()
	}
	log.Info("listening", "addr", proxyAddr, "allowed", len(allow), "intercepts", iss != nil, "open", open, "gateway", gw != nil)
	srv := &http.Server{Addr: proxyAddr, Handler: newProxy(allow, open, iss, os.Getenv("PROXY_NAME"), log), ReadHeaderTimeout: 30 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		os.Exit(1)
	}
}

// maxRefusals bounds the refusals logged, the proxy's and the gateway's
// together: the runner reads the whole log into memory after the turn, and
// a retry loop on a blocked host would fill it (CLR-498). They are not
// logged once per host, as the runner counts every refused connection.
const maxRefusals = 10_000

// logger is the log the proxy and its gateway share.
type logger struct {
	*slog.Logger
	refusals atomic.Int64
}

func newLogger(out io.Writer) *logger {
	return &logger{Logger: slog.New(slog.NewJSONHandler(out, nil))}
}

// refused logs one refusal as msg; past maxRefusals only that more follow, once.
func (l *logger) refused(msg string, args ...any) {
	switch n := l.refusals.Add(1); {
	case n <= maxRefusals:
		l.Warn(msg, args...)
	case n == maxRefusals+1:
		l.Warn("more refusals not logged")
	}
}

// parseAllow reads the allowlist: exact host:port entries, the host in
// lower case, no wildcards. A public: prefix marks an app approval: false
// means public addresses only, true means a locally trusted entry.
func parseAllow(entries []string) (map[string]bool, error) {
	set := map[string]bool{}
	for _, e := range entries {
		e, public := strings.CutPrefix(e, "public:")
		host, port, ok := hostPort(e)
		if !ok || strings.ContainsAny(host, "*/@ ") {
			return nil, fmt.Errorf("allowlist entry %q is not host:port", e)
		}
		// Local permission wins regardless of order (decision 2026-11-19-app-host-addresses).
		set[host+":"+port] = set[host+":"+port] || !public
	}
	return set, nil
}

// hostPort splits hp into a lower-case host and a port in 1-65535.
func hostPort(hp string) (host, port string, ok bool) {
	host, port, err := net.SplitHostPort(hp)
	if err != nil || host == "" {
		return "", "", false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", "", false
	}
	return strings.ToLower(host), port, true
}

// dial connects to an allowed target; the tests map host.docker.internal,
// which the runner maps for a local model provider with --add-host.
var dial = (&net.Dialer{Timeout: 30 * time.Second}).DialContext

var errPrivateAddress = errors.New("private network address not allowed")

// Control sees the actual resolved IP before connect, including each
// fallback address, so a DNS change cannot bypass the check.
func checkPublicAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errPrivateAddress
	}
	// A resolved IPv6 link-local address may include an interface zone.
	host, _, _ = strings.Cut(host, "%")
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return errPrivateAddress
	}
	// Unmap so ::ffff:100.64.0.1 meets the IPv4 prefixes below.
	ip = ip.Unmap()
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() ||
		slices.ContainsFunc(specialPrefixes, func(p netip.Prefix) bool { return p.Contains(ip) }) {
		return errPrivateAddress
	}
	return nil
}

// specialPrefixes are non-public ranges the netip methods above miss (CLR-225).
var specialPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, which Tailscale uses
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64, which embeds any IPv4 address
}

var dialPublic = func(ctx context.Context, network, target string, control func(string, string, syscall.RawConn) error) (net.Conn, error) {
	return (&net.Dialer{Timeout: 30 * time.Second, Control: control}).DialContext(ctx, network, target)
}

// dialPublicOnly connects to target at a public address only; a refused
// address is errPrivateAddress.
func dialPublicOnly(ctx context.Context, network, target string) (net.Conn, error) {
	var private atomic.Bool
	c, err := dialPublic(ctx, network, target, func(network, address string, c syscall.RawConn) error {
		err := checkPublicAddress(network, address, c)
		if err != nil {
			private.Store(true)
		}
		return err
	})
	if err != nil && private.Load() {
		// Dial may return another address's error; the refusal is what counts.
		return nil, errPrivateAddress
	}
	return c, err
}

type proxy struct {
	allow   map[string]bool
	open    bool    // log mode: any host but the runner's machine, at public addresses
	issuer  *issuer // nil: refused CONNECTs are not intercepted
	block   string  // the body of a 403
	log     *logger
	forward *httputil.ReverseProxy

	mu     sync.Mutex
	opened map[string]bool // the host:port pairs logged as opened
}

// newProxy serves allow, and with open any public host too (log mode);
// iss, if set, signs the certificates of refused HTTPS hosts; product
// names the egress block in a 403's body.
func newProxy(allow map[string]bool, open bool, iss *issuer, product string, log *logger) http.Handler {
	p := &proxy{
		allow:  allow,
		open:   open,
		opened: map[string]bool{},
		issuer: iss,
		block:  "Blocked by " + cmp.Or(product, "the runner") + "'s egress proxy: this host is not allowed for this run.",
		log:    log,
	}
	// A no-op Rewrite keeps the request's absolute URL as the target.
	// A Transport without Proxy ignores proxy variables.
	p.forward = &httputil.ReverseProxy{
		Rewrite:      func(*httputil.ProxyRequest) {},
		Transport:    &http.Transport{DialContext: p.dial},
		ErrorHandler: p.forwardError,
	}
	return p
}

// allowed says host:port may be dialed, and whether a local entry trusts
// it with private addresses.
func (p *proxy) allowed(host, port string) (trusted, ok bool) {
	trusted, ok = p.allow[host+":"+port]
	return trusted, ok || p.open && !runnersMachine(host)
}

func (p *proxy) dial(ctx context.Context, network, target string) (net.Conn, error) {
	host, port, ok := hostPort(target)
	trusted, allowed := p.allowed(host, port)
	if !ok || !allowed {
		return nil, errors.New("host not allowed")
	}
	if trusted {
		return dial(ctx, network, target)
	}
	c, err := dialPublicOnly(ctx, network, target)
	if _, listed := p.allow[host+":"+port]; err == nil && !listed {
		p.logOpened(host, port)
	}
	return c, err
}

// maxOpened bounds the hosts logged as opened: the runner reports far
// fewer, and an agent that tries endless hosts gets no endless log.
const maxOpened = 1000

// logOpened logs a host on no allowlist that log mode let through, once.
func (p *proxy) logOpened(host, port string) {
	p.mu.Lock()
	first := !p.opened[host+":"+port] && len(p.opened) < maxOpened
	if first {
		p.opened[host+":"+port] = true
	}
	p.mu.Unlock()
	if first {
		p.log.Info("opened", "host", host, "port", port)
	}
}

// The reasons a host is refused, as the runner reports them (app decision
// 2026-11-25-blocked-host-urls). The runner adds strict, which only it knows.
const (
	notAllowed     = "not_allowed"     // on no allowlist
	privateAddress = "private_address" // allowed from Cinderline or by log mode, but resolves to a private address
	runnerMachine  = "runner_machine"  // the runner's own machine, never intercepted
)

// runnersMachine says host is localhost, a loopback address or
// host.docker.internal: the runner's own machine, as the runner's config
// names it.
func runnersMachine(host string) bool {
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || host == "host.docker.internal" || err == nil && ip.Unmap().IsLoopback()
}

// maxLogged bounds a refused host and method in the log, the agent's text of
// up to a megabyte. It is over the runner's own limits on both, so a cut one
// is still left out of its report.
const maxLogged = 300

// refuse logs one refusal; method and url only when the proxy read the
// request.
func (p *proxy) refuse(host, port, reason, method, url string) {
	host, method = host[:min(len(host), maxLogged)], method[:min(len(method), maxLogged)]
	args := []any{"host", host, "port", port, "reason", reason}
	if url != "" {
		args = append(args, "method", method, "url", url)
	}
	p.log.refused("refused", args...)
}

// httpTarget is the host:port of an absolute http:// URL, port 80 when it
// has none.
func httpTarget(u *url.URL) string {
	if u.Port() == "" {
		return net.JoinHostPort(u.Hostname(), "80")
	}
	return u.Host
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "only CONNECT and absolute http:// requests", http.StatusBadRequest)
		return
	}
	target := httpTarget(r.URL)
	host, port, ok := hostPort(target)
	if !ok {
		p.refuse(target, "", notAllowed, "", "")
		http.Error(w, p.block, http.StatusForbidden)
		return
	}
	if _, allowed := p.allowed(host, port); !allowed {
		reason := notAllowed
		if runnersMachine(host) {
			reason = runnerMachine
		}
		p.refuse(host, port, reason, r.Method, requestURL("http", host, port, r.URL))
		http.Error(w, p.block, http.StatusForbidden)
		return
	}
	p.forward.ServeHTTP(w, r)
}

// forwardError answers a forwarded request whose upstream failed.
func (p *proxy) forwardError(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, errPrivateAddress) {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	host, port, _ := hostPort(httpTarget(r.URL))
	p.refuse(host, port, privateAddress, r.Method, requestURL("http", host, port, r.URL))
	http.Error(w, p.block, http.StatusForbidden)
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host, port, ok := hostPort(r.Host)
	if !ok {
		p.refuse(r.Host, "", notAllowed, "", "")
		http.Error(w, p.block, http.StatusForbidden)
		return
	}
	if _, allowed := p.allowed(host, port); !allowed {
		if runnersMachine(host) {
			p.refuse(host, port, runnerMachine, "", "")
			http.Error(w, p.block, http.StatusForbidden)
			return
		}
		p.intercept(w, host, port, notAllowed)
		return
	}
	up, err := p.dial(r.Context(), "tcp", r.Host)
	if errors.Is(err, errPrivateAddress) {
		p.intercept(w, host, port, privateAddress)
		return
	}
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer up.Close()
	c, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer c.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, buf); done <- struct{}{} }() // buf holds what the client sent early
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done // either side closing ends the tunnel; the defers close both
}

// Bounds on an intercepted connection: the TLS handshake and the first
// request's head must arrive within interceptTimeout and maxHead bytes; its
// body is never read.
var interceptTimeout = 5 * time.Second

const (
	maxHead = 64 << 10
	maxURL  = 2000 // the contract's limit on a refused request's URL
)

// intercept answers a refused CONNECT with 200, ends its TLS with a
// certificate for the host, reads the first request, answers it with 403
// and closes, then logs the refusal: with the request's method and URL when
// it came, by host and reason alone when the handshake or the request
// failed, as for a client that pins its certificates or ignores the CA.
// Without an issuer the CONNECT is refused with 403.
func (p *proxy) intercept(w http.ResponseWriter, host, port, reason string) {
	if p.issuer == nil {
		p.refuse(host, port, reason, "", "")
		http.Error(w, p.block, http.StatusForbidden)
		return
	}
	c, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.refuse(host, port, reason, "", "")
		http.Error(w, p.block, http.StatusForbidden)
		return
	}
	defer c.Close()
	var method, u string
	defer func() { p.refuse(host, port, reason, method, u) }()
	if c.SetDeadline(time.Now().Add(interceptTimeout)) != nil {
		return
	}
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	tc := tls.Server(bufferedConn{c, buf.Reader}, &tls.Config{
		// HTTP/2 clients fall back to HTTP/1.1, which is all this reads.
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return p.issuer.certificate(strings.ToLower(cmp.Or(hello.ServerName, host)))
		},
	})
	if tc.Handshake() != nil {
		return
	}
	r, err := http.ReadRequest(bufio.NewReader(io.LimitReader(tc, maxHead)))
	if err != nil {
		return
	}
	method, u = r.Method, requestURL("https", host, port, r.URL)
	body := p.block + "\n"
	_, _ = io.WriteString(tc, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: "+
		strconv.Itoa(len(body))+"\r\nConnection: close\r\n\r\n"+body)
	_ = tc.Close()
}

// bufferedConn reads what the server buffered after the CONNECT first.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// requestURL is a refused request's URL as the runner reports it:
// scheme://host[:port]/path with the refused host and port, never the
// request's own Host, and without query, fragment or user info, cut to
// maxURL bytes. The escaped path is ASCII, so bytes are characters.
func requestURL(scheme, host, port string, u *url.URL) string {
	h := host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if !(scheme == "http" && port == "80" || scheme == "https" && port == "443") {
		h += ":" + port
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	s := scheme + "://" + h + path
	if len(s) > maxURL {
		s = s[:maxURL]
		// Not half an escape.
		if i := strings.LastIndexByte(s[len(s)-2:], '%'); i >= 0 {
			s = s[:len(s)-2+i]
		}
	}
	return s
}

// maxCerts bounds the certificate cache: an agent that tries endless hosts
// gets new certificates, not the proxy's memory.
const maxCerts = 1000

// issuer signs the certificates of refused hosts with the turn's
// intermediate of the runner's CA; the CA's own key never enters the
// proxy. One leaf key serves every host.
type issuer struct {
	ca      *x509.Certificate // the intermediate
	caKey   *ecdsa.PrivateKey
	leafKey *ecdsa.PrivateKey

	mu    sync.Mutex
	certs map[string]*tls.Certificate // by host, for the life of the process
}

// newIssuer reads the intermediate's certificate and PKCS #8 key from
// bundle, PEM; "" is none.
func newIssuer(bundle string) (*issuer, error) {
	if bundle == "" {
		return nil, nil
	}
	var s issuer
	rest := []byte(bundle)
	for block, r := pem.Decode(rest); block != nil; block, r = pem.Decode(r) {
		switch block.Type {
		case "CERTIFICATE":
			c, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("PROXY_CA: %w", err)
			}
			s.ca = c
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("PROXY_CA: %w", err)
			}
			s.caKey, _ = k.(*ecdsa.PrivateKey)
		}
	}
	if s.ca == nil || s.caKey == nil || !s.ca.IsCA || !s.caKey.PublicKey.Equal(s.ca.PublicKey) {
		return nil, errors.New("PROXY_CA holds no matching ECDSA key and CA certificate")
	}
	leaf, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	s.leafKey, s.certs = leaf, map[string]*tls.Certificate{}
	return &s, nil
}

// certificate returns host's certificate, made on first use: valid for the
// host's name or address until the intermediate ends.
func (s *issuer) certificate(host string) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.certs[host]; c != nil {
		return c, nil
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		NotBefore:    time.Now().Add(-time.Hour), // a container's clock a little behind
		NotAfter:     s.ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		tmpl.IPAddresses = []net.IP{ip.AsSlice()}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, s.ca, &s.leafKey.PublicKey, s.caKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, s.ca.Raw}, PrivateKey: s.leafKey}
	if len(s.certs) < maxCerts {
		s.certs[host] = c
	}
	return c, nil
}

// The gateway (CLR-476, decision 2026-12-19-connection-gateway) forwards an
// agent's MCP requests to its run's connections and adds each connection's
// credential, which never enters the agent's container. It listens on
// gatewayAddr beside the proxy, only when $PROXY_GATEWAY configures it.

// gatewayConfig is $PROXY_GATEWAY, JSON. Strict is the runner's strict host
// policy: a connection's host must then be on the runner's own allowlist.
type gatewayConfig struct {
	Strict      bool         `json:"strict"`
	Connections []connection `json:"connections"`
}

// connection is a remote MCP server, reached at /<Name>/... on the gateway.
type connection struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	Header     string `json:"header"`     // "": Authorization, with "Bearer "
	Credential string `json:"credential"` // "": none, no header added
	// SignIn: its access token comes from the token channel at each request
	// and goes in Authorization (decision 2026-12-22-connection-sign-in).
	SignIn bool `json:"sign_in"`
}

// The app's rules for a connection's name and header.
var (
	connectionName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	headerName     = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)
)

// The reasons a request to the gateway is refused, beside notAllowed,
// privateAddress and runnerMachine for a connection's host.
const (
	unknownConnection = "unknown_connection"
	badMethod         = "bad_method" // TRACE or CONNECT
	badPath           = "bad_path"   // a . or .. segment, which would leave the connection's path
	signedOut         = "signed_out" // the runner holds no sign-in for the connection any more
)

type gateway struct {
	routes  map[string]http.Handler
	refused map[string]string // the reason, by name, of a connection refused at start
	asks    chan tokenAsk     // taken by the token channel, while there is one
	log     *logger
}

// gatewayFromEnv reads the gateway's configuration from $PROXY_GATEWAY,
// never from the arguments (decision 2026-11-11-no-tokens-in-shell-arguments),
// and removes it from the process's environment; nil when it is unset.
func gatewayFromEnv(allow map[string]bool, log *logger) (*gateway, error) {
	config := os.Getenv("PROXY_GATEWAY")
	os.Unsetenv("PROXY_GATEWAY")
	if config == "" {
		return nil, nil
	}
	return newGateway(config, allow, log)
}

// newGateway serves the connections of config. allow is the proxy's: a
// connection's host:port that a local entry lists is trusted with private
// addresses; any other is refused under strict, and else reached at public
// addresses only, as an app approval. A connection refused here is logged
// once and not served. An error names no credential.
func newGateway(config string, allow map[string]bool, log *logger) (*gateway, error) {
	var c gatewayConfig
	if json.Unmarshal([]byte(config), &c) != nil {
		return nil, errors.New("PROXY_GATEWAY is not a gateway configuration")
	}
	g := &gateway{routes: map[string]http.Handler{}, refused: map[string]string{}, asks: make(chan tokenAsk), log: log}
	for i, conn := range c.Connections {
		if !connectionName.MatchString(conn.Name) {
			return nil, fmt.Errorf("PROXY_GATEWAY: connection %d has no valid name", i)
		}
		if _, seen := g.routes[conn.Name]; seen || g.refused[conn.Name] != "" {
			return nil, fmt.Errorf("PROXY_GATEWAY: connection %s twice", conn.Name)
		}
		u, err := url.Parse(conn.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.Opaque != "" {
			return nil, fmt.Errorf("PROXY_GATEWAY: connection %s has no valid url", conn.Name)
		}
		if conn.Header != "" && !headerName.MatchString(conn.Header) {
			return nil, fmt.Errorf("PROXY_GATEWAY: connection %s has no valid header", conn.Name)
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		host, port, ok := hostPort(net.JoinHostPort(u.Hostname(), port))
		if !ok {
			return nil, fmt.Errorf("PROXY_GATEWAY: connection %s has no valid url", conn.Name)
		}
		trusted := allow[host+":"+port]
		_, ipErr := netip.ParseAddr(host)
		reason := ""
		switch {
		case trusted:
		case c.Strict:
			reason = notAllowed
		case runnersMachine(host):
			reason = runnerMachine
		case ipErr == nil && checkPublicAddress("tcp", net.JoinHostPort(host, port), nil) != nil:
			// A name is checked as it resolves, at each dial.
			reason = privateAddress
		}
		if reason != "" {
			g.refused[conn.Name] = reason
			g.refuse(conn.Name, reason)
			continue
		}
		route := g.forward(conn, u, host+":"+port, trusted)
		g.routes[conn.Name] = route
		if conn.SignIn {
			g.routes[conn.Name] = g.signedIn(conn.Name, route)
		}
	}
	return g, nil
}

// tokenAddr is where the gateway gets the access tokens of its sign-in
// connections: the runner's daemon runs "proxy tokens" in this container with
// docker exec, which joins its standard input and output to this socket. The
// socket is abstract (Linux): it is no file and no port, and exists in this
// container's network namespace only, which no other container shares, so
// neither an agent nor the egress proxy, which dials TCP, can reach it.
const tokenAddr = "@tokens"

// relayTokens joins in and out to the token channel of the proxy running in
// this container, until either side ends.
func relayTokens(in io.Reader, out io.Writer) error {
	c, err := net.Dial("unix", tokenAddr)
	for range 100 { // the container may have only just started
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
		c, err = net.Dial("unix", tokenAddr)
	}
	if err != nil {
		return err
	}
	defer c.Close()
	done := make(chan error, 2)
	go func() { _, err := io.Copy(c, in); done <- err }()
	go func() { _, err := io.Copy(out, c); done <- err }()
	return <-done
}

// tokenAsk is one request for a connection's current access token. Refused
// is the last one its server answered 401 to, "" for none, which the daemon
// then renews.
type tokenAsk struct {
	ID         int    `json:"id"`
	Connection string `json:"connection"`
	Refused    string `json:"refused"`

	answer chan tokenAnswer // holds one, so an asker that left blocks nobody
}

// tokenAnswer is the daemon's answer to the tokenAsk ID. Without a token the
// sign-in is over (SignedOut), or the token could not be had this time.
type tokenAnswer struct {
	ID        int    `json:"id"`
	Token     string `json:"token"`
	SignedOut bool   `json:"signed_out"`
}

// takeTokens runs the token channel with whoever connects to ln, one at a
// time: the daemon connects again when its docker exec ended.
func (g *gateway) takeTokens(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			fmt.Fprintln(os.Stderr, "proxy: tokens:", err)
			return
		}
		g.askOver(c)
	}
}

// askOver sends each ask over c and hands on its answer, both as JSON lines,
// until c ends. Answers may come in any order: a slow renewal of one
// connection holds up no other.
func (g *gateway) askOver(c io.ReadWriteCloser) {
	answers, done := make(chan tokenAnswer), make(chan struct{})
	waiting := map[int]chan tokenAnswer{}
	defer func() {
		close(done)
		c.Close()
		for _, w := range waiting {
			w <- tokenAnswer{}
		}
	}()
	go func() {
		defer close(answers)
		for lines := bufio.NewScanner(c); lines.Scan(); {
			var a tokenAnswer
			if json.Unmarshal(lines.Bytes(), &a) != nil {
				return
			}
			select {
			case answers <- a:
			case <-done:
				return
			}
		}
	}()
	out := json.NewEncoder(c)
	for id := 1; ; id++ {
		select {
		case a := <-g.asks:
			a.ID, waiting[id] = id, a.answer
			if out.Encode(a) != nil {
				return
			}
		case a, ok := <-answers:
			if !ok {
				return
			}
			if w := waiting[a.ID]; w != nil {
				delete(waiting, a.ID)
				w <- a
			}
		}
	}
}

// askTimeout is longer than a renewal in the daemon takes.
const askTimeout = 30 * time.Second

// token asks the daemon for connection's current access token.
func (g *gateway) token(ctx context.Context, connection, refused string) tokenAnswer {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	a := tokenAsk{Connection: connection, Refused: refused, answer: make(chan tokenAnswer, 1)}
	select {
	case g.asks <- a:
	case <-ctx.Done():
		return tokenAnswer{}
	}
	select {
	case t := <-a.answer:
		return t
	case <-ctx.Done():
		return tokenAnswer{}
	}
}

// accessToken is the key of a request's access token in its context.
type accessToken struct{}

// signedIn serves a sign-in connection through route with the access token
// the daemon gives for each request. The gateway keeps none, so a renewal, a
// new sign-in or a delete counts at once. A 401 goes back as it is, and the
// daemon hears at once which token was refused: no request is sent twice.
// shortcut: a keychain read in the daemon per request; keep the token here
// until shortly before its end if agents come to make many.
func (g *gateway) signedIn(name string, route *httputil.ReverseProxy) http.Handler {
	var refused atomic.Value // the last refused token, sent with each ask, as the next one may overtake the one below
	refused.Store("")
	route.ModifyResponse = func(resp *http.Response) error {
		if t, _ := resp.Request.Context().Value(accessToken{}).(string); resp.StatusCode == http.StatusUnauthorized {
			refused.Store(t)
			go g.token(context.Background(), name, t)
		}
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := g.token(r.Context(), name, refused.Load().(string))
		switch {
		case t.SignedOut:
			g.refuse(name, signedOut)
			// Not 401: a client would start a sign-in of its own.
			http.Error(w, "this connection is signed out: an admin has to sign in again", http.StatusForbidden)
		case t.Token == "":
			http.Error(w, "this connection's access token could not be had; try again later", http.StatusBadGateway)
		default:
			route.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessToken{}, t.Token)))
		}
	})
}

// refuse logs one refusal: the connection's name and the reason, never a
// header or a body.
func (g *gateway) refuse(name, reason string) {
	g.log.refused("connection refused", "connection", name, "reason", reason)
}

// forward is conn's reverse proxy: to target, at address, and nothing else, with the
// credential's header set and the client's own dropped, streaming both ways
// and following no redirect (a Transport never does; only a Client would).
func (g *gateway) forward(conn connection, target *url.URL, address string, trusted bool) *httputil.ReverseProxy {
	header, value := conn.Header, conn.Credential
	if header == "" {
		header, value = "Authorization", "Bearer "+conn.Credential
	}
	base := strings.TrimSuffix(target.EscapedPath(), "/")
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			_, rest, _ := strings.Cut(strings.TrimPrefix(pr.In.URL.EscapedPath(), "/"), "/")
			path := target.EscapedPath() // "/<name>" is the connection's own path, exactly
			if rest != "" || strings.HasSuffix(pr.In.URL.EscapedPath(), "/") {
				path = base + "/" + rest
			}
			out := pr.Out.URL
			out.Scheme, out.Host, out.Opaque, out.User = target.Scheme, target.Host, "", nil
			out.Path, _ = url.PathUnescape(path)
			out.RawPath = path
			if target.RawQuery != "" && out.RawQuery != "" {
				out.RawQuery = target.RawQuery + "&" + out.RawQuery
			} else {
				out.RawQuery = target.RawQuery + out.RawQuery
			}
			pr.Out.Host = ""
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del(header)
			if conn.Credential != "" {
				pr.Out.Header.Set(header, value)
			}
			if t, ok := pr.In.Context().Value(accessToken{}).(string); ok {
				pr.Out.Header.Set("Authorization", "Bearer "+t)
			}
		},
		FlushInterval: -1, // MCP's server-sent events arrive as they are sent
		Transport: &http.Transport{
			// No Proxy: the gateway is the way out. A Rewrite that went
			// elsewhere would still reach nothing but the connection's address.
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if h, p, ok := hostPort(addr); !ok || h+":"+p != address {
					return nil, errors.New("not the connection's address")
				}
				if trusted {
					return dial(ctx, network, addr)
				}
				return dialPublicOnly(ctx, network, addr)
			},
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errPrivateAddress) {
				g.refuse(conn.Name, privateAddress)
				http.Error(w, "this connection's host is not allowed for this run", http.StatusForbidden)
				return
			}
			http.Error(w, "connection unreachable", http.StatusBadGateway)
		},
	}
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	name, _ = url.PathUnescape(name)
	if h := g.routes[name]; h != nil {
		// A server may answer TRACE with the request as it got it, the
		// credential included (CLR-495).
		if r.Method == http.MethodTrace || r.Method == http.MethodConnect {
			g.refuse(name, badMethod)
			http.Error(w, "this method is not allowed", http.StatusMethodNotAllowed)
			return
		}
		if slices.ContainsFunc(strings.Split(r.URL.Path, "/"), func(s string) bool { return s == "." || s == ".." }) {
			g.refuse(name, badPath)
			http.Error(w, "the path may not leave the connection's", http.StatusBadRequest)
			return
		}
		h.ServeHTTP(w, r)
		return
	}
	if g.refused[name] != "" { // logged at start
		http.Error(w, "this connection's host is not allowed for this run", http.StatusForbidden)
		return
	}
	if len(name) > 40 { // the agent's text: no name is longer
		name = name[:40]
	}
	g.refuse(name, unknownConnection)
	http.Error(w, "no such connection", http.StatusNotFound)
}
