package secrets

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// SignIn is a connection's sign-in (decision 2026-12-22-connection-sign-in):
// the tokens its sign-in server gave and what renewing them needs.
type SignIn struct {
	AccessToken  string    `json:"access_token,omitempty"`
	Ends         time.Time `json:"ends,omitzero"`           // of the access token; zero: the server named no end
	RenewalToken string    `json:"renewal_token,omitempty"` // "": the server gave none
	Issuer       string    `json:"issuer"`
	TokenURL     string    `json:"token_url"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"` // only of a registration on the spot that gave one
}

// signInEntry is what the keychain holds for a sign-in: the whole of it
// with the address it is for, or, when that is over MaxSecretBytes, all but
// the tokens, which are then in the entries of Slot, with their Sum here.
type signInEntry struct {
	URL string `json:"url"`
	SignIn
	Slot string `json:"slot,omitempty"`
	Sum  string `json:"sum,omitempty"`
}

// ErrTooLarge means a part of a sign-in is over MaxSecretBytes by itself.
var ErrTooLarge = errors.New("too large for the keychain")

const (
	signInPrefix = "connection-sign-in"
	signInLabel  = "connection sign-in"
)

// signInMu keeps a reader from seeing a sign-in's entries half replaced.
var signInMu sync.Mutex

// OfSignIn says k is one of the entries that hold a connection's sign-in.
func (k Kind) OfSignIn() bool { return strings.HasPrefix(string(k), signInPrefix) }

func signInKind(name string) Kind { return Kind(signInPrefix + ":" + name) }

// tokenKinds are the kinds of the access and the renewal token in slot.
func tokenKinds(name, slot string) []Kind {
	return []Kind{Kind(signInPrefix + "-access-" + slot + ":" + name), Kind(signInPrefix + "-renewal-" + slot + ":" + name)}
}

// signInKinds are all the kinds a sign-in may be held in, the one that
// makes the others count first, so a half-deleted sign-in is none.
func signInKinds(name string) []Kind {
	return append(append([]Kind{signInKind(name)}, tokenKinds(name, "a")...), tokenKinds(name, "b")...)
}

func (v SignIn) redact() {
	for _, t := range []string{v.AccessToken, v.RenewalToken, v.ClientSecret} {
		redact.Add(signInLabel, t)
	}
}

func (v SignIn) sum() string {
	h := sha256.Sum256([]byte(v.AccessToken + "\n" + v.RenewalToken))
	return hex.EncodeToString(h[:])
}

// SetSignIn stores v as the sign-in of p's connection c.Name, bound to c's
// URL, in place of an older one, and registers its tokens with redact. A
// part too large for one entry is ErrTooLarge, and nothing is stored. Split
// tokens go to the slot not in use and count only once the main entry,
// written last, names it: until then the older sign-in is served whole.
func (s *Secrets) SetSignIn(p config.Project, c config.Connection, v SignIn) error {
	v.redact()
	signInMu.Lock()
	defer signInMu.Unlock()
	return s.setSignIn(p, c, v)
}

// ReplaceSignIn stores next as SetSignIn does, or with the zero next deletes
// the sign-in, only while old, by its tokens, is still the one held for c:
// what a renewal comes to must not undo a sign-in made, or a delete done,
// while its request was out. That is ErrNotFound, and nothing changes.
func (s *Secrets) ReplaceSignIn(p config.Project, c config.Connection, old, next SignIn) error {
	next.redact()
	signInMu.Lock()
	defer signInMu.Unlock()
	held, _, err := s.signIn(p, c)
	if err != nil {
		return err
	}
	if held.sum() != old.sum() {
		return fmt.Errorf("%s of project %s at %s is another one now: %w", signInKind(c.Name), p.Key, p.URL, ErrNotFound)
	}
	if next == (SignIn{}) {
		return s.deleteAll(p, signInKinds(c.Name))
	}
	return s.setSignIn(p, c, next)
}

