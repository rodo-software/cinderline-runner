package run

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

const oldAccess, oldRenewal, newAccess, newRenewal = "old-access-0123456789", "old-renewal-0123456789", "new-access-0123456789", "new-renewal-0123456789"

// renewing is a project that holds a sign-in at the fake f for the
// connection crm.
type renewing struct {
	*fixture
	f   *fakeSignIn
	crm config.Connection
	log *bytes.Buffer // not redacted; read once no renewal is in flight
}

func newRenewing(t *testing.T, change func(v *secrets.SignIn)) *renewing {
	r := &renewing{fixture: newFixture(t), f: newFakeSignIn(t), log: &bytes.Buffer{}}
	r.p.ProxyHosts = r.f.local()
	r.p.Log = slog.New(slog.NewTextHandler(r.log, nil))
	r.crm = config.Connection{Name: "crm", URL: r.f.mcp.URL + "/mcp", SignIn: true}
	r.hold(t, r.crm, change)
	t.Cleanup(r.p.renewing.Wait)
	return r
}

// hold stores a sign-in for c whose token ends within the margin, but for change.
func (r *renewing) hold(t *testing.T, c config.Connection, change func(v *secrets.SignIn)) {
	t.Helper()
	v := secrets.SignIn{AccessToken: oldAccess, RenewalToken: oldRenewal, Ends: now().Add(renewMargin).UTC(), Issuer: "https://moved.example", TokenURL: r.f.auth.URL + "/token", ClientID: "client-1"}
	if change != nil {
		change(&v)
	}
	if err := r.p.Secrets.SetSignIn(r.p.Config, c, v); err != nil {
		t.Error(err) // also called from a fake server's goroutine
	}
}

func (r *renewing) held(t *testing.T) secrets.SignIn {
	t.Helper()
	v, _, err := r.p.Secrets.SignIn(r.p.Config, r.crm)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal(err)
	}
	return v
}

// wants fails unless accessToken, told of refused, gives token.
func (r *renewing) wants(t *testing.T, refused, token string) {
	t.Helper()
	if got, err := r.p.accessToken(t.Context(), r.crm, refused); got != token || err != nil {
		t.Errorf("accessToken = %q, %v, want %q", got, err, token)
	}
}

// reported is whether the next report says the sign-in is held.
func (r *renewing) reported(t *testing.T) bool {
	t.Helper()
	got := (&loop{p: r.p, connections: []config.Connection{r.crm}}).served()
	if len(got) != 1 || got[0].Name != "crm" || got[0].URL != r.crm.URL || got[0].SignIn {
		t.Fatalf("reported %+v, want crm", got)
	}
	return got[0].Credential
}

// A token that lasts longer than the margin, one without an end, and one
// that cannot be renewed but has not ended are used as they are.
func TestAccessTokenThatLasts(t *testing.T) {
	useFakeClock(t)
	for what, change := range map[string]func(v *secrets.SignIn){
		"past the margin":             func(v *secrets.SignIn) { v.Ends = v.Ends.Add(time.Second) },
		"no end":                      func(v *secrets.SignIn) { v.Ends = time.Time{} },
		"no end, no renewal token":    func(v *secrets.SignIn) { v.Ends, v.RenewalToken = time.Time{}, "" },
		"in margin, no renewal token": func(v *secrets.SignIn) { v.RenewalToken = "" },
	} {
		t.Run(what, func(t *testing.T) {
			r := newRenewing(t, change)
			r.wants(t, "", oldAccess)
			r.wants(t, "a-token-before-this-one", oldAccess)
			if asked, _ := r.f.requests(); asked != nil || !r.reported(t) {
				t.Errorf("asked %q, reported held: %v; want no request, and held", asked, r.reported(t))
			}
		})
	}
}

// A renewal goes to the stored token address only, with all the
// specification asks. It is stored before the caller has the token, a new
// renewal token replaces the old one and is sent next, and none keeps it. It
// is one log line, without a token.
func TestRenewal(t *testing.T) {
	clk := useFakeClock(t)
	r := newRenewing(t, func(v *secrets.SignIn) { v.ClientSecret = "client-secret-0123456789" })
	want := r.held(t)
	form := func(renewal string) url.Values {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {renewal}, "client_id": {"client-1"}, "client_secret": {"client-secret-0123456789"}, "resource": {r.crm.URL}}
	}
	step := func(refused, access, renewal string, ends time.Time) {
		t.Helper()
		r.wants(t, refused, access)
		want.AccessToken, want.RenewalToken, want.Ends = access, renewal, ends
		if got := r.held(t); !reflect.DeepEqual(got, want) {
			t.Errorf("holds %+v, want %+v", got, want)
		}
	}
	step("", newAccess, newRenewal, clk.now().Add(time.Hour))
	clk.add(59 * time.Minute)
	r.f.set("POST /token", object{"access_token": "third-access-0123456789", "refresh_token": nil, "expires_in": nil})
	step("", "third-access-0123456789", newRenewal, time.Time{})
	if got, want := r.f.swapped(), []url.Values{form(oldRenewal), form(newRenewal)}; !reflect.DeepEqual(got, want) {
		t.Errorf("token requests %v, want %v", got, want)
	}
	if asked, _ := r.f.requests(); !slices.Equal(asked, []string{"POST /token", "POST /token"}) {
		t.Errorf("asked %q, want the token address only", asked)
	}
	log := r.log.String()
	if strings.Count(log, "\n") != 2 || strings.Count(log, `msg="connection's sign-in renewed" project=`+cfg.Key+" connection=crm\n") != 2 {
		t.Errorf("logged %s, want one line per renewal", log)
	}
	for _, s := range []string{newAccess, newRenewal, "third-access-0123456789"} {
		if redact.String(s) != "[redacted connection sign-in]" {
			t.Errorf("%s is not redacted", s)
		}
	}
}

