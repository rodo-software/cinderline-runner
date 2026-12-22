package run

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// The project's connections (decision 2026-12-20-connection-credentials):
// the loop keeps the app's last list of them, stores the credentials the
// app hands over with the address each arrived with, deletes those and the
// sign-ins (decision 2026-12-22-connection-sign-in) the list no longer
// expects, and reports the ones it can serve.

// listed are the connections of a project block the runner takes: a name
// config.ConnectionName allows, each once, at most MaxMcpServers, so
// neither a keychain entry nor the report can go wrong on the app's word.
// One with a sign-in has no credential, whatever the app says.
func listed(servers []cinderline.McpServer) []config.Connection {
	var out []config.Connection
	for _, s := range servers {
		if len(out) < cinderline.MaxMcpServers && config.ConnectionName.MatchString(s.Name) && slices.IndexFunc(out, named(s.Name)) < 0 {
			s.Credential = s.Credential && !s.SignIn
			out = append(out, config.Connection(s))
		}
	}
	return out
}

func named(name string) func(config.Connection) bool {
	return func(c config.Connection) bool { return c.Name == name }
}

// signedIn says a sign-in that can still be used or renewed is held for
// exactly c's address.
func (p *Project) signedIn(c config.Connection) bool {
	v, _, err := p.Secrets.SignIn(p.Config, c)
	return err == nil && !lapsed(v)
}

// served are the connections of the last list the runner can serve now:
// those that expect no credential, and those whose credential is stored for
// the address listed. One with a sign-in is always among them, as the
// contract reports a lapsed one: Credential says whether it is held. One kept because its secret could not be
// deleted (takeConnections) comes after the app's own, so it never takes
// the place of one of those. Never nil.
// shortcut: one keychain read per credential connection per poll, up to three
// per sign-in (an exec of `security` each on macOS); cache it in the loop,
// cleared on renew, if projects come to list many.
func (l *loop) served() []cinderline.McpServer {
	out := []cinderline.McpServer{}
	for _, c := range l.connections {
		if len(out) == cinderline.MaxMcpServers || slices.ContainsFunc(out, func(s cinderline.McpServer) bool { return s.Name == c.Name }) {
			continue
		}
		if c.SignIn {
			c.SignIn, c.Credential = false, l.p.signedIn(c) // as the contract's report says it
		} else if c.Credential {
			if _, err := l.p.Secrets.ConnectionCredential(l.p.Config, c); err != nil {
				continue // none, or one for another address
			}
		}
		out = append(out, cinderline.McpServer(c))
	}
	return out
}

// takeConnections takes an answer's project block list and hand-overs.
// It deletes the credential of each connection the list drops or now lists
// without one, and the sign-in of each it drops, lists without one or lists
// at another address, saves the list, with those whose delete failed after
// it so the next answer tries again (CLR-505), then stores each hand-over of
// a connection the list expects a credential for, bound to the url and
// header it came with, and keeps its id for the next report. One stored
// before by this process is confirmed again, not stored again.
func (l *loop) takeConnections(servers []cinderline.McpServer, creds []cinderline.McpServerCredential) {
	p, key := l.p, l.p.Config.Key
	if l.handedOver == nil {
		l.handedOver = map[string]bool{}
	}
	for _, h := range creds {
		redact.Add("connection credential", h.Value) // as secrets labels it
	}
	next := listed(servers)
	keep := slices.Clone(next)
	for _, old := range l.connections {
		i := slices.IndexFunc(next, named(old.Name))
		what, gone := "credential", i < 0 || old.Credential && !next[i].Credential
		if old.SignIn {
			// One held for the new address is newer than old's: it replaced it.
			what, gone = "sign-in", i < 0 || !next[i].SignIn || next[i].URL != old.URL && !p.signedIn(next[i])
		}
		if !gone {
			continue
		}
		var err error
		if old.SignIn {
			err = p.Secrets.DeleteSignIn(p.Config, old.Name)
		} else {
			err = p.Secrets.Delete(p.Config, secrets.Connection(old.Name))
		}
		if err != nil {
			p.Log.Warn("connection's "+what+" not deleted", "project", key, "connection", old.Name, "err", err)
			keep = append(keep, old)
			continue
		}
		p.Log.Info("connection's "+what+" deleted: Cinderline no longer expects one", "project", key, "connection", old.Name)
	}
	if !slices.Equal(keep, l.connections) {
		l.connections = keep
		if p.SaveConnections != nil {
			if err := p.SaveConnections(keep); err != nil {
				p.Log.Warn("connections Cinderline lists not saved in config.json", "project", key, "err", err)
			}
		}
	}
	for _, h := range creds[:min(len(creds), cinderline.MaxMcpServers)] {
		if l.handedOver[h.ID] {
			l.stored = append(l.stored, h.ID)
			continue
		}
		if i := slices.IndexFunc(next, named(h.Name)); i < 0 || !next[i].Credential {
			p.Log.Warn("connection's credential not stored: the project lists no such connection with a credential", "project", key, "connection", h.Name)
			continue
		}
		c := config.Connection{Name: h.Name, URL: h.URL, Header: h.Header, Credential: true}
		if _, err := p.Secrets.SetConnection(p.Config, c, h.Value); err != nil {
			p.Log.Warn("connection's credential not stored", "project", key, "connection", h.Name, "err", err)
			continue
		}
		l.handedOver[h.ID] = true
		l.stored = append(l.stored, h.ID)
		p.Log.Info("connection's credential stored", "project", key, "connection", h.Name, "url", h.URL)
	}
}

