package manage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// KeyInfo is one secret a project may hold: its name, as `key` takes it,
// and whether and where it is stored, never its value.
type KeyInfo struct {
	Kind string `json:"kind"`
	Set  bool   `json:"set"`
	// SignIn: the value is a Claude `setup-token` token, which is a sign-in,
	// not a key (decision 2026-12-14-key-and-sign-in-at-once); or, of a
	// connection:NAME, the app expects a sign-in there, held only when Set
	// (decision 2026-12-22-connection-sign-in).
	SignIn bool          `json:"sign_in,omitempty"`
	Store  secrets.Store `json:"-"` // for the CLI's list only
}

// keyName is k as `key` names it: a client for a model credential, else the kind.
func keyName(k secrets.Kind) string {
	for c, ck := range secrets.ClientKeys {
		if ck == k {
			return c
		}
	}
	return string(k)
}

// KeyKind is the kind of secret `key` name sets: runner-token, git-token,
// a client's model key (decision 2026-11-10-model-keys) or
// connection:NAME, a connection's credential (decision
// 2026-12-20-connection-credentials); DeleteKey takes its sign-in with it.
func KeyKind(name string) (secrets.Kind, error) {
	if k := secrets.Kind(name); k == secrets.RunnerToken || k == secrets.GitToken {
		return k, nil
	}
	if k, ok := secrets.ClientKeys[name]; ok {
		return k, nil
	}
	if n, ok := strings.CutPrefix(name, connectionKey); ok && config.ConnectionName.MatchString(n) {
		return secrets.Connection(n), nil
	}
	return "", Refused{fmt.Errorf("unknown key %q; use %s, %s, claude, opencode, codex, gemini, vibe or %sNAME", name, secrets.RunnerToken, secrets.GitToken, connectionKey)}
}

// connectionKey starts the name `key` gives a connection's credential.
const connectionKey = "connection:"

// Connection is p's connection that `key` key, connection:NAME, sets the
// credential of: the one the app's project block listed last, with its
// address, which the credential is bound to. It refuses while the app lists
// none of that name, or lists it without a credential or with a sign-in,
// which is made in Cinderline; c is then still the one listed. ok is false
// when key is no connection's.
func Connection(p config.Project, key string) (c config.Connection, ok bool, err error) {
	n, ok := strings.CutPrefix(key, connectionKey)
	if !ok {
		return c, false, nil
	}
	i := slices.IndexFunc(p.Connections, func(c config.Connection) bool { return c.Name == n })
	if i < 0 {
		return c, true, Refused{fmt.Errorf("the app lists no connection %s for %s; add it there first and let the runner poll once", n, p.Key)}
	}
	if c = p.Connections[i]; c.SignIn {
		return c, true, Refused{fmt.Errorf("the connection %s of %s uses a sign-in, not a key: sign in at the connection in Cinderline", n, p.Key)}
	}
	if !c.Credential {
		return c, true, Refused{fmt.Errorf("the app lists the connection %s of %s without a credential; choose one there first", n, p.Key)}
	}
	return c, true, nil
}

// FindProject is config.json's project whose ID is id.
func FindProject(paths config.Paths, id string) (config.Project, error) {
	cfg, err := Load(paths)
	if err != nil {
		return config.Project{}, err
	}
	p, _, err := findProject(cfg, id)
	return p, err
}

// keyOwner is who holds the secret kind: p, or the runner with the zero
// project for provider:NAME (decision 2026-11-17-local-model-providers) and
// for a client's model key (decision 2026-11-30-runner-wide-credentials).
func keyOwner(paths config.Paths, p config.Project, kind string) (config.Project, secrets.Kind, error) {
	pr, ok := strings.CutPrefix(kind, "provider:")
	if !ok {
		if k, ok := secrets.ClientKeys[kind]; ok && p.Key == "" {
			return secrets.Runner, k, nil
		}
		if p.Key == "" {
			return config.Project{}, "", Refused{errors.New("the key " + kind + " needs a project")}
		}
		k, err := KeyKind(kind)
		return p, k, err
	}
	if p.Key != "" {
		return config.Project{}, "", Refused{fmt.Errorf("the key of a provider belongs to no project, not %s", p.Key)}
	}
	cfg, err := Load(paths)
	if err != nil {
		return config.Project{}, "", err
	}
	// provider:NAME@URL is the key of NAME's server at URL (decision 2026-12-16-provider-servers).
	pr, url, onServer := strings.Cut(pr, "@")
	j, err := findProvider(cfg, pr)
	if err != nil {
		return config.Project{}, "", err
	}
	if !onServer {
		return secrets.Runner, secrets.ProviderKey(pr), nil
	}
	if _, err := findServer(cfg, j, url); err != nil {
		return config.Project{}, "", err
	}
	return secrets.Runner, secrets.ServerKey(cfg.Providers[j], url), nil
}

