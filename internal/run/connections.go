package run

import (
	"slices"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// The project's connections (decision 2026-12-20-connection-credentials):
// the loop keeps the app's last list of them, stores the credentials the
// app hands over with the address each arrived with, deletes those the
// list no longer expects, and reports the ones it can serve.

// listed are the connections of a project block the runner takes: a name
// config.ConnectionName allows, each once, at most MaxMcpServers, so
// neither a keychain entry nor the report can go wrong on the app's word.
func listed(servers []cinderline.McpServer) []config.Connection {
	var out []config.Connection
	for _, s := range servers {
		if len(out) < cinderline.MaxMcpServers && config.ConnectionName.MatchString(s.Name) && slices.IndexFunc(out, named(s.Name)) < 0 {
			out = append(out, config.Connection(s))
		}
	}
	return out
}

func named(name string) func(config.Connection) bool {
	return func(c config.Connection) bool { return c.Name == name }
}

// served are the connections of the last list the runner can serve now:
// those that expect no credential, and those whose credential is stored
// for the address listed. Never nil.
// shortcut: one keychain read per credential connection per poll (an exec of
// `security` on macOS); cache it in the loop, cleared on renew, if projects
// come to list many.
func (l *loop) served() []cinderline.McpServer {
	out := []cinderline.McpServer{}
	for _, c := range l.connections {
		if c.Credential {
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
// without one, saves the list, then stores each hand-over of a connection
// the list expects a credential for, bound to the url and header it came
// with, and keeps its id for the next report. One stored before by this
// process is confirmed again, not stored again.
func (l *loop) takeConnections(servers []cinderline.McpServer, creds []cinderline.McpServerCredential) {
	p, key := l.p, l.p.Config.Key
	if l.handedOver == nil {
		l.handedOver = map[string]bool{}
	}
	for _, h := range creds {
		redact.Add("connection credential", h.Value) // as secrets labels it
	}
	next := listed(servers)
	for _, old := range l.connections {
		if i := slices.IndexFunc(next, named(old.Name)); i < 0 || old.Credential && !next[i].Credential {
			if err := p.Secrets.Delete(p.Config, secrets.Connection(old.Name)); err != nil {
				p.Log.Warn("connection's credential not deleted", "project", key, "connection", old.Name, "err", err)
				continue
			}
			p.Log.Info("connection's credential deleted: Cinderline no longer expects one", "project", key, "connection", old.Name)
		}
	}
	if !slices.Equal(next, l.connections) {
		l.connections = next
		if p.SaveConnections != nil {
			if err := p.SaveConnections(next); err != nil {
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
