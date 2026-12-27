package run

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/loopback"
)

const (
	moveSecret = "k3yT0pS3cr3tValueOfTheRunner"
	moveNew    = "https://new.cinderline.dev"
	moveIP     = "203.0.113.7"
)

// recorder keeps every request a server gets, whole.
type recorder struct {
	mu  sync.Mutex
	got []string
}

func (r *recorder) wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		b, _ := httputil.DumpRequest(q, true)
		r.mu.Lock()
		r.got = append(r.got, string(b))
		r.mu.Unlock()
		h(w, q)
	}
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// clean fails the test when a request held the token or a part of its secret.
func (r *recorder) clean(t *testing.T) {
	t.Helper()
	for _, q := range r.all() {
		for i := range len(moveSecret) - 6 {
			if strings.Contains(q, moveSecret[i:i+7]) {
				t.Errorf("a server got a part of the token's secret:\n%s", q)
				break
			}
		}
		if strings.Contains(q, "Authorization") {
			t.Errorf("a server got an Authorization header:\n%s", q)
		}
	}
}

// proves answers /proof as the server of host that has the token with secret.
func proves(secret, host string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var q cinderline.ProofRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || r.Method+r.URL.Path != "POST/api/runner/v2/proof" || q.TokenID != 42 || len(q.Nonce) != 64 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		key := sha256.Sum256([]byte(secret))
		mac := hmac.New(sha256.New, []byte(hex.EncodeToString(key[:])))
		mac.Write([]byte(q.Nonce + "\n" + host))
		_ = json.NewEncoder(w).Encode(cinderline.ProofResponse{Proof: hex.EncodeToString(mac.Sum(nil))})
	}
}

// threeDNS makes the three DNS services answer with ips.
func threeDNS(t *testing.T, ips ...string) {
	for _, s := range []string{"cloudflare-dns.com", "dns.google", "dns.quad9.net"} {
		loopback.DNS(t, s, 0, ips...)
	}
}

func dnsDown(t *testing.T, service string) {
	loopback.Route(t, service+":443", loopback.Serve(t, service, http.NotFoundHandler()))
}