// ListKeys says which of p's secrets are set: its runner and git token (none
// without a repository), each client's model key, each extra repository's
// token and each connection's credential or sign-in. With the zero p, the
// runner's: each client's model key.
func ListKeys(sec *secrets.Secrets, p config.Project) ([]KeyInfo, error) {
	// A sign-in shows as its connection:NAME, not by the entries that hold it.
	kinds := slices.DeleteFunc(secrets.Kinds(p), secrets.Kind.OfSignIn)
	if !p.HasRepository() {
		kinds = slices.DeleteFunc(kinds, func(k secrets.Kind) bool { return k == secrets.GitToken }) // it has none
	}
	if p.Key == "" {
		p, kinds = secrets.Runner, secrets.ModelCredentials
	}
	var out []KeyInfo
	for _, k := range kinds {
		v, store, err := sec.Get(p, k)
		c, ok, cerr := Connection(p, keyName(k))
		if c.SignIn {
			_, store, err = sec.SignIn(p, c)
		}
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return nil, err
		}
		set := err == nil
		if ok && set && !c.SignIn {
			// One stored for another address is no credential for this one.
			_, gerr := sec.ConnectionCredential(p, c)
			set = cerr == nil && gerr == nil
		}
		out = append(out, KeyInfo{Kind: keyName(k), Set: set, SignIn: c.SignIn || k == secrets.AnthropicCredential && client.ClaudeOAuth(v), Store: store})
	}
	return out, nil
}

// SetKey stores value as p's secret kind, or with the zero p as the
// runner's key of provider:NAME or of a client, and returns where it went. A runner token is first checked
// against p's instance, with this build's version; nothing else is
// checked. A model key sits beside a client's sign-in, which a later login
// leaves too (decision 2026-12-14-key-and-sign-in-at-once). No error holds the value.
func SetKey(ctx context.Context, paths config.Paths, sec *secrets.Secrets, version string, p config.Project, kind, value string) (secrets.Store, error) {
	owner, k, err := keyOwner(paths, p, kind)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", Refused{errors.New("empty value; nothing was stored")}
	}
	if k == secrets.RunnerToken {
		proj, err := TokenProject(ctx, owner, value, version, "")
		if err != nil {
			return "", err
		}
		if proj.Key != owner.Key || proj.WorkspaceSlug() != owner.Workspace {
			return "", Refused{fmt.Errorf("this runner token is for %s in workspace %s, not %s in %s", proj.Key, proj.WorkspaceSlug(), owner.Key, owner.Workspace)}
		}
	}
	if c, ok, err := Connection(owner, kind); ok {
		if err != nil {
			return "", err
		}
		return sec.SetConnection(owner, c, value)
	}
	if err := NewCredential(paths, p, kind); err != nil {
		return "", fmt.Errorf("nothing was stored: %w", err)
	}
	return sec.Set(owner, k, value)
}

// DeleteKey deletes p's secret kind, or with the zero p the runner's key
// of provider:NAME or of a client; one that is not stored is no error.
// connection:NAME deletes the connection's credential and its sign-in,
// whatever the app lists.
func DeleteKey(paths config.Paths, sec *secrets.Secrets, p config.Project, kind string) error {
	owner, k, err := keyOwner(paths, p, kind)
	if err != nil {
		return err
	}
	if err := NewCredential(paths, p, kind); err != nil {
		return fmt.Errorf("nothing was deleted: %w", err)
	}
	err = sec.Delete(owner, k)
	if n, ok := strings.CutPrefix(kind, connectionKey); ok {
		err = errors.Join(err, sec.DeleteSignIn(owner, n))
	}
	return err
}

// NewCredential forgets the subscription windows last seen for p's
// sign-in, or with the zero p the runner's, when client has limits
// (config.LimitClients): its new key or sign-in, or none, may be another
// subscription (CLR-384).
func NewCredential(paths config.Paths, p config.Project, client string) error {
	if !slices.Contains(config.LimitClients, client) {
		return nil
	}
	if err := run.ForgetWindows(paths.State, client, p); err != nil {
		return fmt.Errorf("the subscription windows last seen were not forgotten: %w", err)
	}
	return nil
}

// TokenProject asks p's instance which project runner token v is for. A
// token the instance refuses is Refused, one in use Refused with
// ErrTokenInUse; no error holds v. While a runner is online with v, the app
// answers only that runner's instance id; empty sends none (decision
// 2026-12-05-one-active-runner).
func TokenProject(ctx context.Context, p config.Project, v, version, instance string) (cinderline.Project, error) {
	c := cinderline.New(p.URL, v, version)
	c.Instance = instance
	proj, err := c.Project(ctx)
	var apiErr *cinderline.APIError
	if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
		return proj, Refused{errors.New("the instance rejected this runner token")}
	}
	if cinderline.AnotherInstance(err) {
		return proj, Refused{ErrTokenInUse}
	}
	if err != nil {
		msg := err.Error()
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "[redacted runner token]") // an app could echo it
		}
		return proj, fmt.Errorf("%s could not be reached: %s", p.URL, msg)
	}
	return proj, nil
}