// Callers at once share one renewal, and its failure too.
func TestRenewalIsShared(t *testing.T) {
	r := newRenewing(t, nil)
	in, out := make(chan struct{}, 1), make(chan struct{})
	r.f.pages["POST /token"] = func(w http.ResponseWriter, _ *http.Request) {
		in <- struct{}{}
		<-out
		_, _ = io.WriteString(w, `{"access_token":"`+newAccess+`","token_type":"Bearer","refresh_token":"`+newRenewal+`","expires_in":3600}`)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { r.wants(t, []string{"", oldAccess}[i%2], newAccess) })
	}
	<-in
	// Deterministic, where the twenty may come late: one in flight is joined.
	if f, _, _ := r.p.renewalOf(t.Context(), config.Connection{Name: "crm", URL: r.crm.URL}, ""); f == nil {
		t.Error("a caller during a renewal does not wait for it")
	}
	close(out)
	wg.Wait()
	if n := len(r.f.swapped()); n != 1 {
		t.Errorf("%d renewals, want one", n)
	}
}

// Two connections renew side by side: each request waits for the other.
func TestRenewalsSideBySide(t *testing.T) {
	r := newRenewing(t, nil)
	wiki := config.Connection{Name: "wiki", URL: r.f.mcp.URL + "/wiki", SignIn: true}
	r.hold(t, wiki, nil)
	var both sync.WaitGroup
	both.Add(2)
	r.f.pages["POST /token"] = func(w http.ResponseWriter, _ *http.Request) {
		both.Done()
		both.Wait()
		_, _ = io.WriteString(w, `{"access_token":"`+newAccess+`","token_type":"Bearer"}`)
	}
	var wg sync.WaitGroup
	for _, c := range []config.Connection{r.crm, wiki} {
		wg.Go(func() {
			if got, err := r.p.accessToken(t.Context(), c, ""); got != newAccess || err != nil {
				t.Errorf("%s: %q, %v", c.Name, got, err)
			}
		})
	}
	wg.Wait()
}

