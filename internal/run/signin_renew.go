package run

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// renewMargin is how long before its end an access token is renewed, so it
// does not end on its way to the server.
const renewMargin = time.Minute

// errNoSignIn: the connection has no sign-in, or no longer; an admin has to
// sign in.
var errNoSignIn = errors.New("no sign-in")

// renewal is one renewal of a connection's sign-in; token and err are what
// it came to once done is closed.
type renewal struct {
	done  chan struct{}
	token string
	err   error
}

// lapsed says v can be neither used nor renewed any more.
func lapsed(v secrets.SignIn) bool {
	return v.RenewalToken == "" && !v.Ends.IsZero() && !now().Before(v.Ends)
}

// accessToken is the access token to use now for the connection c, by its
// name and url (decision 2026-12-22-connection-sign-in): the one held, or a
// new one when that ends within renewMargin. refused is a token c's server
// answered 401 to, "" for none: while it is the one held it is renewed too,
// once. A sign-in that ended is deleted and is errNoSignIn; any other error
// ends nothing, and the next call tries again.
//
// Many servers replace the renewal token at each renewal and end the sign-in
// when an older one comes back. So there is one renewal at a time per
// connection, whose outcome every caller meanwhile gets; the held sign-in is
// only read while none is in flight; and no caller's ctx ends one.
func (p *Project) accessToken(ctx context.Context, c config.Connection, refused string) (string, error) {
	c = config.Connection{Name: c.Name, URL: c.URL} // what a sign-in is held by
	r, token, err := p.renewalOf(ctx, c, refused)
	if r == nil {
		return token, err
	}
	select {
	case <-r.done:
		return r.token, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// renewalOf is the renewal to wait for, in flight already or started here;
// nil: none is needed or possible, and token or err is the answer.
func (p *Project) renewalOf(ctx context.Context, c config.Connection, refused string) (r *renewal, token string, err error) {
	p.renewMu.Lock()
	defer p.renewMu.Unlock()
	if r := p.renewals[c]; r != nil {
		return r, "", nil
	}
	v, _, err := p.Secrets.SignIn(p.Config, c)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, "", errNoSignIn
	}
	if err != nil {
		return nil, "", err
	}
	isRefused := v.AccessToken == refused
	force := isRefused && p.renewedFor[c] != refused // else a server that gave the same token again is asked at every 401
	switch {
	case v.RenewalToken == "" && (isRefused || lapsed(v)):
		return nil, "", p.endSignIn(c, v, "its access token ended or was refused, and it has no renewal token")
	case !force && (v.RenewalToken == "" || v.Ends.IsZero() || v.Ends.Sub(now()) > renewMargin):
		return nil, v.AccessToken, nil
	}
	if p.renewals == nil {
		p.renewals, p.renewedFor = map[config.Connection]*renewal{}, map[config.Connection]string{}
	}
	r = &renewal{done: make(chan struct{})}
	p.renewals[c] = r
	p.renewing.Go(func() {
		r.token, r.err = p.renewSignIn(context.WithoutCancel(ctx), c, v) // bounded by the guarded client
		p.renewMu.Lock()
		defer p.renewMu.Unlock()
		if force && r.err == nil {
			p.renewedFor[c] = refused
		}
		delete(p.renewals, c)
		close(r.done)
	})
	return r, "", nil
}

// renewSignIn renews v, the sign-in held for c, and returns the new access
// token once the new tokens are stored. Nothing is looked up again: only the
// token address recorded at the sign-in is asked.
func (p *Project) renewSignIn(ctx context.Context, c config.Connection, v secrets.SignIn) (string, error) {
	next, err := askForTokens(ctx, guardedClient(p.ProxyHosts), v, c.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {v.RenewalToken}})
	if errors.Is(err, errGrantOver) {
		return "", p.endSignIn(c, v, "the sign-in server no longer takes its renewal token")
	}
	if err == nil {
		err = p.storedSignIn(c, next, p.Secrets.ReplaceSignIn(p.Config, c, v, next))
	} else if errors.Is(err, errNotThere) {
		err = errors.New("the sign-in server refused the renewal")
	}
	log := p.Log.With("project", p.Config.Key, "connection", c.Name)
	if err != nil {
		log.Warn("connection's sign-in not renewed", "err", err)
		return "", fmt.Errorf("renewing the sign-in of connection %s: %w", c.Name, err)
	}
	log.Info("connection's sign-in renewed")
	return next.AccessToken, nil
}

// endSignIn deletes v, the sign-in held for c, which can no longer be used
// or renewed. A newer one made meanwhile stays, for the next call.
func (p *Project) endSignIn(c config.Connection, v secrets.SignIn, why string) error {
	log := p.Log.With("project", p.Config.Key, "connection", c.Name, "why", why)
	if err := p.Secrets.ReplaceSignIn(p.Config, c, v, secrets.SignIn{}); err != nil {
		log.Warn("connection's sign-in ended, but was not deleted", "err", err)
	} else {
		log.Warn("connection's sign-in ended: an admin has to sign in again in Cinderline")
	}
	return errNoSignIn
}
