// Package secrets holds the projects' and the runner's secrets on this machine: the OS
// keychain through go-keyring, with a 0600 file in the state folder where
// the keychain fails (decision 2026-11-05-go-keyring). Nothing else reads secrets.
package secrets

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// Kind is the kind of secret a project holds.
type Kind string

const (
	RunnerToken Kind = "runner-token"
	GitToken    Kind = "git-token"
	// AnthropicCredential is an API key or a `claude setup-token` token; the package does not tell them apart.
	AnthropicCredential Kind = "anthropic"
	OpenRouterKey       Kind = "openrouter"
	// OpenAIKey is an OpenAI API key, for Codex.
	OpenAIKey Kind = "openai"
	// GeminiKey is a Gemini API key or a Vertex AI express-mode key, for Gemini CLI.
	GeminiKey Kind = "gemini"
	// MistralKey is a Mistral API key, for Mistral Vibe.
	MistralKey Kind = "mistral"
	// SetupCode is the runner's setup code, held under Runner with the
	// app's address and its end as one JSON value (decision
	// 2026-12-21-setup-window); internal/manage reads and writes it.
	SetupCode Kind = "setup-code"
)

// ExtraGitToken is the kind of an extra repository's git token: one per URL,
// so a token only ever goes to the URL it was added with (CSR-160). Config
// has checked the URL holds no whitespace, as entry needs.
func ExtraGitToken(repoURL string) Kind { return Kind("git-token:" + repoURL) }

// ProviderKey is the kind of a model provider's optional API key, one per
// provider name, held under Runner (decision 2026-11-17-local-model-providers).
func ProviderKey(provider string) Kind { return Kind("provider-key:" + provider) }

// ServerKey is the kind of the key of p's server at baseURL: the provider's
// for its first server, which an existing provider's key stays, and one per
// base URL for each other (decision 2026-12-16-provider-servers). Config has
// checked the URL holds no whitespace, as entry needs.
func ServerKey(p config.Provider, baseURL string) Kind {
	if baseURL == p.BaseURL {
		return ProviderKey(p.Name)
	}
	return Kind("provider-key:" + p.Name + "@" + baseURL)
}

// ServerKeys are the kinds of the keys of all p's servers, for removing them.
func ServerKeys(p config.Provider) []Kind {
	var ks []Kind
	for _, s := range p.Servers() {
		ks = append(ks, ServerKey(p, s.BaseURL))
	}
	return ks
}

// Connection is the kind of the credential of a project's connection name,
// one per name, held with the address it was stored for (decision
// 2026-12-20-connection-credentials). config.ConnectionName has checked name.
func Connection(name string) Kind { return Kind(connectionPrefix + name) }

const connectionPrefix = "connection:"

// connectionValue is what the keychain holds for a Connection kind: the
// credential and the address it arrived with, in one entry, so neither
// changes without the other.
type connectionValue struct {
	URL    string `json:"url"`
	Header string `json:"header,omitempty"`
	Value  string `json:"value"`
}

// Runner is the owner of the runner's own secrets, which belong to no
// project: the providers' keys and the clients' model keys for every
// project without its own (decision 2026-11-30-runner-wide-credentials). Its empty URL keeps its entries apart from
// every project's, whose URL config requires.
var Runner = config.Project{Key: name.Name, Workspace: config.DefaultWorkspace}

// Kinds are all the kinds of secret p may hold, for removing them.
func Kinds(p config.Project) []Kind {
	ks := []Kind{RunnerToken, GitToken, AnthropicCredential, OpenRouterKey, OpenAIKey, GeminiKey, MistralKey}
	for _, r := range p.ExtraRepositories {
		ks = append(ks, ExtraGitToken(r.URL))
	}
	for _, c := range p.Connections {
		ks = append(append(ks, Connection(c.Name)), signInKinds(c.Name)...)
	}
	return ks
}

// ClientKeys is the model credential each agent client runs with.
var ClientKeys = map[string]Kind{"claude": AnthropicCredential, "codex": OpenAIKey, "opencode": OpenRouterKey, "gemini": GeminiKey, "vibe": MistralKey}

// ModelCredentials are the clients' model keys: those CopyModelCredentials
// copies, and those the runner may hold for every project without its own
// (decision 2026-11-30-runner-wide-credentials).
var ModelCredentials = []Kind{AnthropicCredential, OpenRouterKey, OpenAIKey, GeminiKey, MistralKey}

// Store says where a secret was found or written.
type Store string

const (
	Keychain Store = "keychain"
	File     Store = "file"
)

