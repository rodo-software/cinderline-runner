package run

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// A workspace that moved to another server is followed only after four
// checks of the new address, which the old server names (decision
// 2026-12-27-follow-moved-workspace).

// moveDomain is the only domain a workspace is followed to. Fixed here on
// purpose: no setting and no server changes it.
const moveDomain = name.Name + ".dev"

// movedTo is a new address: https, a name under moveDomain and nothing more.
var movedTo = regexp.MustCompile(`^https://((?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+` + regexp.QuoteMeta(moveDomain) + `)(?::443)?/?$`)

// moveDNS are the DNS services asked for the new name, over HTTPS in DNS's
// own binary form, the only one all three take.
var moveDNS = []struct{ name, url string }{
	{"Cloudflare", "https://cloudflare-dns.com/dns-query"},
	{"Google", "https://dns.google/dns-query"},
	{"Quad9", "https://dns.quad9.net/dns-query"},
}

// The checks' limits.
const (
	moveDNSTimeout  = 10 * time.Second // one DNS service
	moveDialTimeout = 5 * time.Second  // one address of the new server
	moveTimeout     = 30 * time.Second // all of the connection and the proof
	maxMoveWait     = time.Hour        // between tries, from minStartWait doubling
)

// MoveTransport makes the connection to the new server, to an address the
// DNS services gave. No Proxy: one would look the name up itself. A variable
// so tests reach a local server.
var MoveTransport = &http.Transport{DialContext: (&net.Dialer{}).DialContext, TLSHandshakeTimeout: 10 * time.Second}

var errRedirect = errors.New("it answered with a redirect")

func noRedirect(*http.Request, []*http.Request) error { return errRedirect }

// checkMove does the four checks of to, the address the server at from names
// for the project's workspace, in order, and returns it as config.json keeps
// it. Its error says which check failed and why. c's runner token is sent
// nowhere.
func checkMove(ctx context.Context, c *cinderline.Client, from, to string) (string, error) {
	m := movedTo.FindStringSubmatch(strings.ToLower(to))
	if m == nil || len(m[1]) > 253 {
		return "", fmt.Errorf("check 1, the address, failed: %w", fmt.Errorf("%q is not https:// and a name under %s, and nothing more", to, moveDomain))
	}
	host := m[1]
	addr := "https://" + host
	if addr == from {
		return "", fmt.Errorf("check 1, the address, failed: %w", errors.New("it is the address the project has already"))
	}
	ips, err := sharedAddresses(ctx, host)
	if err != nil {
		return "", fmt.Errorf("check 2, DNS, failed: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, moveTimeout)
	defer cancel()
	t := MoveTransport.Clone()
	defer t.CloseIdleConnections()
	dial := t.DialContext
	t.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var err error
		for _, ip := range ips {
			var conn net.Conn
			dctx, cancel := context.WithTimeout(ctx, moveDialTimeout)
			conn, err = dial(dctx, network, netip.AddrPortFrom(ip, 443).String())
			cancel()
			if err == nil {
				return conn, nil
			}
		}
		return nil, err
	}
	err = c.Prove(ctx, &http.Client{Transport: t, CheckRedirect: noRedirect}, host)
	var u *url.Error
	switch {
	case errors.As(err, &u): // no answer, a wrong certificate or a redirect
		return "", fmt.Errorf("check 3, the connection, failed: %w", u.Err)
	case err != nil:
		return "", fmt.Errorf("check 4, the proof, failed: %w", err)
	}
	return addr, nil
}

// errNoName is a DNS service's answer that the name does not exist.
var errNoName = errors.New("the name does not exist")

// sharedAddresses asks every service of moveDNS for host's addresses and
// returns the public ones that all that answered gave, IPv4 first. It fails
// when fewer than two answer, one says that the name does not exist, or they
// share no address.
func sharedAddresses(ctx context.Context, host string) ([]netip.Addr, error) {
	found := make([][]netip.Addr, len(moveDNS))
	errs := make([]error, len(moveDNS))
	var wg sync.WaitGroup
	for i, s := range moveDNS {
		wg.Go(func() { found[i], errs[i] = lookUp(ctx, s.url, host) })
	}
	wg.Wait()
	var shared []netip.Addr
	var gave, failed []string
	for i, s := range moveDNS {
		switch {
		case errors.Is(errs[i], errNoName):
			return nil, fmt.Errorf("%s says that the name does not exist", s.name)
		case errs[i] != nil:
			failed = append(failed, s.name+": "+errs[i].Error())
			continue
		case len(gave) == 0:
			shared = found[i]
		default:
			shared = slices.DeleteFunc(shared, func(ip netip.Addr) bool { return !slices.Contains(found[i], ip) })
		}
		gave = append(gave, s.name+" "+strings.Trim(fmt.Sprint(found[i]), "[]"))
	}
	if len(gave) < 2 {
		return nil, fmt.Errorf("fewer than two DNS services answered: %s", strings.Join(failed, "; "))
	}
	if len(shared) == 0 {
		return nil, fmt.Errorf("the DNS services that answered share no public address for the name: %s", strings.Join(gave, "; "))
	}
	slices.SortFunc(shared, netip.Addr.Compare)
	return slices.Compact(shared), nil
}

// The DNS record types of an IPv4 and an IPv6 address.
const (
	typeA    = 1
	typeAAAA = 28
)

// lookUp asks the DNS service at service for host's public addresses.
func lookUp(ctx context.Context, service, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, moveDNSTimeout)
	defer cancel()
	var out []netip.Addr
	for _, typ := range []uint16{typeA, typeAAAA} {
		req, err := http.NewRequestWithContext(ctx, "POST", service, bytes.NewReader(dnsQuestion(host, typ)))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("Accept", "application/dns-message")
		resp, err := (&http.Client{CheckRedirect: noRedirect}).Do(req)
		if err != nil {
			var u *url.Error
			if errors.As(err, &u) {
				err = u.Err // without the service's URL, which its name says
			}
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10)) // the most a DNS message holds
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("status %d", resp.StatusCode)
		}
		ips, err := dnsAddresses(body, typ)
		if err != nil {
			return nil, err
		}
		out = append(out, ips...)
	}
	return slices.DeleteFunc(out, func(ip netip.Addr) bool { return !public(ip) }), nil
}

