package loopback

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"testing"
	"time"
)

// Servers of this machine under public names, for the tests of a moved
// workspace (decision 2026-12-27-follow-moved-workspace).

var (
	routesMu sync.Mutex
	routes   = map[string]string{} // by "host:443" or "IP:443": the local server's address
	authKey  = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	auth     = certificate(&x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, authKey)
	https    = Transport()
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// certificate signs c for key's holder with the test authority, or by itself without a parent.
func certificate(c, parent *x509.Certificate, key *ecdsa.PrivateKey) *x509.Certificate {
	c.SerialNumber, c.NotBefore, c.NotAfter = big.NewInt(time.Now().UnixNano()), time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	if parent == nil {
		parent = c
	}
	return must(x509.ParseCertificate(must(x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, authKey))))
}

func served(u *url.URL) bool {
	routesMu.Lock()
	defer routesMu.Unlock()
	return u.Scheme == "https" && u.Port() == "" && routes[u.Host+":443"] != ""
}

// Route sends connections to addr, "host:443" or "IP:443", to srv until t ends.
func Route(t testing.TB, addr string, srv *httptest.Server) {
	routesMu.Lock()
	defer routesMu.Unlock()
	routes[addr] = srv.Listener.Addr().String()
	t.Cleanup(func() {
		routesMu.Lock()
		defer routesMu.Unlock()
		delete(routes, addr)
	})
}

// Transport reaches only what Route names, and trusts the certificates of Serve.
func Transport() *http.Transport {
	roots := x509.NewCertPool()
	roots.AddCert(auth)
	return &http.Transport{
		DisableKeepAlives: true, // a later test's server has another port
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			routesMu.Lock()
			to := routes[addr]
			routesMu.Unlock()
			if to == "" {
				return nil, fmt.Errorf("dial %s: connection refused", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, to)
		},
	}
}

// Serve serves h over HTTPS with a certificate for host. Nothing reaches it
// until Route says how.
func Serve(t testing.TB, host string, h http.Handler) *httptest.Server {
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	c := certificate(&x509.Certificate{DNSNames: []string{host}}, auth, key)
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{c.Raw}, PrivateKey: key}}}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// DNS serves the DNS service at host, over HTTPS: it answers every question
// with code, DNS's response code, and those of ips that are of the type asked
// for, after a CNAME, as for a name that is an alias.
func DNS(t testing.TB, host string, code byte, ips ...string) {
	Route(t, host+":443", Serve(t, host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, _ := io.ReadAll(r.Body)
		if len(q) < 17 || r.Header.Get("Content-Type") != "application/dns-message" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		size := map[uint16]int{1: 4, 28: 16}[binary.BigEndian.Uint16(q[len(q)-4:])]
		record := func(b []byte, typ byte, data []byte) []byte {
			return append(append(b, 0xc0, 12, 0, typ, 0, 1, 0, 0, 0, 60, 0, byte(len(data))), data...)
		}
		b, n := record(append([]byte{0, 0, 0x81, 0x80 | code, 0, 1, 0, 0, 0, 0, 0, 0}, q[12:]...), 5, []byte{1, 'x', 0xc0, 12}), 1
		for _, s := range ips {
			if ip := netip.MustParseAddr(s).AsSlice(); len(ip) == size {
				b, n = record(b, map[int]byte{4: 1, 16: 28}[size], ip), n+1
			}
		}
		b[7] = byte(n)
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(b)
	})))
}