// MaxSecretBytes is the Windows Credential Manager cap on a secret. It holds on
// every OS so a secret that works on one machine works on all.
const MaxSecretBytes = 2560

// ErrNotFound means neither the keychain nor the fallback file holds the secret.
var ErrNotFound = errors.New("secret not found")

// Secrets reads and writes secrets. Safe for concurrent use.
type Secrets struct {
	file string
}

// mu guards the fallback file within this process. It is the package's, not
// one per Secrets: the daemon makes several on one file (CLR-504). Other
// processes are held back by the file's own lock, in updateFile.
var mu sync.Mutex

// New returns the secrets of this machine with the fallback file in stateDir.
func New(stateDir string) *Secrets {
	return &Secrets{file: filepath.Join(stateDir, "secrets.json")}
}

// entry is the keychain user and the file key. A project ID has no
// whitespace and a kind no space, so the URL last keeps it unambiguous.
func entry(p config.Project, k Kind) string {
	return string(k) + " " + p.ID() + " " + p.StoredAt()
}

// Get returns the secret and the store that held it. ErrNotFound means it is
// not there; when the file does not hold it either, a keychain that failed is
// an error of its own, as it may hold the secret (notHeld, CLR-564).
// Every value it returns is registered with redact, so it never leaves the
// runner in a log line, comment or pull request (CSR-157).
func (s *Secrets) Get(p config.Project, k Kind) (string, Store, error) {
	v, st, err := s.get(p, k)
	if err == nil {
		redact.Add(label(k), v)
		var c connectionValue
		if strings.HasPrefix(string(k), connectionPrefix) && json.Unmarshal([]byte(v), &c) == nil {
			redact.Add(label(k), c.Value)
		}
		var e signInEntry
		if strings.HasPrefix(string(k), signInPrefix+":") && json.Unmarshal([]byte(v), &e) == nil {
			e.redact()
		}
	}
	return v, st, err
}

// SetConnection stores value as the credential of p's connection c.Name,
// bound to c's URL and Header, and registers it with redact.
func (s *Secrets) SetConnection(p config.Project, c config.Connection, value string) (Store, error) {
	k := Connection(c.Name)
	if value == "" {
		return "", fmt.Errorf("%s of project %s at %s: empty value", k, p.Key, p.URL)
	}
	redact.Add(label(k), value)
	b, err := json.Marshal(connectionValue{c.URL, c.Header, value})
	if err != nil {
		return "", err
	}
	return s.Set(p, k, string(b))
}

// ConnectionCredential is the credential of p's connection c.Name, only
// when it was stored for exactly c's URL and Header: one stored for another
// address is ErrNotFound, so it never goes anywhere else (decision
// 2026-12-20-connection-credentials).
func (s *Secrets) ConnectionCredential(p config.Project, c config.Connection) (string, error) {
	k := Connection(c.Name)
	v, _, err := s.Get(p, k)
	if err != nil {
		return "", err
	}
	var cv connectionValue
	if err := json.Unmarshal([]byte(v), &cv); err != nil || cv.Value == "" {
		return "", fmt.Errorf("%s of project %s at %s is not a connection's credential: %w", k, p.Key, p.URL, ErrNotFound)
	}
	if cv.URL != c.URL || cv.Header != c.Header {
		return "", fmt.Errorf("%s of project %s at %s was stored for another address: %w", k, p.Key, p.URL, ErrNotFound)
	}
	return cv.Value, nil
}

// labels name each kind in the redaction marker, e.g. [redacted git token].
var labels = map[Kind]string{
	RunnerToken: "runner token", GitToken: "git token",
	AnthropicCredential: "anthropic key", OpenRouterKey: "openrouter key", OpenAIKey: "openai key", GeminiKey: "gemini key", MistralKey: "mistral key",
	SetupCode: "setup code",
}

// label is the kind's redaction label; extra repositories' tokens and
// providers' keys have no fixed kind.
func label(k Kind) string {
	if strings.HasPrefix(string(k), "provider-key:") {
		return "provider key"
	}
	if strings.HasPrefix(string(k), connectionPrefix) {
		return "connection credential"
	}
	if k.OfSignIn() {
		return signInLabel
	}
	return cmp.Or(labels[k], "git token")
}

func (s *Secrets) get(p config.Project, k Kind) (string, Store, error) {
	// The file first: Set writes there only when the keychain fails, which may
	// leave an older value in the keychain (CLR-601).
	mu.Lock()
	m, err := s.readFile()
	mu.Unlock()
	if v, ok := m[entry(p, k)]; ok {
		return v, File, nil
	}
	v, kerr := keyring.Get(name.Name, entry(p, k))
	if kerr == nil {
		return v, Keychain, nil // also when the file cannot be read: one bad file must not take every secret away
	}
	if err != nil {
		return "", "", err
	}
	if !notHeld(kerr) {
		return "", "", fmt.Errorf("reading %s of project %s at %s from the keychain: %w", k, p.Key, p.URL, kerr)
	}
	return "", "", fmt.Errorf("%s of project %s at %s: %w", k, p.Key, p.URL, ErrNotFound)
}