// What ends a sign-in: it is deleted, there is none, and the report says so.
func TestSignInEnds(t *testing.T) {
	refusal := func(status int) func(w http.ResponseWriter, _ *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"no `+oldRenewal+`"}`)
		}
	}
	noRenewal := func(v *secrets.SignIn) { v.RenewalToken = "" }
	for what, c := range map[string]struct {
		change  func(v *secrets.SignIn)
		page    any
		refused string
		asked   int
		silent  bool // the report says so before anyone asks for the token
	}{
		"invalid_grant":                     {page: refusal(400), asked: 1},
		"invalid_grant with a 401":          {page: refusal(401), asked: 1},
		"invalid_grant with a 200":          {page: refusal(200), asked: 1},
		"ended, no renewal token":           {change: func(v *secrets.SignIn) { v.RenewalToken, v.Ends = "", now().UTC() }, silent: true},
		"refused, no renewal token":         {change: noRenewal, refused: oldAccess},
		"refused, no end and renewal token": {change: func(v *secrets.SignIn) { v.RenewalToken, v.Ends = "", time.Time{} }, refused: oldAccess},
	} {
		t.Run(what, func(t *testing.T) {
			useFakeClock(t)
			r := newRenewing(t, c.change)
			r.f.pages["POST /token"] = c.page
			if held := r.reported(t); held == c.silent {
				t.Errorf("reported held before: %v", held)
			}
			for range 2 {
				if got, err := r.p.accessToken(t.Context(), r.crm, c.refused); got != "" || err != environment.ErrSignedOut {
					t.Errorf("accessToken = %q, %v, want %v", got, err, environment.ErrSignedOut)
				}
			}
			if v := r.held(t); v != (secrets.SignIn{}) || r.reported(t) {
				t.Errorf("holds %+v, reported held: %v", v, r.reported(t))
			}
			if n := len(r.f.swapped()); n != c.asked {
				t.Errorf("%d token requests, want %d", n, c.asked)
			}
			if log := r.log.String(); strings.Count(log, "\n") != 1 || redact.String(log) != log {
				t.Errorf("logged %s, want one line without a token", log)
			}
		})
	}
}

// Any other failure ends nothing: the caller has the error, and the next
// call tries again, a forced one too.
func TestRenewalFails(t *testing.T) {
	old := guardedTimeout
	useFakeClock(t)
	for what, page := range map[string]any{
		"a server error":  503,
		"too many":        429,
		"no answer":       func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"a redirect":      "https://evil.example/",
		"not there":       404,
		"no access token": object{"token_type": "Bearer"},
		"another type":    object{"token_type": "DPoP", "access_token": newAccess},
		"too large":       object{"token_type": "Bearer", "access_token": newAccess + strings.Repeat("a", secrets.MaxSecretBytes)},
		"another refusal": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
		},
	} {
		for _, refused := range []string{"", oldAccess} {
			t.Run(what+refused, func(t *testing.T) {
				r := newRenewing(t, nil)
				if refused != "" {
					r.hold(t, r.crm, func(v *secrets.SignIn) { v.Ends = time.Time{} })
				}
				before, right := r.held(t), r.f.pages["POST /token"]
				r.f.pages["POST /token"] = page
				if what == "no answer" {
					guardedTimeout = 200 * time.Millisecond // this request only: on a busy machine a good one takes longer
				}
				got, err := r.p.accessToken(t.Context(), r.crm, refused)
				guardedTimeout = old
				if got != "" || err == nil || errors.Is(err, environment.ErrSignedOut) || redact.String(err.Error()) != err.Error() {
					t.Errorf("accessToken = %q, %v, want an error without a token", got, err)
				}
				if v := r.held(t); v != before || !r.reported(t) {
					t.Errorf("holds %+v, want %+v, and reported held", v, before)
				}
				if log := r.log.String(); strings.Count(log, "\n") != 1 || redact.String(log) != log {
					t.Errorf("logged %s, want one line without a token", log)
				}
				r.f.mu.Lock() // a request that timed out may still be there
				r.f.pages["POST /token"] = right
				r.f.mu.Unlock()
				r.wants(t, refused, newAccess)
			})
		}
	}
}

// A token its server refused is renewed once, also where the sign-in server
// gives the same one again.
func TestForcedRenewal(t *testing.T) {
	for _, answer := range []string{newAccess, oldAccess} {
		r := newRenewing(t, func(v *secrets.SignIn) { v.Ends = time.Time{} })
		r.f.set("POST /token", object{"access_token": answer})
		for range 3 {
			r.wants(t, oldAccess, answer)
		}
		if n := len(r.f.swapped()); n != 1 {
			t.Errorf("a server that gives %s: %d renewals, want one", answer, n)
		}
	}
}

// What a renewal comes to never undoes what happened to the sign-in while
// its request was out: a newer one stays, and a deleted one stays deleted.
func TestSignInChangedDuringRenewal(t *testing.T) {
	newer := func(v *secrets.SignIn) {
		v.AccessToken, v.RenewalToken, v.Ends = "newer-access-0123456789", "newer-renewal-0123456789", time.Time{}
	}
	for what, status := range map[string]int{"renewed": 200, "refused": 400} {
		for _, deleted := range []bool{false, true} {
			r := newRenewing(t, nil)
			r.f.pages["POST /token"] = func(w http.ResponseWriter, _ *http.Request) {
				if deleted {
					if err := r.p.Secrets.DeleteSignIn(r.p.Config, "crm"); err != nil {
						t.Error(err)
					}
				} else {
					r.hold(t, r.crm, newer)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, map[int]string{200: `{"access_token":"` + newAccess + `","token_type":"Bearer"}`, 400: `{"error":"invalid_grant"}`}[status])
			}
			if got, err := r.p.accessToken(t.Context(), r.crm, ""); got != "" || err == nil {
				t.Errorf("%s: %q, %v, want an error", what, got, err)
			}
			if deleted {
				if v := r.held(t); v != (secrets.SignIn{}) {
					t.Errorf("%s: a deleted sign-in is back: %+v", what, v)
				}
				continue
			}
			r.wants(t, "", "newer-access-0123456789")
		}
	}
}

// A caller that goes away ends no renewal, as its answer may hold the only
// renewal token that still works, and the loop ends only once it is stored.
func TestRenewalOutlivesItsCaller(t *testing.T) {
	r := newRenewing(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	out := make(chan struct{})
	r.f.pages["POST /token"] = func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		<-out
		_, _ = io.WriteString(w, `{"access_token":"`+newAccess+`","token_type":"Bearer","refresh_token":"`+newRenewal+`"}`)
	}
	if got, err := r.p.accessToken(ctx, r.crm, ""); got != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("accessToken = %q, %v, want canceled", got, err)
	}
	if v := r.held(t); v.RenewalToken != oldRenewal {
		t.Errorf("holds %+v while the server has not answered", v)
	}
	time.AfterFunc(50*time.Millisecond, func() { close(out) })
	r.p.Loop(ctx, (&fakeApp{}).client(t), nil) // stopped already
	if v := r.held(t); v.AccessToken != newAccess || v.RenewalToken != newRenewal {
		t.Errorf("the loop ended and the store holds %+v", v)
	}
}