// maxJobConnections is the most connections a job names (the app's contract).
const maxJobConnections = 10

// headerName is what a connection's header may be, as the app's rules and
// the gateway say: the gateway refuses its whole configuration otherwise.
var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

// runConnections decides each connection the job names as loaded or failed
// (CL-877), for the next request's workspace. One is loaded only when the
// project block lists it at the same url and header, its name is not the
// runner's own server's, its url is https without user info, its credential
// is stored for exactly that address where the block expects one (decision
// 2026-12-20-connection-credentials), or a sign-in where it expects that
// (decision 2026-12-22-connection-sign-in), and hosts lets the gateway reach its
// host (gatewayRefuses). A failed one is logged and left out: the run goes
// on without it. The loaded ones come with their credentials, for the
// gateway of every agent turn of the run; one with a sign-in comes without
// its tokens, which the gateway asks for during the turn (turnGateway).
func (p *Project) runConnections(ref string, job []cinderline.JobMcpServer, block []cinderline.McpServer, hosts config.HostLevel) ([]environment.Connection, []cinderline.SkillState) {
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	var loaded []environment.Connection
	var states []cinderline.SkillState
	for _, c := range job[:min(len(job), maxJobConnections)] {
		why := ""
		i := slices.IndexFunc(block, func(s cinderline.McpServer) bool { return s.Name == c.Name })
		u, err := url.Parse(c.URL)
		hp := environment.HostPort(c.URL)
		switch {
		case !config.ConnectionName.MatchString(c.Name) || c.Name == name.Name || slices.ContainsFunc(states, func(s cinderline.SkillState) bool { return s.Name == c.Name }):
			why = "not a connection's name, or a second connection of it"
		case i < 0 || block[i].URL != c.URL || block[i].Header != c.Header:
			why = "the project's connections list it at no such address"
		case err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || !validPort(hp) || c.Header != "" && !headerName.MatchString(c.Header):
			why = "not an https address without user info, or not a header name"
		case gatewayRefuses(hp, p.ProxyHosts, hosts.Policy == config.HostsStrict):
			why = "the host policy does not let the gateway reach its host"
		}
		var credential string
		signIn := why == "" && block[i].SignIn
		if signIn && !p.signedIn(config.Connection(block[i])) {
			why = "no sign-in held for its address: an admin has to sign in at the connection in Cinderline"
		}
		if why == "" && !signIn && block[i].Credential {
			if credential, err = p.Secrets.ConnectionCredential(p.Config, config.Connection(block[i])); err != nil {
				why = "no credential stored for its address"
			}
		}
		state := cinderline.SkillLoaded
		if why != "" {
			state = cinderline.SkillFailed
			log.Warn("connection not loaded: the run goes on without it", "connection", c.Name, "url", c.URL, "why", why, "host_policy", hosts.String())
		} else {
			loaded = append(loaded, environment.Connection{Name: c.Name, URL: c.URL, Header: c.Header, Credential: credential, SignIn: signIn})
		}
		states = append(states, cinderline.SkillState{Name: c.Name, State: state})
	}
	return loaded, states
}

// turnGateway is the gateway of a turn with the run's connections. One with a
// sign-in gets its access token from accessToken as the turn goes on, so a
// turn may outlast a token; nil without connections.
func (p *Project) turnGateway(strict bool, connections []environment.Connection) *environment.Gateway {
	if len(connections) == 0 {
		return nil
	}
	g := &environment.Gateway{Strict: strict, Connections: connections}
	if slices.ContainsFunc(connections, func(c environment.Connection) bool { return c.SignIn }) {
		g.Token = func(ctx context.Context, c environment.Connection, refused string) (string, error) {
			return p.accessToken(ctx, config.Connection{Name: c.Name, URL: c.URL}, refused)
		}
	}
	return g
}

// validPort says host:port hp has a port in 1-65535, as the gateway
// requires: it refuses its whole configuration otherwise.
func validPort(hp string) bool {
	_, port, err := net.SplitHostPort(hp)
	n, perr := strconv.Atoi(port)
	return err == nil && perr == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// gatewayRefuses says the gateway refuses to serve host:port hp, as
// images/proxy decides at its start (decision 2026-12-19-connection-gateway):
// one the proxy's local entries list is trusted; under strict any other is
// refused, and else the runner's own machine and a private address are. A
// name that resolves to a private address is refused at each dial instead.
// Under strict, local is only the project's own hosts (ProxyHosts), while the
// gateway also trusts the turn's provider hosts: a connection on one of those
// fails here although the gateway would serve it. A host only the gateway
// refuses is refused there: both directions fail closed.
func gatewayRefuses(hp string, local []string, strict bool) bool {
	if slices.Contains(local, hp) {
		return false
	}
	host, _, _ := net.SplitHostPort(hp)
	host = strings.TrimSuffix(host, ".") // localhost. is localhost
	ip, err := netip.ParseAddr(host)
	return strict || host == "localhost" || host == environment.HostGateway || err == nil && !public(ip.Unmap())
}

// public says ip is a public address, as the proxy's checkPublicAddress.
func public(ip netip.Addr) bool {
	return !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() &&
		!slices.ContainsFunc(specialPrefixes, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// specialPrefixes are the proxy's non-public ranges the netip methods miss.
var specialPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("64:ff9b::/96"),
}