// Each of the four checks stops the move by itself, says so, and no server
// gets a part of the token; right ones give the address.
func TestTheFourChecksOfAMovedWorkspace(t *testing.T) {
	right := proves(moveSecret, "new.cinderline.dev")
	for _, c := range []struct {
		name, to string
		dns      func(t *testing.T)
		handler  http.HandlerFunc // the new server's; nil: right
		cert     string           // the name its certificate is for; "": the new one
		gone     bool             // nothing answers at the new address
		want     string           // the error's; "": the move is right
		quiet    bool             // the new server got no request
	}{
		{name: "all right", to: moveNew},
		{name: "written another way", to: "https://NEW.cinderline.dev:443/"},
		{name: "http", to: "http://new.cinderline.dev", want: "check 1, the address, failed", quiet: true},
		{name: "another domain", to: "https://new.example.com", want: "check 1", quiet: true},
		{name: "a domain that starts with ours", to: "https://cinderline.dev.example.com", want: "check 1", quiet: true},
		{name: "a domain that ends with ours", to: "https://evilcinderline.dev", want: "check 1", quiet: true},
		{name: "the domain itself", to: "https://cinderline.dev", want: "check 1", quiet: true},
		{name: "another port", to: moveNew + ":8443", want: "check 1", quiet: true},
		{name: "a user name", to: "https://x@new.cinderline.dev", want: "check 1", quiet: true},
		{name: "a name as user", to: "https://new.cinderline.dev@evil.example", want: "check 1", quiet: true},
		{name: "a path", to: moveNew + "/x", want: "check 1", quiet: true},
		{name: "a query", to: moveNew + "?x", want: "check 1", quiet: true},
		{name: "a second line", to: moveNew + "\n", want: "check 1", quiet: true},
		{name: "none", to: "", want: "check 1", quiet: true},
		{name: "the same address", to: "https://old.cinderline.dev", want: "already", quiet: true},

		{name: "two services that agree on one address", to: moveNew, dns: func(t *testing.T) {
			dnsDown(t, "cloudflare-dns.com")
			loopback.DNS(t, "dns.google", 0, moveIP, "203.0.113.9")
			loopback.DNS(t, "dns.quad9.net", 0, "203.0.113.8", moveIP, "2001:db8::1")
		}},
		{name: "one service", to: moveNew, dns: func(t *testing.T) {
			dnsDown(t, "cloudflare-dns.com")
			dnsDown(t, "dns.quad9.net")
			loopback.DNS(t, "dns.google", 0, moveIP)
		}, want: "check 2, DNS, failed: fewer than two", quiet: true},
		{name: "services with an error", to: moveNew, dns: func(t *testing.T) {
			loopback.DNS(t, "cloudflare-dns.com", 2)
			loopback.DNS(t, "dns.quad9.net", 2)
			loopback.DNS(t, "dns.google", 0, moveIP)
		}, want: "Cloudflare: DNS error 2", quiet: true},
		{name: "a service that contradicts", to: moveNew, dns: func(t *testing.T) {
			loopback.DNS(t, "cloudflare-dns.com", 0, moveIP)
			loopback.DNS(t, "dns.google", 0, moveIP)
			loopback.DNS(t, "dns.quad9.net", 0, "203.0.113.66")
		}, want: "check 2, DNS, failed: the DNS services that answered share no", quiet: true},
		{name: "a service without an address", to: moveNew, dns: func(t *testing.T) {
			loopback.DNS(t, "cloudflare-dns.com", 0, moveIP)
			loopback.DNS(t, "dns.google", 0, moveIP)
			loopback.DNS(t, "dns.quad9.net", 0)
		}, want: "share no", quiet: true},
		{name: "a service that knows no such name", to: moveNew, dns: func(t *testing.T) {
			loopback.DNS(t, "cloudflare-dns.com", 0, moveIP)
			loopback.DNS(t, "dns.google", 0, moveIP)
			loopback.DNS(t, "dns.quad9.net", 3)
		}, want: "Quad9 says that the name does not exist", quiet: true},
		{name: "private addresses", to: moveNew, dns: func(t *testing.T) { threeDNS(t, "10.0.0.7", "127.0.0.1", "fd00::1") }, want: "share no public", quiet: true},

		{name: "nothing there", to: moveNew, gone: true, want: "check 3, the connection, failed", quiet: true},
		{name: "a certificate for another name", to: moveNew, cert: "other.cinderline.dev", want: "check 3, the connection, failed: tls", quiet: true},
		{name: "a redirect", to: moveNew, handler: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.cinderline.dev/api/runner/v2/proof", http.StatusTemporaryRedirect)
		}, want: "check 3, the connection, failed: it answered with a redirect"},

		{name: "a server without the token", to: moveNew, handler: proves("another", "new.cinderline.dev"), want: "check 4, the proof, failed"},
		{name: "another host's proof", to: moveNew, handler: proves(moveSecret, "other.cinderline.dev"), want: "check 4, the proof, failed"},
		{name: "a server that does not know the request", to: moveNew, handler: http.NotFound, want: "check 4, the proof, failed: the server gave no proof (status 404)"},
		{name: "no JSON", to: moveNew, handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }, want: "check 4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.dns == nil {
				c.dns = func(t *testing.T) { threeDNS(t, moveIP) }
			}
			c.dns(t)
			if c.handler == nil {
				c.handler = right
			}
			if c.cert == "" {
				c.cert = "new.cinderline.dev"
			}
			var there, wrong recorder
			if !c.gone {
				loopback.Route(t, moveIP+":443", loopback.Serve(t, c.cert, there.wrap(c.handler)))
			}
			// What the machine's own DNS says, and where a redirect leads.
			loopback.Route(t, "new.cinderline.dev:443", loopback.Serve(t, "new.cinderline.dev", wrong.wrap(right)))
			loopback.Route(t, "elsewhere.cinderline.dev:443", loopback.Serve(t, "elsewhere.cinderline.dev", wrong.wrap(right)))

			c2 := cinderline.New("https://old.cinderline.dev", "42|"+moveSecret, "1.2.3")
			c2.Log, c2.Instance = discard(), "instance"
			got, err := checkMove(context.Background(), c2, "https://old.cinderline.dev", c.to)
			if c.want == "" && (err != nil || got != moveNew) {
				t.Errorf("%q, %v; want %s", got, err, moveNew)
			}
			if c.want != "" && (err == nil || got != "" || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%q, %v; want an error with %q", got, err, c.want)
			}
			if n := len(there.all()); c.quiet && n > 0 || !c.quiet && n != 1 {
				t.Errorf("the new server got %d requests", n)
			}
			if w := wrong.all(); len(w) > 0 {
				t.Errorf("a request went where no DNS service pointed: %q", w)
			}
			there.clean(t)
		})
	}
}

// An answer cut anywhere, or of random bytes, is an error, never a panic.
func TestDNSAnswerCutShort(t *testing.T) {
	msg := append([]byte{0, 0, 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0}, dnsQuestion("new.cinderline.dev", typeA)[12:]...)
	msg = append(msg, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 203, 0, 113, 7)
	if ips, err := dnsAddresses(msg, typeA); err != nil || len(ips) != 1 || ips[0].String() != moveIP {
		t.Fatalf("%v, %v", ips, err)
	}
	for n := range msg {
		if _, err := dnsAddresses(msg[:n], typeA); err == nil {
			t.Errorf("%d of %d bytes: no error", n, len(msg))
		}
	}
	for i := 12; i < len(msg); i++ {
		for _, v := range []byte{0, 0x40, 0xbf, 0xc0, 0xff} {
			b := slices.Clone(msg)
			b[i] = v
			_, _ = dnsAddresses(b, typeA)
		}
	}
}

const movedBody = `{"message":"moved","code":"workspace_moved","moved_to":"` + moveNew + `"}`