// dnsQuestion is the DNS message (RFC 1035) that asks for host's records of
// type typ. Written out, as golang.org/x/net would be a dependency for this
// and dnsAddresses alone. host has passed movedTo, so its labels fit.
func dnsQuestion(host string, typ uint16) []byte {
	b := []byte{0, 0, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0} // id 0, recursion desired, one question
	for label := range strings.SplitSeq(host, ".") {
		b = append(append(b, byte(len(label))), label...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, typ)
	return binary.BigEndian.AppendUint16(b, 1) // class IN
}

var errDNSAnswer = errors.New("its answer cannot be read")

// dnsAddresses are the addresses of type typ in msg, a DNS answer; errNoName
// when it says that the name does not exist.
func dnsAddresses(msg []byte, typ uint16) ([]netip.Addr, error) {
	if len(msg) < 12 || msg[2]&0x80 == 0 { // the header, of an answer
		return nil, errDNSAnswer
	}
	switch code := msg[3] & 0x0f; code {
	case 0:
	case 3:
		return nil, errNoName
	default:
		return nil, fmt.Errorf("DNS error %d", code)
	}
	questions, answers := binary.BigEndian.Uint16(msg[4:]), binary.BigEndian.Uint16(msg[6:])
	b := msg[12:]
	ok := true
	for range questions {
		if b, ok = skipName(b); !ok || len(b) < 4 {
			return nil, errDNSAnswer
		}
		b = b[4:]
	}
	var out []netip.Addr
	for range answers {
		if b, ok = skipName(b); !ok || len(b) < 10 {
			return nil, errDNSAnswer
		}
		kind, size := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[8:]))
		if b = b[10:]; len(b) < size {
			return nil, errDNSAnswer
		}
		if kind == typ { // a CNAME before it is another type
			ip, ok := netip.AddrFromSlice(b[:size])
			if !ok {
				return nil, errDNSAnswer
			}
			out = append(out, ip.Unmap())
		}
		b = b[size:]
	}
	return out, nil
}

// skipName is b after the name it starts with; ok false: it does not hold one.
func skipName(b []byte) (rest []byte, ok bool) {
	for len(b) > 0 {
		n := int(b[0])
		switch {
		case n == 0:
			return b[1:], true
		case n >= 0xc0 && len(b) >= 2: // a pointer to a name before it ends this one
			return b[2:], true
		case n >= 0x40 || len(b) < 1+n:
			return nil, false
		}
		b = b[1+n:]
	}
	return nil, false
}

// follow handles a poll the server refused because the workspace moved to
// the address to: it does the checks and, when all four are right, has the
// daemon take the new address, which drains this loop. Else it stays, says
// why and tries again later, less often each time. It returns the wait until
// the next poll.
func (l *loop) follow(to string) time.Duration {
	p := l.p
	// A draining loop leaves it to the one after it, which finds the outbox
	// this one's runs still write.
	if l.draining || p.SaveMove == nil {
		return waitFor(maxBackoff)
	}
	next := l.moveAt
	if m := p.Config.Moved; m != nil && next.IsZero() {
		next = m.At.Add(minStartWait) // two servers that name each other are not followed in a tight circle
	}
	if d := next.Sub(now()); d > 0 {
		return waitFor(d)
	}
	from := p.Config.URL
	addr, err := checkMove(l.ctx, l.c, from, to)
	if err == nil {
		if err = p.SaveMove(addr); err != nil {
			err = fmt.Errorf("the new address passed the checks but could not be saved: %w", err)
		}
	}
	if l.ctx.Err() != nil {
		return 0 // stopping
	}
	if err == nil {
		p.setStatus(func(s *localapi.ProjectStatus) { s.StandingBy, s.LastError, s.LastErrorAt = "", "", time.Time{} })
		p.Log.Info("workspace moved: the runner follows it to its new server", "project", p.Config.Key, "from", from, "to", addr)
		return waitFor(maxBackoff)
	}
	l.moveWait = min(max(2*l.moveWait, minStartWait), maxMoveWait)
	l.moveAt = now().Add(l.moveWait)
	p.Log.Warn("workspace moved, but the runner does not follow it yet", "project", p.Config.Key, "from", from, "to", to, "err", err, "retry_in", l.moveWait)
	p.setStatus(func(s *localapi.ProjectStatus) {
		s.Connected, s.StandingBy, s.LastErrorAt = false, "", now()
		s.LastError = firstLine(fmt.Sprintf("the workspace moved to %s, but the runner stays at %s and sends its token nowhere else: %v; it tries again at %s", cmp.Or(to, "no address"), from, err, l.moveAt.Local().Format("15:04")))
	})
	return waitFor(l.moveWait)
}
