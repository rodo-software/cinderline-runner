package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

var (
	projectA = config.Project{URL: "https://a.example.com", Key: "WEB"}
	projectB = config.Project{URL: "https://b.example.com", Key: "WEB"}
)

// The keyring mock replaces a global provider that cannot be restored, so
// this test must stay the first one in this file and no test may use t.Parallel.
func TestRealKeychain(t *testing.T) {
	user := fmt.Sprintf("test %d %d", os.Getpid(), time.Now().UnixNano())
	if err := keyring.Set(name.Name, user, "secret"); err != nil {
		t.Skipf("no usable keychain here: %v", err)
	}
	t.Cleanup(func() { keyring.Delete(name.Name, user) })
	got, err := keyring.Get(name.Name, user)
	if err != nil || got != "secret" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if err := keyring.Delete(name.Name, user); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get(name.Name, user); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("Get after Delete: %v, want ErrNotFound", err)
	}
}

func TestKeychainRoundTrip(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	store, err := s.Set(projectA, RunnerToken, "tok")
	if err != nil || store != Keychain {
		t.Fatalf("Set = %q, %v", store, err)
	}
	v, store, err := s.Get(projectA, RunnerToken)
	if err != nil || v != "tok" || store != Keychain {
		t.Fatalf("Get = %q, %q, %v", v, store, err)
	}
	if err := s.Delete(projectA, RunnerToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(projectA, RunnerToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: %v, want ErrNotFound", err)
	}
	if err := s.Delete(projectA, RunnerToken); err != nil {
		t.Fatalf("Delete of a missing secret: %v", err)
	}
}

func TestFallbackOnKeychainFailure(t *testing.T) {
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	dir := t.TempDir()
	s := New(dir)
	store, err := s.Set(projectA, GitToken, "git")
	if err != nil || store != File {
		t.Fatalf("Set = %q, %v", store, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil || len(m) != 1 {
		t.Fatalf("file = %s, %v", data, err)
	}
	for _, v := range m {
		if v != "git" {
			t.Fatalf("file holds %q", v)
		}
	}
	v, store, err := s.Get(projectA, GitToken)
	if err != nil || v != "git" || store != File {
		t.Fatalf("Get = %q, %q, %v", v, store, err)
	}
	if _, _, err := s.Get(projectA, RunnerToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of a missing secret with a failing keychain: %v, want ErrNotFound", err)
	}
	if err := s.Delete(projectA, GitToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(projectA, GitToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: %v, want ErrNotFound", err)
	}
}

// CLR-505: a keychain that fails may still hold the secret, so Delete says
// so; the file's copy goes all the same.
func TestDeleteReportsAFailingKeychain(t *testing.T) {
	locked := dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"}
	keyring.MockInitWithError(locked)
	s := New(t.TempDir())
	if store, err := s.Set(projectA, GitToken, "git"); err != nil || store != File {
		t.Fatalf("Set = %q, %v", store, err)
	}
	if err := s.Delete(projectA, GitToken); !errors.As(err, new(dbus.Error)) || !strings.Contains(err.Error(), "git-token of project WEB") {
		t.Errorf("Delete = %v, want the keychain's error and the secret's name", err)
	}
	if m, err := s.readFile(); err != nil || len(m) != 0 {
		t.Errorf("file after Delete = %v, %v", m, err)
	}
}

// CLR-564: a keychain that fails may hold the secret, so Get gives its error
// and not ErrNotFound; one the file holds is found all the same.
func TestGetReportsAFailingKeychain(t *testing.T) {
	keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked"})
	s := New(t.TempDir())
	if _, err := s.Set(projectA, GitToken, "git"); err != nil {
		t.Fatal(err)
	}
	if v, store, err := s.Get(projectA, GitToken); err != nil || v != "git" || store != File {
		t.Errorf("Get of one in the file = %q, %q, %v", v, store, err)
	}
	_, _, err := s.Get(projectA, RunnerToken)
	if errors.Is(err, ErrNotFound) || !errors.As(err, new(dbus.Error)) || !strings.Contains(err.Error(), "runner-token of project WEB") {
		t.Errorf("Get = %v, want the keychain's error and the secret's name", err)
	}
}

// Without a D-Bus session Linux has no keychain, so there is none to report;
// macOS and Windows always have one.
func TestDeleteWithoutASessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "none"))
	if c, err := dbus.SessionBus(); err == nil {
		c.Close() // the shared connection TestRealKeychain left open
	}
	keyring.MockInitWithError(errors.New("exit status 36"))
	err := New(t.TempDir()).Delete(projectA, GitToken)
	if reported := err != nil; reported != (runtime.GOOS != "linux") {
		t.Errorf("Delete = %v on %s", err, runtime.GOOS)
	}
}

// CLR-504: the daemon makes several Secrets on one state folder; writes through
// different ones at once all stay in the file.
func TestInstancesShareTheFileLock(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	dir := t.TempDir()
	const writes = 50
	var wg sync.WaitGroup
	for _, p := range []config.Project{projectA, projectB} {
		s := New(dir)
		wg.Go(func() {
			for i := range writes {
				if _, err := s.Set(p, ProviderKey(fmt.Sprint(i)), "v"); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	m, err := New(dir).readFile()
	if err != nil || len(m) != 2*writes {
		t.Fatalf("file holds %d secrets, %v, want %d", len(m), err, 2*writes)
	}
}

// CLR-565: the CLI and the daemon, two processes, write the file at once and
// every secret of both stays in it. The test runs itself as the processes.
func TestProcessesShareTheFile(t *testing.T) {
	const writes = 50
	if dir := os.Getenv("SECRETS_TEST_DIR"); dir != "" {
		keyring.MockInitWithError(errors.New("no secret service"))
		for i := range writes {
			if _, err := New(dir).Set(projectA, ProviderKey(os.Getenv("SECRETS_TEST_WHO")+fmt.Sprint(i)), "v"); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	dir := t.TempDir()
	var wg sync.WaitGroup
	for _, who := range []string{"cli", "daemon"} {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestProcessesShareTheFile$")
			cmd.Env = append(os.Environ(), "SECRETS_TEST_DIR="+dir, "SECRETS_TEST_WHO="+who)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v: %s", who, err, out)
			}
		})
	}
	wg.Wait()
	m, err := New(dir).readFile()
	if err != nil || len(m) != 2*writes {
		t.Fatalf("file holds %d secrets, %v, want %d", len(m), err, 2*writes)
	}
}

func TestFileSecretFoundAfterKeychainRecovers(t *testing.T) {
	keyring.MockInitWithError(errors.New("locked"))
	s := New(t.TempDir())
	if store, err := s.Set(projectA, OpenRouterKey, "or"); err != nil || store != File {
		t.Fatalf("Set = %q, %v", store, err)
	}
	keyring.MockInit()
	v, store, err := s.Get(projectA, OpenRouterKey)
	if err != nil || v != "or" || store != File {
		t.Fatalf("Get = %q, %q, %v", v, store, err)
	}
	// A later Set that reaches the keychain removes the file copy.
	if store, err := s.Set(projectA, OpenRouterKey, "or2"); err != nil || store != Keychain {
		t.Fatalf("Set = %q, %v", store, err)
	}
	m, err := s.readFile()
	if err != nil || len(m) != 0 {
		t.Fatalf("file after keychain Set = %v, %v", m, err)
	}
}

// CLR-601: a value stored while the keychain failed is newer than the one the
// keychain still holds, so it wins once the keychain is back.
func TestFileWinsOverAnOlderKeychainValue(t *testing.T) {
	keyring.MockInitWithError(errors.New("locked"))
	s := New(t.TempDir())
	if store, err := s.Set(projectA, GitToken, "new"); err != nil || store != File {
		t.Fatalf("Set = %q, %v", store, err)
	}
	keyring.MockInit()
	if err := keyring.Set(name.Name, entry(projectA, GitToken), "old"); err != nil {
		t.Fatal(err)
	}
	if v, store, err := s.Get(projectA, GitToken); err != nil || v != "new" || store != File {
		t.Errorf("Get = %q, %q, %v, want the file's", v, store, err)
	}
	// A file that cannot be read does not take the keychain's secrets away.
	if err := os.WriteFile(s.file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, store, err := s.Get(projectA, GitToken); err != nil || v != "old" || store != Keychain {
		t.Errorf("Get with an unreadable file = %q, %q, %v, want the keychain's", v, store, err)
	}
}

func TestFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix modes")
	}
	keyring.MockInitWithError(errors.New("no secret service"))
	dir := filepath.Join(t.TempDir(), "state")
	if _, err := New(dir).Set(projectA, RunnerToken, "tok"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "secrets.json"): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", path, got, want)
		}
	}
}

func TestProjectsWithSameKeyDoNotCollide(t *testing.T) {
	for _, fail := range []bool{false, true} {
		if fail {
			keyring.MockInitWithError(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
		} else {
			keyring.MockInit()
		}
		s := New(t.TempDir())
		if _, err := s.Set(projectA, RunnerToken, "a"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Get(projectB, RunnerToken); !errors.Is(err, ErrNotFound) {
			t.Fatalf("keychain failing=%v: B sees A's secret: %v", fail, err)
		}
		if _, err := s.Set(projectB, RunnerToken, "b"); err != nil {
			t.Fatal(err)
		}
		if v, _, _ := s.Get(projectA, RunnerToken); v != "a" {
			t.Fatalf("keychain failing=%v: A = %q, want a", fail, v)
		}
	}
}

func TestSizeLimit(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	if _, err := s.Set(projectA, AnthropicCredential, strings.Repeat("x", MaxSecretBytes)); err != nil {
		t.Fatalf("Set of %d bytes: %v", MaxSecretBytes, err)
	}
	_, err := s.Set(projectA, AnthropicCredential, strings.Repeat("x", MaxSecretBytes+1))
	if err == nil || !strings.Contains(err.Error(), "2560") || !strings.Contains(err.Error(), "2561") ||
		!strings.Contains(err.Error(), "Windows Credential Manager") || !strings.Contains(err.Error(), "WEB") {
		t.Fatalf("Set of %d bytes: %v", MaxSecretBytes+1, err)
	}
	if _, err := s.Set(projectA, AnthropicCredential, ""); err == nil {
		t.Fatal("Set of an empty value succeeded")
	}
}

func TestRepresentativeValuesFit(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	values := []struct {
		kind  Kind
		value string
	}{
		{AnthropicCredential, "sk-ant-api03-" + strings.Repeat("a", 108-len("sk-ant-api03-"))},
		{AnthropicCredential, "sk-ant-oat01-" + strings.Repeat("b", 400)},
		{OpenRouterKey, "sk-or-v1-" + strings.Repeat("c", 73-len("sk-or-v1-"))},
		{GitToken, strings.Repeat("d", 40)},
		{RunnerToken, strings.Repeat("e", 64)},
	}
	for _, c := range values {
		if _, err := s.Set(projectA, c.kind, c.value); err != nil {
			t.Fatalf("%s (%d bytes): %v", c.kind, len(c.value), err)
		}
		if v, _, err := s.Get(projectA, c.kind); err != nil || v != c.value {
			t.Fatalf("%s: Get = %q, %v", c.kind, v, err)
		}
	}
}

func TestCopyModelCredentials(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	for kind, v := range map[Kind]string{AnthropicCredential: "ant", OpenRouterKey: "or", OpenAIKey: "oa", GeminiKey: "gm", RunnerToken: "run"} {
		if _, err := s.Set(projectA, kind, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CopyModelCredentials(projectA, projectB); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[Kind]string{AnthropicCredential: "ant", OpenRouterKey: "or", OpenAIKey: "oa", GeminiKey: "gm"} {
		if v, _, err := s.Get(projectB, kind); err != nil || v != want {
			t.Errorf("B %s = %q, %v", kind, v, err)
		}
	}
	if _, _, err := s.Get(projectB, RunnerToken); !errors.Is(err, ErrNotFound) {
		t.Errorf("runner token copied: %v", err)
	}

	empty := config.Project{URL: "https://c.example.com", Key: "API"}
	if err := s.CopyModelCredentials(empty, projectB); !errors.Is(err, ErrNotFound) {
		t.Errorf("copy from a project without model credentials: %v, want ErrNotFound", err)
	}
}

// TestGetRegistersForRedaction: every kind has a marker label, and a value
// Get returns is redacted from then on (CSR-157).
func TestGetRegistersForRedaction(t *testing.T) {
	for _, k := range append([]Kind{RunnerToken, GitToken}, ModelCredentials...) {
		if labels[k] == "" {
			t.Errorf("no redaction label for %s", k)
		}
	}
	keyring.MockInit()
	s := New(t.TempDir())
	const v = "glpat-redactiontest-0123456789"
	if _, err := s.Set(projectA, GitToken, v); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(projectA, GitToken); err != nil {
		t.Fatal(err)
	}
	if got := redact.String("push https://x:" + v + "@host"); got != "push https://x:[redacted git token]@host" {
		t.Errorf("got %q", got)
	}
}

// CSR-97: one key in two workspaces on one URL keeps two sets of secrets.
func TestProjectsInTwoWorkspacesDoNotCollide(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	def := config.Project{URL: "https://a.example.com", Key: "WEB", Workspace: config.DefaultWorkspace}
	acme := config.Project{URL: "https://a.example.com", Key: "WEB", Workspace: "acme"}
	if _, err := s.Set(def, RunnerToken, "old"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(acme, RunnerToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("acme sees the other workspace's token: %v", err)
	}
}

// Decision 2026-11-17-local-model-providers: a provider's optional key is
// one secret for the whole runner, under Runner, never one of a project's
// kinds, and redacted as a provider key.
func TestProviderKey(t *testing.T) {
	if slices.ContainsFunc(Kinds(projectA), func(k Kind) bool { return strings.HasPrefix(string(k), "provider-key:") }) {
		t.Errorf("Kinds = %q, want no provider key", Kinds(projectA))
	}
	keyring.MockInit()
	s := New(t.TempDir())
	const v = "sk-local-redactiontest-0123456789"
	if _, err := s.Set(Runner, ProviderKey("cerebellum"), v); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Get(Runner, ProviderKey("cerebellum")); err != nil || got != v {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if _, _, err := s.Get(projectA, ProviderKey("cerebellum")); !errors.Is(err, ErrNotFound) {
		t.Errorf("a project sees the runner's key: %v", err)
	}
	if got := redact.String("key " + v); got != "key [redacted provider key]" {
		t.Errorf("got %q", got)
	}
}

// Decision 2026-12-16-provider-servers: a provider's first server keeps the
// provider's key; each other server has its own, by its base URL.
func TestServerKey(t *testing.T) {
	p := config.Provider{Name: "lan", BaseURL: "http://a:1/v1", More: []config.Server{{BaseURL: "http://b:1/v1"}}}
	if k := ServerKey(p, "http://a:1/v1"); k != ProviderKey("lan") {
		t.Errorf("first server's key %q, want the provider's", k)
	}
	b := ServerKey(p, "http://b:1/v1")
	if b == ProviderKey("lan") || strings.ContainsAny(string(b), " \t") {
		t.Errorf("second server's key %q", b)
	}
	if ks := ServerKeys(p); !slices.Equal(ks, []Kind{ProviderKey("lan"), b}) {
		t.Errorf("ServerKeys = %q", ks)
	}
}

// Decision 2026-12-20-connection-credentials: a connection's credential is
// one of its project's kinds, by name, and is returned only for the url and
// header it was stored with.
func TestConnectionCredential(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	p := projectA
	p.Connections = []config.Connection{{Name: "cms", URL: "https://cms.example/mcp", Credential: true}}
	if !slices.Contains(Kinds(p), Connection("cms")) {
		t.Errorf("Kinds = %q, want connection:cms", Kinds(p))
	}
	c := p.Connections[0]
	const v = "cms-redactiontest-0123456789"
	if _, err := s.SetConnection(p, c, v); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ConnectionCredential(p, c); err != nil || got != v {
		t.Fatalf("ConnectionCredential = %q, %v", got, err)
	}
	for _, other := range []config.Connection{
		{Name: "cms", URL: "https://evil.example/mcp", Credential: true},
		{Name: "cms", URL: c.URL, Header: "X-Api-Key", Credential: true},
		{Name: "crm", URL: c.URL, Credential: true},
	} {
		if got, err := s.ConnectionCredential(p, other); !errors.Is(err, ErrNotFound) || got != "" {
			t.Errorf("ConnectionCredential(%+v) = %q, %v, want ErrNotFound", other, got, err)
		}
	}
	if _, err := s.ConnectionCredential(projectB, c); !errors.Is(err, ErrNotFound) {
		t.Errorf("another project sees it: %v", err)
	}
	if got := redact.String("Bearer " + v); got != "Bearer [redacted connection credential]" {
		t.Errorf("got %q", got)
	}
}

// A connection's credential read back by a later process, as Get does for
// ListKeys and rename, is redacted itself, not only the entry that holds it.
func TestConnectionGetRegistersTheCredential(t *testing.T) {
	keyring.MockInit()
	s := New(t.TempDir())
	const v = "cms-readback-redactiontest-0123456789"
	if _, err := s.Set(projectA, Connection("cms"), `{"url":"https://cms.example/mcp","value":"`+v+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(projectA, Connection("cms")); err != nil {
		t.Fatal(err)
	}
	if got := redact.String("x " + v); got != "x [redacted connection credential]" {
		t.Errorf("got %q", got)
	}
}
