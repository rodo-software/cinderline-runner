package secrets

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

var crm = config.Connection{Name: "crm", URL: "https://crm.example/mcp", SignIn: true}

// signIn is a sign-in whose tokens start with what and are n long.
func signIn(what string, n int) SignIn {
	pad := func(s string) string { return s + strings.Repeat("x", max(0, n-len(s))) }
	return SignIn{
		AccessToken: pad(what + "-access-0123456789"), RenewalToken: pad(what + "-renewal-0123456789"),
		Ends:   time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC),
		Issuer: "https://login.example", TokenURL: "https://login.example/token",
		ClientID: "client-1", ClientSecret: what + "-client-secret-0123456789",
	}
}

// entries are the kinds of the entries p holds of crm's sign-in.
func entries(t *testing.T, s *Secrets, p config.Project) []Kind {
	t.Helper()
	var ks []Kind
	for _, k := range signInKinds("crm") {
		if _, _, err := s.Get(p, k); err == nil {
			ks = append(ks, k)
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	return ks
}

// Decision 2026-12-22-connection-sign-in: a sign-in, in one entry or split,
// is read back whole for the address it was stored for and no other, is one
// of its project's kinds, replaces the one before it, and is deleted whole.
func TestSignIn(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	p := projectA
	p.Connections = []config.Connection{crm}
	noRenewal := signIn("third", 2000)
	noRenewal.RenewalToken, noRenewal.ClientSecret = "", ""
	biggest := signIn("fourth", MaxSecretBytes)
	for i, step := range []struct {
		v       SignIn
		entries int
	}{{signIn("first", 0), 1}, {signIn("second", 2000), 3}, {biggest, 3}, {noRenewal, 1}, {signIn("fifth", 1500), 3}, {signIn("sixth", 0), 1}} {
		if err := s.SetSignIn(p, crm, step.v); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got, st, err := s.SignIn(p, crm); got != step.v || st != Keychain || err != nil {
			t.Errorf("step %d: read back %+v, %q, %v", i, got, st, err)
		}
		if ks := entries(t, s, p); len(ks) != step.entries {
			t.Errorf("step %d: held in %q, want %d entries", i, ks, step.entries)
		}
		for _, k := range entries(t, s, p) {
			if v, _, _ := s.Get(p, k); len(v) > MaxSecretBytes || !slices.Contains(Kinds(p), k) {
				t.Errorf("step %d: %s has %d bytes, or is not of Kinds", i, k, len(v))
			}
		}
		moved, other := crm, crm
		moved.URL, other.Name = "https://evil.example/mcp", "cms"
		for _, c := range []config.Connection{moved, other} {
			if got, _, err := s.SignIn(p, c); !errors.Is(err, ErrNotFound) || got != (SignIn{}) {
				t.Errorf("step %d: SignIn(%+v) = %+v, %v, want ErrNotFound", i, c, got, err)
			}
		}
	}
	if err := s.SetSignIn(p, crm, signIn("last", 2000)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSignIn(p, "crm"); err != nil || len(entries(t, s, p)) != 0 {
		t.Errorf("delete: %v, left %q", err, entries(t, s, p))
	}
}

// One with a part over an entry's limit is ErrTooLarge: nothing of it
// stays, and the one held before is as it was.
func TestSignInTooLarge(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	access, renewal, rest := signIn("a", 0), signIn("b", 0), signIn("c", 0)
	access.AccessToken = strings.Repeat("a", MaxSecretBytes+1)
	renewal.RenewalToken = strings.Repeat("b", MaxSecretBytes+1)
	rest.ClientID = "https://" + strings.Repeat("c", MaxSecretBytes)
	try := func(want int) {
		t.Helper()
		for _, v := range []SignIn{access, renewal, rest} {
			if err := s.SetSignIn(projectA, crm, v); !errors.Is(err, ErrTooLarge) || len(err.Error()) > 300 {
				t.Errorf("SetSignIn = %v, want ErrTooLarge without a value", err)
			}
			if ks := entries(t, s, projectA); len(ks) != want {
				t.Errorf("held in %q, want %d entries", ks, want)
			}
		}
	}
	try(0)
	old := signIn("old", 2000)
	if err := s.SetSignIn(projectA, crm, old); err != nil {
		t.Fatal(err)
	}
	try(3)
	if got, _, err := s.SignIn(projectA, crm); got != old || err != nil {
		t.Errorf("the older sign-in is %+v, %v", got, err)
	}
	if err := s.SetSignIn(projectA, crm, SignIn{RenewalToken: "only-a-renewal-token"}); err == nil {
		t.Error("stored one without an access token")
	}
}

// A half-written set is never served: stopped at any write, the store gives
// the older sign-in whole, or the new one, or none. So a renewal never
// leaves less than the older one before the new one is there whole.
func TestSignInStoppedHalfway(t *testing.T) {
	copyOf := func(s *Secrets) map[string]string {
		m, err := s.readFile()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// The fallback file, so that a stop can be set up as a mix of two files.
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	set := func(s *Secrets, _, next SignIn) error { return s.SetSignIn(projectA, crm, next) }
	renew := func(s *Secrets, old, next SignIn) error { return s.ReplaceSignIn(projectA, crm, old, next) }
	for _, c := range []struct {
		old   SignIn
		store func(s *Secrets, old, next SignIn) error
	}{{SignIn{}, set}, {signIn("old", 0), set}, {signIn("old", 2000), set}, {signIn("old", 0), renew}, {signIn("old", 2000), renew}} {
		old := c.old
		s := New(t.TempDir())
		if old != (SignIn{}) {
			if err := s.SetSignIn(projectA, crm, old); err != nil {
				t.Fatal(err)
			}
		}
		before := copyOf(s)
		next := signIn("new", 2200)
		if err := c.store(s, old, next); err != nil {
			t.Fatal(err)
		}
		after := copyOf(s)
		main := entry(projectA, signInKind("crm"))
		// SetSignIn's own order: the new tokens, the main entry, the old tokens.
		var order []string
		for e := range after {
			if e != main && after[e] != before[e] {
				order = append(order, e)
			}
		}
		slices.Sort(order)
		order = append(order, main)
		for e := range before {
			if _, ok := after[e]; !ok {
				order = append(order, e)
			}
		}
		state := maps.Clone(before)
		for i, e := range order {
			if v, ok := after[e]; ok {
				state[e] = v
			} else {
				delete(state, e)
			}
			if err := s.updateFile(func(m map[string]string) bool { clear(m); maps.Copy(m, state); return true }); err != nil {
				t.Fatal(err)
			}
			want := next
			if i < slices.Index(order, main) {
				want = old
			}
			got, _, err := s.SignIn(projectA, crm)
			if got != want || (err != nil) != (want == SignIn{}) {
				t.Errorf("stopped after %q: %+v, %v", order[:i+1], got, err)
			}
		}
		// Any one entry lost or replaced: not served at all.
		for e := range after {
			for _, v := range []string{"", "someone-elses-token"} {
				state := maps.Clone(after)
				if state[e] = v; v == "" {
					delete(state, e)
				}
				if err := s.updateFile(func(m map[string]string) bool { clear(m); maps.Copy(m, state); return true }); err != nil {
					t.Fatal(err)
				}
				if got, _, err := s.SignIn(projectA, crm); !errors.Is(err, ErrNotFound) || got != (SignIn{}) {
					t.Errorf("%s as %q: %+v, %v, want ErrNotFound", e, v, got, err)
				}
			}
		}
	}
}

// A sign-in neither the keychain nor the fallback file takes is an error
// that names no token, and nothing of it is there once both work again.
func TestSignInFailedWriteLeavesNothing(t *testing.T) {
	keyring.MockInitWithError(errors.New("locked"))
	dir := t.TempDir()
	s := New(filepath.Join(dir, "state"))
	if err := os.WriteFile(filepath.Join(dir, "state"), nil, 0o600); err != nil { // a file where the folder should be
		t.Fatal(err)
	}
	if err := s.SetSignIn(projectA, crm, signIn("new", 2000)); err == nil || strings.Contains(err.Error(), "new-access") {
		t.Errorf("SetSignIn = %v, want an error without a token", err)
	}
	keyring.MockInit()
	if err := os.Remove(filepath.Join(dir, "state")); err != nil {
		t.Fatal(err)
	}
	if ks := entries(t, s, projectA); len(ks) != 0 {
		t.Errorf("left %q", ks)
	}
}

// Every token is known to redact once stored, and once read by a later
// process, whether by SignIn or, as rename does, by Get of its kinds.
func TestSignInIsRedacted(t *testing.T) {
	const marker = "[redacted connection sign-in]"
	check := func(v SignIn) {
		t.Helper()
		for _, x := range []string{v.AccessToken, v.RenewalToken, v.ClientSecret} {
			if got := redact.String("x " + x); got != "x "+marker {
				t.Errorf("%.30s… is shown as %.60s", x, got)
			}
		}
	}
	for _, n := range []int{0, 2000} {
		keyring.MockInit()
		s := New(t.TempDir())
		v := signIn("redaction-stored", n)
		if err := s.SetSignIn(projectA, crm, v); err != nil {
			t.Fatal(err)
		}
		check(v)
	}
	// Written past SetSignIn, as if by an earlier process.
	keyring.MockInit()
	s := New(t.TempDir())
	set := func(k Kind, v string) {
		t.Helper()
		if _, err := s.Set(projectA, k, v); err != nil {
			t.Fatal(err)
		}
	}
	v := SignIn{AccessToken: "redaction-read-access-01", RenewalToken: "redaction-read-renewal-01", ClientSecret: "redaction-read-secret-01"}
	set(signInKind("crm"), `{"url":"`+crm.URL+`","access_token":"`+v.AccessToken+`","renewal_token":"`+v.RenewalToken+`","client_secret":"`+v.ClientSecret+`"}`)
	if got, _, err := s.SignIn(projectA, crm); got != v || err != nil {
		t.Fatalf("SignIn = %+v, %v", got, err)
	}
	check(v)
	v = SignIn{AccessToken: "redaction-part-access-01", RenewalToken: "redaction-part-renewal-01", ClientSecret: "redaction-part-secret-01"}
	set(signInKind("crm"), `{"url":"`+crm.URL+`","client_secret":"`+v.ClientSecret+`","slot":"b","sum":"`+v.sum()+`"}`)
	for i, k := range tokenKinds("crm", "b") {
		set(k, []string{v.AccessToken, v.RenewalToken}[i])
	}
	for _, k := range signInKinds("crm") {
		if _, _, err := s.Get(projectA, k); err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	check(v)
}

// ReplaceSignIn stores or deletes only while the older sign-in, by its
// tokens, is still held for the address: one made meanwhile, and a delete
// done meanwhile, stand.
func TestReplaceSignIn(t *testing.T) {
	old, next, other := signIn("old", 0), signIn("next", 2000), signIn("other", 0)
	moved := crm
	moved.URL = "https://moved.example/mcp"
	for what, c := range map[string]struct {
		held   SignIn // zero: none
		at     config.Connection
		next   SignIn
		want   SignIn // zero: none
		stands bool   // nothing changes: ErrNotFound
	}{
		"replaced":               {old, crm, next, next, false},
		"deleted":                {old, crm, SignIn{}, SignIn{}, false},
		"another one is held":    {other, crm, next, other, true},
		"another one, no delete": {other, crm, SignIn{}, other, true},
		"deleted meanwhile":      {SignIn{}, crm, next, SignIn{}, true},
		"held for a new address": {old, moved, next, old, true},
	} {
		keyring.MockInit()
		s := New(t.TempDir())
		if c.held != (SignIn{}) {
			if err := s.SetSignIn(projectA, c.at, c.held); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ReplaceSignIn(projectA, crm, old, c.next); errors.Is(err, ErrNotFound) != c.stands || !c.stands && err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if got, _, err := s.SignIn(projectA, c.at); got != c.want || (err != nil) != (c.want == SignIn{}) {
			t.Errorf("%s: held %+v, %v, want %+v", what, got, err, c.want)
		}
		if ks := entries(t, s, projectA); c.want == (SignIn{}) && len(ks) != 0 {
			t.Errorf("%s: left %q", what, ks)
		}
	}
}