// Set stores the secret in the keychain, or in the fallback file when the
// keychain fails. Keychain with an error means it is stored there, but the
// file may still hold an older copy, which Get then returns.
func (s *Secrets) Set(p config.Project, k Kind, value string) (Store, error) {
	if value == "" {
		return "", fmt.Errorf("%s of project %s at %s: empty value", k, p.Key, p.URL)
	}
	if len(value) > MaxSecretBytes {
		return "", fmt.Errorf("%s of project %s at %s is %d bytes; the limit is %d, the Windows Credential Manager cap, on every OS",
			k, p.Key, p.URL, len(value), MaxSecretBytes)
	}
	e := entry(p, k)
	kerr := keyring.Set(name.Name, e, value)
	mu.Lock()
	defer mu.Unlock()
	if kerr == nil {
		// Remove an older file copy: Get would return it.
		if err := s.updateFile(func(m map[string]string) bool { _, ok := m[e]; delete(m, e); return ok }); err != nil {
			return Keychain, fmt.Errorf("stored %s in the keychain but could not remove its old copy from %s, which is read first: %w", k, s.file, err)
		}
		return Keychain, nil
	}
	if err := s.updateFile(func(m map[string]string) bool { m[e] = value; return true }); err != nil {
		return "", fmt.Errorf("storing %s of project %s at %s: keychain: %v; fallback file: %w", k, p.Key, p.URL, kerr, err)
	}
	return File, nil
}

// Delete removes the secret from both stores. A missing secret is not an
// error, nor is a machine without a keychain; any other keychain error is
// returned, as the secret may still be there (decision
// 2026-12-22-keychain-delete-errors). The file's copy is removed either way.
func (s *Secrets) Delete(p config.Project, k Kind) error {
	e := entry(p, k)
	kerr := keyring.Delete(name.Name, e)
	if notHeld(kerr) {
		kerr = nil
	}
	if kerr != nil {
		kerr = fmt.Errorf("deleting %s of project %s at %s from the keychain: %w", k, p.Key, p.URL, kerr)
	}
	mu.Lock()
	defer mu.Unlock()
	return errors.Join(kerr, s.updateFile(func(m map[string]string) bool { _, ok := m[e]; delete(m, e); return ok }))
}

// notHeld says the keychain's error err means it does not hold the secret:
// it says so, or there is none. After any other error it may hold it
// (decision 2026-12-22-keychain-delete-errors, for reads too since CLR-564).
func notHeld(err error) bool { return errors.Is(err, keyring.ErrNotFound) || noKeychain(err) }

// noKeychain says the keychain's error err means this machine has none, as
// a Linux server: no Secret Service on the D-Bus session, or no session. An
// error reply of the bus itself proves there is a session.
func noKeychain(err error) bool {
	var reply dbus.Error
	if errors.As(err, &reply) {
		return reply.Name == "org.freedesktop.DBus.Error.ServiceUnknown"
	}
	if err == nil || runtime.GOOS != "linux" {
		return false
	}
	_, err = dbus.SessionBus() // the connection go-keyring shares
	return err != nil
}

// CopyModelCredentials sets on to every model credential from holds. Runner
// and git tokens are never copied. It returns ErrNotFound when from has none.
func (s *Secrets) CopyModelCredentials(from, to config.Project) error {
	copied := false
	for _, k := range ModelCredentials {
		v, _, err := s.Get(from, k)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := s.Set(to, k, v); err != nil {
			return err
		}
		copied = true
	}
	if !copied {
		return fmt.Errorf("no model credential on project %s at %s: %w", from.Key, from.URL, ErrNotFound)
	}
	return nil
}

// readFile returns the fallback file's entries; a missing file is empty. Callers hold mu.
func (s *Secrets) readFile() (map[string]string, error) {
	data, err := os.ReadFile(s.file)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", s.file, err)
	}
	return m, nil
}

// updateFile applies change to the fallback file and writes it back when change
// reports a change, under the file's lock. Callers hold mu.
func (s *Secrets) updateFile(change func(map[string]string) bool) error {
	unlock, err := config.LockWrites(s.file)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := s.readFile()
	if err != nil || !change(m) {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(s.file, append(data, '\n'))
}