// setSignIn is SetSignIn for callers that hold signInMu.
func (s *Secrets) setSignIn(p config.Project, c config.Connection, v SignIn) error {
	main := signInKind(c.Name)
	if v.AccessToken == "" {
		return fmt.Errorf("%s of project %s at %s: no access token", main, p.Key, p.URL)
	}
	e := signInEntry{URL: c.URL, SignIn: v}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(b) > MaxSecretBytes {
		e.Slot, e.Sum = "a", v.sum()
		if old, _, _ := s.signInEntry(p, c.Name); old.Slot == "a" {
			e.Slot = "b"
		}
		e.AccessToken, e.RenewalToken = "", ""
		if b, err = json.Marshal(e); err != nil {
			return err
		}
		if max(len(b), len(v.AccessToken), len(v.RenewalToken)) > MaxSecretBytes {
			return fmt.Errorf("%s of project %s at %s: a part is over %d bytes: %w", main, p.Key, p.URL, MaxSecretBytes, ErrTooLarge)
		}
		kinds := tokenKinds(c.Name, e.Slot)
		for i, t := range []string{v.AccessToken, v.RenewalToken} {
			if t == "" {
				err = s.Delete(p, kinds[i]) // one a crash left there
			} else {
				_, err = s.Set(p, kinds[i], t)
			}
			if err != nil {
				return errors.Join(err, s.deleteAll(p, kinds))
			}
		}
	}
	if st, err := s.Set(p, main, string(b)); err != nil {
		if st == "" && e.Slot != "" { // else it is stored, and names the slot
			err = errors.Join(err, s.deleteAll(p, tokenKinds(c.Name, e.Slot)))
		}
		return err
	}
	for _, slot := range []string{"a", "b"} {
		if slot != e.Slot {
			// No error: the new one is stored, and what is left here is served
			// by nothing and goes with the next set or delete.
			_ = s.deleteAll(p, tokenKinds(c.Name, slot))
		}
	}
	return nil
}

// SignIn is the sign-in of p's connection c.Name and the store that holds
// it, only when it was stored for exactly c's URL: one for another address,
// or not whole, is ErrNotFound (decision 2026-12-22-connection-sign-in).
func (s *Secrets) SignIn(p config.Project, c config.Connection) (SignIn, Store, error) {
	signInMu.Lock()
	defer signInMu.Unlock()
	return s.signIn(p, c)
}

// signIn is SignIn for callers that hold signInMu.
func (s *Secrets) signIn(p config.Project, c config.Connection) (SignIn, Store, error) {
	e, st, err := s.signInEntry(p, c.Name)
	if err != nil {
		return SignIn{}, "", err
	}
	if e.URL != c.URL {
		return SignIn{}, "", fmt.Errorf("%s of project %s at %s was stored for another address: %w", signInKind(c.Name), p.Key, p.URL, ErrNotFound)
	}
	if e.Slot != "" {
		kinds := tokenKinds(c.Name, e.Slot)
		var aerr, rerr error
		e.AccessToken, _, aerr = s.Get(p, kinds[0])
		e.RenewalToken, _, rerr = s.Get(p, kinds[1])
		if errors.Is(rerr, ErrNotFound) {
			rerr = nil // the server gave none, or the sum tells
		}
		if err := cmp.Or(aerr, rerr); err != nil {
			return SignIn{}, "", err
		}
	}
	if e.AccessToken == "" || e.Slot != "" && e.sum() != e.Sum {
		return SignIn{}, "", fmt.Errorf("%s of project %s at %s is not whole: %w", signInKind(c.Name), p.Key, p.URL, ErrNotFound)
	}
	return e.SignIn, st, nil
}

// DeleteSignIn removes every entry of the sign-in of p's connection name,
// as Delete does.
func (s *Secrets) DeleteSignIn(p config.Project, name string) error {
	signInMu.Lock()
	defer signInMu.Unlock()
	return s.deleteAll(p, signInKinds(name))
}

func (s *Secrets) signInEntry(p config.Project, name string) (signInEntry, Store, error) {
	v, st, err := s.Get(p, signInKind(name))
	if err != nil {
		return signInEntry{}, "", err
	}
	var e signInEntry
	if err := json.Unmarshal([]byte(v), &e); err != nil {
		return signInEntry{}, "", fmt.Errorf("%s of project %s at %s is not a sign-in: %w", signInKind(name), p.Key, p.URL, ErrNotFound)
	}
	return e, st, nil
}

// deleteAll deletes each of kinds, also after one that fails.
func (s *Secrets) deleteAll(p config.Project, kinds []Kind) error {
	var errs []error
	for _, k := range kinds {
		errs = append(errs, s.Delete(p, k))
	}
	return errors.Join(errs...)
}