// A failed check leaves the project where it is, shows why, and is tried
// again after a minute, doubling to an hour, however often the loop polls;
// once the checks are right the address is saved, once.
func TestAMoveIsTriedAgainLessOften(t *testing.T) {
	f := newFixture(t)
	c := cinderline.New(cfg.URL, "42|"+moveSecret, "1.2.3")
	c.Log = discard()
	var saved []string
	f.p.SaveMove = func(to string) error { saved = append(saved, to); return nil }
	l := &loop{p: f.p, c: c, ctx: context.Background()}
	threeDNS(t, moveIP) // and nothing answers there: a failure of the network
	for _, wait := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		wait *= time.Minute
		l.follow(moveNew)
		at := l.moveAt
		if got := at.Sub(now()); got != wait {
			t.Fatalf("next try after %v, want %v", got, wait)
		}
		l.follow(moveNew) // a poll that came sooner
		if l.moveAt != at {
			t.Fatal("tried again too soon")
		}
		if s := f.p.Status(); s.Connected || !strings.Contains(s.LastError, "check 3, the connection, failed") || !strings.Contains(s.LastError, moveNew) || !strings.Contains(s.LastError, cfg.URL) {
			t.Fatalf("status %+v", s)
		}
		defaultClock.add(wait)
	}
	if saved != nil {
		t.Fatalf("saved %v without the checks", saved)
	}
	loopback.Route(t, moveIP+":443", loopback.Serve(t, "new.cinderline.dev", proves(moveSecret, "new.cinderline.dev")))
	f.p.SaveMove = func(to string) error { saved = append(saved, to); return errors.New("disk full") }
	l.follow(moveNew)
	if s := f.p.Status(); !strings.Contains(s.LastError, "could not be saved: disk full") {
		t.Errorf("status %+v", s)
	}
	defaultClock.add(time.Hour)
	f.p.SaveMove = func(to string) error { saved = append(saved, to); return nil }
	l.follow(moveNew)
	if !slices.Equal(saved, []string{moveNew, moveNew}) || f.p.Status().LastError != "" {
		t.Errorf("saved %v, status %+v", saved, f.p.Status())
	}
}

// Two servers that name each other are not followed in a tight circle, and a
// loop that drains leaves the move to the next one.
func TestAMoveIsNotFollowedAtOnceAgain(t *testing.T) {
	f := newFixture(t)
	f.p.SaveMove = func(string) error { t.Error("followed"); return nil }
	l := &loop{p: f.p, ctx: context.Background(), draining: true}
	l.follow(moveNew)
	l.draining = false
	f.p.Config.Moved = &config.Move{At: now()}
	l.follow(moveNew)
}

// A run that is busy while its workspace moves loses nothing: the server
// says come back later or moved, so its work is pushed, its session kept and
// its report queued. At the new address the runner finds all three: the
// report goes there and the next run continues the session in the clone.
func TestABusyRunGoesOnAtTheNewServer(t *testing.T) {
	for name, refusal := range map[string]reply{"still moving": {503, `{"message":"being moved"}`}, "moved": {401, movedBody}} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			dir := t.TempDir()
			f.ws.Prepares[0].Dir, f.ws.Prepares[1].Dir = dir, dir
			f.cl.Runs = []client.RunReply{ok("s1", "Half done."), ok("s1", "Done.")}
			before := &fakeApp{onNext: func(n int, ref string, r cinderline.NextRequest) reply {
				if n == 0 {
					return stepsOf(runNew)(n, ref, r)
				}
				return refusal
			}}
			c := before.client(t)
			c.Outbox = OutboxFile(f.p.State, f.p.Config)
			if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
				t.Fatal(started, err)
			}
			if !slices.Contains(methods(f.ws), "Push") {
				t.Error("the work was not pushed")
			}

			from := f.p.Config
			f.p.Config.StoredURL, f.p.Config.URL = from.URL, moveNew
			if OutboxFile(f.p.State, f.p.Config) != c.Outbox || PausedDir(f.p.State, f.p.Config) != PausedDir(f.p.State, from) {
				t.Fatal("the outbox or the notes are elsewhere after the move")
			}
			after := &fakeApp{onNext: stepsOf(`{"kind":"done","session":"kept"}`, strings.Replace(runNew, `"new"`, `"resume"`, 1))}
			c = after.client(t)
			c.Outbox = OutboxFile(f.p.State, f.p.Config)
			c.Replay(context.Background())
			if l := after.lasts(); len(l) != 1 || l[0].Outcome != "finished" || deref(l[0].Report) != "Half done." {
				t.Fatalf("the new server got %+v", l)
			}
			if started, err := f.p.run(context.Background(), c, proj, soloJob(), 0); !started || err != nil {
				t.Fatal(started, err)
			}
			if ts := turns(f.cl); len(ts) != 2 || ts[1].SessionID != "s1" || ts[1].Dir != dir {
				t.Errorf("turns %+v; want the second to resume s1 in %s", ts, dir)
			}
		})
	}
}
