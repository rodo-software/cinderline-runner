package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// vendors is a fake of the six vendors' release channels.
type vendors struct {
	claude, opencode, codex, gemini, vibe, agy string // the latest of each, Claude Code's stable
	claudeLatest                               string // Claude Code's latest channel; "": not found
	missing                                    string // a part of the paths that answer 404; "": none
	mu                                         sync.Mutex
	paths                                      []string
}

// version is v's release of client.
func (v *vendors) version(client string) string {
	return map[string]string{"agy": v.agy, "claude": v.claude, "codex": v.codex, "gemini": v.gemini, "opencode": v.opencode, "vibe": v.vibe}[client]
}

func hex64(c string) string { return strings.Repeat(c, 64) }
func sri(c string) string   { return "sha512-" + strings.Repeat(c, 86) + "==" }

// serveVendors points the release channels at v for the test.
func serveVendors(t *testing.T, v *vendors) *http.Client {
	t.Helper()
	npm := func(w http.ResponseWriter, ver, latest string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"version": map[bool]string{true: latest, false: ver}[ver == "latest"], "dist": map[string]string{"integrity": sri("n")}})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		v.paths = append(v.paths, r.URL.Path)
		v.mu.Unlock()
		p := r.URL.Path
		switch {
		case v.missing != "" && strings.Contains(p, v.missing):
			http.NotFound(w, r)
		case p == "/claude/stable":
			_, _ = io.WriteString(w, v.claude+"\n")
		case p == "/claude/latest" && v.claudeLatest != "":
			_, _ = io.WriteString(w, v.claudeLatest+"\n")
		case strings.HasPrefix(p, "/claude/") && strings.HasSuffix(p, "/manifest.json"):
			ver := strings.TrimSuffix(strings.TrimPrefix(p, "/claude/"), "/manifest.json")
			pl := map[string]any{}
			for _, x := range platforms {
				pl[x] = map[string]string{"checksum": hex64("c")}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": ver, "platforms": pl})
		case strings.HasPrefix(p, "/npm/opencode-linux-"):
			npm(w, p[strings.LastIndex(p, "/")+1:], v.opencode)
		case strings.HasPrefix(p, "/npm/@google/gemini-cli/"):
			npm(w, p[strings.LastIndex(p, "/")+1:], v.gemini)
		case strings.HasPrefix(p, "/pypi/"):
			servePyPI(w, r, v.vibe)
		case strings.HasPrefix(p, "/agy/manifests/"):
			name := strings.TrimSuffix(strings.TrimPrefix(p, "/agy/manifests/"), ".json")
			for pl, g := range agyPlatforms {
				if g.manifest == name {
					_ = json.NewEncoder(w).Encode(map[string]string{"version": v.agy, "url": agyURL(v.agy, "42", pl), "sha512": strings.Repeat("ab", 64)})
					return
				}
			}
			http.NotFound(w, r)
		case strings.HasPrefix(p, "/gh/repos/openai/codex/releases/"):
			tag := "rust-v" + v.codex
			if t, ok := strings.CutPrefix(p, "/gh/repos/openai/codex/releases/tags/"); ok {
				tag = t
			}
			var assets []map[string]string
			for _, target := range codexTargets {
				for _, n := range []string{"codex-", "codex-code-mode-host-"} {
					assets = append(assets, map[string]string{"name": n + target + ".tar.gz", "digest": "sha256:" + hex64("d")})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "assets": assets})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oc, on, og, op, oa := claudeReleases, npmRegistry, githubAPI, pypi, agyManifests
	claudeReleases, npmRegistry, githubAPI, pypi, agyManifests = srv.URL+"/claude", srv.URL+"/npm", srv.URL+"/gh", srv.URL+"/pypi", srv.URL+"/agy/manifests"
	forgetVibe(t)
	t.Cleanup(func() { claudeReleases, npmRegistry, githubAPI, pypi, agyManifests = oc, on, og, op, oa })
	return srv.Client()
}

// forgetVibe empties resolveVibe's cache for the test and after it.
func forgetVibe(t *testing.T) {
	vibeCache.version, vibeCache.wheels = "", nil
	t.Cleanup(func() { vibeCache.version, vibeCache.wheels = "", nil })
}

// fakeWheels are the fake PyPI's packages: Vibe's two requirements that
// apply, one for another platform, and their wheel files.
var fakeWheels = map[string][]string{
	"mistral-vibe": {"mistral_vibe-V-cp312-abi3-manylinux_2_28_x86_64.whl", "mistral_vibe-V-cp312-abi3-manylinux_2_28_aarch64.whl", "mistral_vibe-V-cp312-abi3-win_amd64.whl"},
	"pure":         {"pure-1.0-py3-none-any.whl"},
	"native": {"native-2.0-cp313-cp313-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "native-2.0-cp314-cp314-manylinux_2_17_x86_64.manylinux2014_x86_64.whl",
		"native-2.0-cp314-cp314-musllinux_1_2_aarch64.whl", "native-2.0-cp314-cp314-manylinux_2_28_aarch64.whl", "native-2.0-cp314-cp314-manylinux2014_aarch64.whl"},
}

// servePyPI answers PyPI's JSON of a release of the fake packages; a
// wheel's hash is all e.
func servePyPI(w http.ResponseWriter, r *http.Request, latest string) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/pypi/"), "/"), "/")
	name, ver := parts[0], latest
	if len(parts) == 3 {
		ver = parts[1]
	}
	files, ok := fakeWheels[name]
	if !ok || ver == "" {
		http.NotFound(w, r)
		return
	}
	var urls []map[string]any
	for _, f := range files {
		f = strings.Replace(f, "-V-", "-"+ver+"-", 1)
		urls = append(urls, map[string]any{"filename": f, "url": "https://files.pythonhosted.org/packages/ab/cd/" + f, "digests": map[string]string{"sha256": hex64("e")}})
	}
	var reqs []string
	if name == "mistral-vibe" {
		reqs = []string{"pure==1.0", `native==2.0; platform_python_implementation == "CPython"`, `pywin==1.0; sys_platform == "win32"`}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"info": map[string]any{"version": ver, "requires_dist": reqs}, "urls": urls})
}

func TestResolveLatest(t *testing.T) {
	v := &vendors{claude: "2.1.326", opencode: "1.19.6", codex: "0.172.0", gemini: "0.71.1", vibe: "3.2.1", agy: "1.5.30"}
	got, unread, err := Resolve(context.Background(), serveVendors(t, v), nil)
	if err != nil || len(unread) > 0 {
		t.Fatal(err, unread)
	}
	if got.Claude != "2.1.326" || got.OpenCode != "1.19.6" || got.Codex != "0.172.0" || got.Gemini != "0.71.1" {
		t.Fatalf("resolved %s", got)
	}
	if got.ClaudeSHA256["linux-arm64-musl"] != hex64("c") || got.OpenCodeSRI["linux-x64"] != sri("n") ||
		got.CodexSHA256["arm64"] != hex64("d") || got.CodexHostSHA256["amd64"] != hex64("d") || got.GeminiSRI != sri("n") {
		t.Fatalf("hashes %+v", got)
	}
	if got.Vibe != "3.2.1" || len(got.VibeWheels["amd64"]) != 3 || len(got.VibeWheels["arm64"]) != 3 {
		t.Fatalf("vibe %s %v", got.Vibe, got.VibeWheels)
	}
	// Google's hex SHA-512 becomes the integrity Download checks.
	if got.Agy != "1.5.30" || got.AgyBuild != "42" || got.AgySRI["linux-arm64-musl"] != "sha512-"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xab}, 64)) {
		t.Fatalf("agy %s %s %v", got.Agy, got.AgyBuild, got.AgySRI)
	}
	// Willem chose Claude Code's stable channel, not latest (CLR-317).
	if !slices.Contains(v.paths, "/claude/stable") || !slices.Contains(v.paths, "/gh/repos/openai/codex/releases/latest") {
		t.Fatalf("asked %v", v.paths)
	}
	s, err := got.set("arm64", true)
	if err != nil || !strings.Contains(s.ClaudeURL, "/2.1.326/linux-arm64-musl/claude") || !strings.Contains(s.CodexURL, "rust-v0.172.0/") ||
		!strings.HasSuffix(s.OpenCodeURL, "opencode-linux-arm64-musl-1.19.6.tgz") || !strings.HasSuffix(s.GeminiURL, "gemini-cli-0.71.1.tgz") ||
		s.AgyURL != "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.30-42/linux-arm-musl/cli_linux_arm64_musl.tar.gz" {
		t.Fatalf("set %+v, %v", s, err)
	}
}

// A pin holds its client at that version, asked by version, not by channel.
func TestResolvePins(t *testing.T) {
	v := &vendors{claude: "2.1.326", opencode: "1.19.6", codex: "0.172.0", gemini: "0.71.1", vibe: "3.2.1", agy: "1.5.30"}
	pins := map[string]string{"claude": "2.1.316", "opencode": "1.19.5", "codex": "0.167.0", "gemini": "0.67.0", "vibe": "3.1.5"}
	got, unread, err := Resolve(context.Background(), serveVendors(t, v), pins)
	if err != nil || len(unread) > 0 {
		t.Fatal(err, unread)
	}
	if got.Claude != "2.1.316" || got.OpenCode != "1.19.5" || got.Codex != "0.167.0" || got.Gemini != "0.67.0" || got.Vibe != "3.1.5" {
		t.Fatalf("resolved %s", got)
	}
	for _, p := range v.paths {
		if strings.HasSuffix(p, "/stable") || strings.HasSuffix(p, "/latest") || p == "/pypi/mistral-vibe/json" {
			t.Fatalf("asked a channel with every client pinned: %v", v.paths)
		}
	}
}

// What a vendor answers becomes part of a URL and a volume: an odd version
// or a missing hash is refused, for that client alone, and a bad pin whole.
func TestResolveRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		v      *vendors
		pins   map[string]string
		unread string // the client refused; "": the pins are
	}{
		{"claude version with a path", &vendors{claude: "../../x", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5.30"}, nil, "claude"},
		{"codex not a version", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0?x=1", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5.30"}, nil, "codex"},
		{"gemini empty", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "", vibe: "1.0.0", agy: "1.5.30"}, nil, "gemini"},
		{"vibe not on PyPI", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", agy: "1.0.0"}, nil, "vibe"},
		{"vibe not a version", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0/../x", agy: "1.5.30"}, nil, "vibe"},
		{"pin of no client", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5.30"}, map[string]string{"cursor": "1.0.0"}, ""},
		{"pin not a version", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5.30"}, map[string]string{"claude": "1.0.0/../x"}, ""},
		// Google's manifests name only the latest release.
		{"pin of agy", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5.30"}, map[string]string{"agy": "1.5.26"}, ""},
		{"agy not a version", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0", agy: "1.5/../x"}, nil, "agy"},
		{"agy not in the manifests", &vendors{claude: "1.0.0", opencode: "1.0.0", codex: "1.0.0", gemini: "1.0.0", vibe: "1.0.0"}, nil, "agy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, unread, err := Resolve(context.Background(), serveVendors(t, tc.v), tc.pins)
			if tc.unread == "" {
				if err == nil {
					t.Fatalf("accepted %s", got)
				}
				return
			}
			if err != nil || len(unread) != 1 || unread[tc.unread] == nil || got.Version(tc.unread) != "" {
				t.Fatalf("got %s, unread %v, %v; want only %s refused", got, unread, err, tc.unread)
			}
		})
	}
	// A manifest without a platform's hash.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stable" {
			_, _ = io.WriteString(w, "1.0.0")
			return
		}
		_, _ = io.WriteString(w, `{"version":"1.0.0","platforms":{"linux-x64":{"checksum":"`+hex64("c")+`"}}}`)
	}))
	defer srv.Close()
	old := claudeReleases
	claudeReleases = srv.URL
	defer func() { claudeReleases = old }()
	if _, _, err := resolveClaude(context.Background(), srv.Client(), "stable"); err != nil {
		t.Fatal(err) // the versions are checked whole by valid, below
	}
	v := Pinned()
	v.ClaudeSHA256 = map[string]string{"linux-x64": hex64("c")}
	if v.valid() == nil {
		t.Fatal("versions without every platform's hash accepted")
	}
}

// Every client's hashes are checked, and a missing one is that client's alone.
func TestValidClientHashes(t *testing.T) {
	good := Pinned()
	good.Vibe = "3.2.1"
	wheel := []Wheel{{URL: "https://files.pythonhosted.org/packages/ab/cd/x-1.0-py3-none-any.whl", SHA256: hex64("e")}}
	good.VibeWheels = map[string][]Wheel{"amd64": wheel, "arm64": wheel}
	if err := good.valid(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		client string
		change func(v *Versions)
	}{
		"claude":     {"claude", func(v *Versions) { v.ClaudeSHA256 = nil }},
		"opencode":   {"opencode", func(v *Versions) { v.OpenCodeSRI = nil }},
		"codex":      {"codex", func(v *Versions) { v.CodexSHA256 = nil }},
		"codex host": {"codex", func(v *Versions) { v.CodexHostSHA256 = nil }},
		"gemini":     {"gemini", func(v *Versions) { v.GeminiSRI = "" }},
		"agy":        {"agy", func(v *Versions) { v.AgySRI = nil }},
		"agy build":  {"agy", func(v *Versions) { v.AgyBuild = "4/2" }},
		"vibe":       {"vibe", func(v *Versions) { v.VibeWheels = map[string][]Wheel{"amd64": wheel} }},
		"vibe url": {"vibe", func(v *Versions) {
			v.VibeWheels = map[string][]Wheel{"amd64": wheel, "arm64": {{URL: "https://evil.example/x.whl", SHA256: hex64("e")}}}
		}},
	} {
		v := good
		tc.change(&v)
		if v.valid() == nil {
			t.Errorf("%s: accepted", name)
		}
		for _, c := range Clients {
			if err := v.validClient(c); (err != nil) != (c == tc.client) {
				t.Errorf("%s: %s: %v", name, c, err)
			}
		}
	}
}

// A manifest is followed only to Google's bucket, with one release for all
// platforms and a whole SHA-512.
func TestResolveAgyRefuses(t *testing.T) {
	good := func(pl string) map[string]string {
		return map[string]string{"version": "1.5.30", "url": agyURL("1.5.30", "42", pl), "sha512": strings.Repeat("ab", 64)}
	}
	for name, change := range map[string]func(pl string, m map[string]string){
		"another host":            func(_ string, m map[string]string) { m["url"] = "https://evil.example/x.tar.gz" },
		"another platform's file": func(_ string, m map[string]string) { m["url"] = agyURL("1.5.30", "42", "linux-x64") },
		"build not a number":      func(pl string, m map[string]string) { m["url"] = agyURL("1.5.30", "4/2", pl) },
		"two releases": func(pl string, m map[string]string) {
			if pl == "linux-arm64" {
				m["version"], m["url"] = "1.5.31", agyURL("1.5.31", "42", pl)
			}
		},
		"short sha512": func(_ string, m map[string]string) { m["sha512"] = "abcd" },
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for pl, g := range agyPlatforms {
					if r.URL.Path == "/"+g.manifest+".json" {
						m := good(pl)
						change(pl, m)
						_ = json.NewEncoder(w).Encode(m)
						return
					}
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			old := agyManifests
			agyManifests = srv.URL
			defer func() { agyManifests = old }()
			if v, b, sums, err := resolveAgy(context.Background(), srv.Client()); err == nil {
				t.Fatalf("accepted %s %s %v", v, b, sums)
			}
		})
	}
}

// A state file from before Antigravity CLI stays valid, and its sets have none.
func TestVersionsWithoutAgy(t *testing.T) {
	v := Pinned()
	v.Agy, v.AgyBuild, v.AgySRI = "", "", nil
	if err := v.valid(); err != nil {
		t.Fatal(err)
	}
	if s, err := v.set("amd64", false); err != nil || s.AgyURL != "" {
		t.Fatalf("set %q, %v", s.AgyURL, err)
	}
	v.Agy = AgyVersion
	if v.valid() == nil {
		t.Fatal("agy without its hashes accepted")
	}
}

// pins.go's versions are the fallback, valid on their own.
func TestPinnedValid(t *testing.T) {
	if err := Pinned().valid(); err != nil {
		t.Fatal(err)
	}
}

// Without a state file, or with a damaged one, new runs take pins.go's.
func TestCurrent(t *testing.T) {
	state := t.TempDir()
	if !same(Current(state), Pinned()) {
		t.Fatal("no state file: not the pinned versions")
	}
	v := Pinned()
	v.Claude = "2.1.326"
	p := Pinned()
	if err := saveLive(state, live{Current: &v, Previous: &p}); err != nil {
		t.Fatal(err)
	}
	if got := Current(state); got.Claude != "2.1.326" {
		t.Fatalf("current %s", got)
	}
	v.Claude = "x"
	_ = saveLive(state, live{Current: &v})
	if !same(Current(state), Pinned()) {
		t.Fatal("damaged state file used")
	}
	if err := os.WriteFile(liveFile(state), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !same(Current(state), Pinned()) {
		t.Fatal("unreadable state file used")
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// noVolumes is an Exec with no tools volumes to prune.
func noVolumes(context.Context, []string, ...string) (string, error) { return "", nil }

func TestUpdate(t *testing.T) {
	latest := func() *vendors {
		return &vendors{claude: "2.1.326", opencode: "1.19.6", codex: "0.172.0", gemini: "0.71.1", vibe: "3.2.1", agy: "1.5.30"}
	}
	for _, tc := range []struct {
		name     string
		latest   *vendors
		failed   []string // by Check, for any candidate
		checkErr error
		want     string // the live versions after, "" for unchanged
		checks   int
	}{
		{"all pass", latest(), nil, nil, "agy 1.5.30, claude 2.1.326, codex 0.172.0, gemini 0.71.1, opencode 1.19.6, vibe 3.2.1", 1},
		{"codex fails", latest(), []string{"codex"}, nil, "agy 1.5.30, claude 2.1.326, codex " + CodexVersion + ", gemini 0.71.1, opencode 1.19.6, vibe 3.2.1", 2},
		// A Vibe that fails its check stays out; the pinned sets have none.
		{"vibe fails", latest(), []string{"vibe"}, nil, "agy 1.5.30, claude 2.1.326, codex 0.172.0, gemini 0.71.1, opencode 1.19.6, vibe none", 2},
		{"agy fails", latest(), []string{"agy"}, nil, "agy " + AgyVersion + ", claude 2.1.326, codex 0.172.0, gemini 0.71.1, opencode 1.19.6, vibe 3.2.1", 2},
		{"every one fails", latest(), []string{"agy", "claude", "codex", "gemini", "opencode", "vibe"}, nil, "", 1},
		{"check fails", latest(), nil, errors.New("no image"), "", 1},
		{"nothing new", &vendors{claude: ClaudeVersion, opencode: OpenCodeVersion, codex: CodexVersion, gemini: GeminiVersion, vibe: "3.2.1", agy: AgyVersion}, nil, nil, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			hc := serveVendors(t, tc.latest)
			checks, switched := 0, 0
			u := &Updater{State: state, Exec: noVolumes, HTTP: hc, Failures: &Failures{}, Log: discardLog(), Switched: func(context.Context) { switched++ },
				Check: func(_ context.Context, v Versions) ([]string, error) {
					checks++
					return tc.failed, tc.checkErr
				}}
			// The fake serves one hash per kind, so make the pinned set match it
			// where a client keeps its version.
			p := Pinned()
			p.ClaudeSHA256, p.OpenCodeSRI = latestHashes("c"), latestHashes("n")
			p.CodexSHA256 = map[string]string{"amd64": hex64("d"), "arm64": hex64("d")}
			p.CodexHostSHA256, p.GeminiSRI = p.CodexSHA256, sri("n")
			if tc.name == "nothing new" {
				r, unread, err := Resolve(context.Background(), hc, nil)
				if err != nil || len(unread) > 0 {
					t.Fatal(err, unread)
				}
				p.Vibe, p.VibeWheels = r.Vibe, r.VibeWheels
				p.AgyBuild, p.AgySRI = r.AgyBuild, r.AgySRI
			}
			if err := saveLive(state, live{Current: &p}); err != nil {
				t.Fatal(err)
			}
			u.update(context.Background())
			l := loadLive(state)
			if checks != tc.checks {
				t.Errorf("%d checks, want %d", checks, tc.checks)
			}
			if tc.want == "" {
				if !same(*l.Current, p) || l.Previous != nil || switched != 0 {
					t.Fatalf("live %s, previous %v, switched %d; want unchanged", l.Current, l.Previous, switched)
				}
				return
			}
			if l.Current.String() != tc.want || l.Previous == nil || !same(*l.Previous, p) || switched != 1 {
				t.Fatalf("live %s, previous %v, switched %d; want %s", l.Current, l.Previous, switched, tc.want)
			}
		})
	}
}

func latestHashes(c string) map[string]string {
	m := map[string]string{}
	for _, p := range platforms {
		m[p] = map[string]string{"c": hex64("c"), "n": sri("n")}[c]
	}
	return m
}

// With no vendor answering, nothing is checked or saved.
func TestUpdateOffline(t *testing.T) {
	f := newAheadFixture(t)
	f.v.missing = "/"
	f.u.Check = func(context.Context, Versions) ([]string, error) { t.Error("checked"); return nil, nil }
	if err := os.Remove(liveFile(f.u.State)); err != nil {
		t.Fatal(err)
	}
	f.u.update(context.Background())
	if _, err := os.Stat(liveFile(f.u.State)); err == nil {
		t.Error("state file written")
	}
	if got := f.warnings(); !slices.Equal(got, Clients) {
		t.Errorf("warnings for %v, want one for each of %v:\n%s", got, Clients, f.log.String())
	}
}

// One vendor's failure keeps that CLI's live version and hashes, or none
// where it had none, with one warning that names it; the others go live
// (decision 2026-12-22-cli-updates-per-vendor).
func TestUpdateOneVendorFails(t *testing.T) {
	const newest = "agy 1.5.30, claude 2.1.400, codex 0.172.0, gemini 0.71.1, opencode 1.19.6, vibe 3.2.1"
	for _, tc := range []struct{ client, name, missing string }{
		{"agy", "manifest missing", "/agy/manifests/linux_amd64_musl"},
		{"claude", "stable missing", "/claude/stable"},
		{"claude", "manifest missing", "/manifest.json"},
		{"codex", "release missing", "/gh/"},
		{"gemini", "release missing", "/npm/@google/"},
		{"opencode", "one platform missing", "/npm/opencode-linux-arm64-musl/"},
		{"vibe", "one requirement missing", "/pypi/native/"},
	} {
		t.Run(tc.client+" "+tc.name, func(t *testing.T) {
			f := newAheadFixture(t)
			f.v.missing = tc.missing
			before := Current(f.u.State)
			f.u.update(context.Background())
			l := loadLive(f.u.State)
			if l.Previous == nil {
				t.Fatalf("nothing went live:\n%s", f.log.String())
			}
			want := strings.Replace(newest, tc.client+" "+f.v.version(tc.client), tc.client+" "+cmp.Or(before.Version(tc.client), "none"), 1)
			if l.Current.String() != want {
				t.Errorf("live %s, want %s", l.Current, want)
			}
			if !same(*l.Current, l.Current.with(before, []string{tc.client})) {
				t.Errorf("%s changed: %+v", tc.client, l.Current)
			}
			if got := f.warnings(); !slices.Equal(got, []string{tc.client}) || strings.Contains(f.log.String(), "agent CLI releases not resolved") {
				t.Errorf("warnings for %v, want one for %s:\n%s", got, tc.client, f.log.String())
			}
		})
	}
}

// Another vendor's failure stops neither Claude Code's jump for a new model
// nor a pin.
func TestUpdateOneVendorFailsJumpAndPin(t *testing.T) {
	f := newAheadFixture(t)
	f.v.missing = "/agy/manifests/linux_amd64_musl"
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
	f.u.Pins = map[string]string{"codex": "0.170.0"}
	if c, a := f.update(t); c != "2.1.410" || a == nil || a.Version != "2.1.410" || !slices.Equal(a.Models, []string{"b"}) {
		t.Fatalf("live claude %s, ahead %+v; want 2.1.410 for b", c, a)
	}
	if l := loadLive(f.u.State); l.Current.Codex != "0.170.0" || l.Current.Agy != AgyVersion {
		t.Fatalf("live %s; want codex at its pin and agy as it was", l.Current)
	}
}

// A pin whose release cannot be read keeps the live version; a pin that is
// none stops the update, as before.
func TestUpdatePinNotRead(t *testing.T) {
	f := newAheadFixture(t)
	f.v.missing = "/tags/rust-v0.170.0"
	f.u.Pins = map[string]string{"codex": "0.170.0"}
	f.u.update(context.Background())
	if l := loadLive(f.u.State); l.Current.Codex != CodexVersion || l.Current.Gemini != "0.71.1" {
		t.Fatalf("live %s; want codex %s and the others' latest", l.Current, CodexVersion)
	}
	if got := f.warnings(); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("warnings for %v, want one for codex:\n%s", got, f.log.String())
	}
	before := loadLive(f.u.State)
	f.v.missing, f.v.gemini, f.u.Pins = "", "0.72.0", map[string]string{"agy": "1.5.30"}
	f.u.update(context.Background())
	if l := loadLive(f.u.State); !same(*l.Current, *before.Current) || !strings.Contains(f.log.String(), "agent CLI releases not resolved") {
		t.Fatalf("live %s after a bad pin, want %s kept:\n%s", l.Current, before.Current, f.log.String())
	}
}

// A Claude Code ahead of stable whose stable, or whose pin, cannot be read
// stays there with its mark: that is not stable catching up.
func TestUpdateAheadHoldsWhenNotRead(t *testing.T) {
	f := newAheadFixture(t)
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
	f.update(t)
	f.v.claudeLatest, f.lists["2.1.420"] = "2.1.420", []string{"a", "b", "c"}
	for missing, pins := range map[string]map[string]string{"/claude/stable": nil, "/claude/2.1.405/": {"claude": "2.1.405"}} {
		f.v.missing, f.u.Pins = missing, pins
		if c, a := f.update(t); c != "2.1.410" || a == nil || a.Version != "2.1.410" {
			t.Fatalf("%s missing: live claude %s, ahead %+v; want 2.1.410 held", missing, c, a)
		}
	}
	f.v.missing, f.u.Pins = "", nil
	if c, a := f.update(t); c != "2.1.420" || a == nil {
		t.Fatalf("stable read again: live claude %s, ahead %+v; want 2.1.420", c, a)
	}
}

// Pruning keeps the current and previous sets' volumes, any volume mounted
// within toolsUnused, and every volume that is not a tools set's.
func TestPrune(t *testing.T) {
	state := t.TempDir()
	cur, prev := Pinned(), Pinned()
	prev.Claude = "2.1.300"
	curSet, _ := cur.set("amd64", false)
	prevSet, _ := prev.set("arm64", true)
	old, recent := "cinderline-tools-0123456789ab", "cinderline-tools-ba9876543210"
	if err := os.MkdirAll(filepath.Join(state, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	for vol, age := range map[string]time.Duration{old: 2 * toolsUnused, recent: time.Minute, curSet.volume(): 2 * toolsUnused, prevSet.volume(): 2 * toolsUnused} {
		f := toolsLock(state, vol)
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(f, at, at)
	}
	var removed []string
	exec := func(_ context.Context, _ []string, argv ...string) (string, error) {
		switch strings.Join(argv[:3], " ") {
		case "docker volume ls":
			return strings.Join([]string{old, recent, curSet.volume(), prevSet.volume(), "cinderline-tools-state", "cinderline-tools-abc"}, "\n"), nil
		case "docker volume rm":
			removed = append(removed, argv[3])
		}
		return "", nil
	}
	u := &Updater{State: state, Exec: exec, Log: discardLog()}
	u.prune(context.Background(), []Versions{cur, prev})
	if !slices.Equal(removed, []string{old}) {
		t.Fatalf("removed %v, want only %s", removed, old)
	}
}

// Every mount records its use on the volume's lock, which pruning reads.
func TestMountRecordsUse(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	state := t.TempDir()
	tl := &Tools{State: state, Exec: f.exec, pins: func(string, bool) (set, error) { return s, nil }}
	lockFile := toolsLock(state, s.volume())
	if err := os.MkdirAll(filepath.Dir(lockFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-2 * toolsUnused)
	_ = os.Chtimes(lockFile, at, at)
	if _, err := tl.Mount(context.Background(), "img"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(lockFile); err != nil || time.Since(fi.ModTime()) > time.Minute {
		t.Fatalf("use not recorded: %v %v", fi, err)
	}
}

// aheadFixture is an Updater on a state file from before the mark, with
// pins.go's versions and the fake's hashes, whose Claude Code of each
// version lists lists[version] and whose live list is the live version's.
type aheadFixture struct {
	u      *Updater
	v      *vendors
	lists  map[string][]string
	listed map[string]int // NewModels calls by Claude Code version
	failed []string       // by Check, for a candidate whose Claude Code is in failOn
	failOn []string
	log    bytes.Buffer
}

func newAheadFixture(t *testing.T) *aheadFixture {
	f := &aheadFixture{v: &vendors{claude: "2.1.400", opencode: "1.19.6", codex: "0.172.0", gemini: "0.71.1", vibe: "3.2.1", agy: "1.5.30"},
		lists: map[string][]string{ClaudeVersion: {"a"}}, listed: map[string]int{}}
	state := t.TempDir()
	p := Pinned()
	p.ClaudeSHA256 = latestHashes("c")
	if err := saveLive(state, live{Current: &p}); err != nil {
		t.Fatal(err)
	}
	f.u = &Updater{State: state, Exec: noVolumes, HTTP: serveVendors(t, f.v), Failures: &Failures{}, Log: slog.New(slog.NewTextHandler(&f.log, nil)),
		Check: func(_ context.Context, v Versions) ([]string, error) {
			if slices.Contains(f.failOn, v.Claude) {
				return slices.Clone(f.failed), nil // the updater takes the slice
			}
			return nil, nil
		},
		NewModels: func(_ context.Context, v Versions) ([]string, error) {
			f.listed[v.Claude]++
			live := f.lists[Current(state).Claude]
			return slices.DeleteFunc(slices.Clone(f.lists[v.Claude]), func(m string) bool { return slices.Contains(live, m) }), nil
		}}
	return f
}

// update runs one update and says the live Claude Code and the mark.
func (f *aheadFixture) update(t *testing.T) (string, *Ahead) {
	t.Helper()
	f.u.update(context.Background())
	l := loadLive(f.u.State)
	return l.Current.Claude, l.Ahead
}

// warnings are the clients whose release was not read, in the log's order.
func (f *aheadFixture) warnings() []string {
	var clients []string
	for _, m := range regexp.MustCompile(`level=WARN msg="agent CLI release not read, keeping the live version" client=(\w+)`).FindAllStringSubmatch(f.log.String(), -1) {
		clients = append(clients, m[1])
	}
	return clients
}

// Claude Code goes ahead of stable for a new model, holds there while
// stable is older, takes a newer latest only for another new model, and
// follows stable again once it caught up, also back to an older one.
func TestUpdateAheadOfStable(t *testing.T) {
	f := newAheadFixture(t)
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
	if c, a := f.update(t); c != "2.1.410" || a == nil || a.Version != "2.1.410" || !slices.Equal(a.Models, []string{"b"}) {
		t.Fatalf("live claude %s, ahead %+v; want 2.1.410 for b", c, a)
	}
	if !strings.Contains(f.log.String(), "Claude Code goes ahead of stable for a new model") || !strings.Contains(f.log.String(), "models=[b]") {
		t.Fatalf("no jump logged:\n%s", f.log.String())
	}
	// Held: stable moves but is older; latest is what is live.
	f.v.claude = "2.1.405"
	if c, a := f.update(t); c != "2.1.410" || a == nil {
		t.Fatalf("held: live claude %s, ahead %+v", c, a)
	}
	// A newer latest that lists what is live is not taken, nor asked twice.
	f.v.claudeLatest, f.lists["2.1.415"] = "2.1.415", []string{"a", "b"}
	for range 2 {
		if c, a := f.update(t); c != "2.1.410" || a == nil || a.Version != "2.1.410" {
			t.Fatalf("no new model: live claude %s, ahead %+v", c, a)
		}
	}
	if f.listed["2.1.415"] != 1 {
		t.Fatalf("2.1.415 listed %d times, want once", f.listed["2.1.415"])
	}
	// One that lists another new model is.
	f.v.claudeLatest, f.lists["2.1.420"] = "2.1.420", []string{"a", "b", "c"}
	if c, a := f.update(t); c != "2.1.420" || a == nil || a.Version != "2.1.420" || !slices.Equal(a.Models, []string{"c"}) {
		t.Fatalf("live claude %s, ahead %+v; want 2.1.420 for c", c, a)
	}
	// Stable reaches it: the mark goes and stable's is live.
	f.v.claude = "2.1.420"
	if c, a := f.update(t); c != "2.1.420" || a != nil {
		t.Fatalf("stable caught up: live claude %s, ahead %+v", c, a)
	}
	if !strings.Contains(f.log.String(), "Claude Code follows stable again") {
		t.Fatalf("no return logged:\n%s", f.log.String())
	}
	// Without the mark, a stable that moves back is followed.
	f.v.claude = "2.1.400"
	if c, a := f.update(t); c != "2.1.400" || a != nil {
		t.Fatalf("stable back: live claude %s, ahead %+v", c, a)
	}
}

// With the lists equal Claude Code takes stable, and the latest's volume is
// filled once.
func TestUpdateLatestWithoutNewModel(t *testing.T) {
	f := newAheadFixture(t)
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a"}
	for range 2 {
		if c, a := f.update(t); c != "2.1.400" || a != nil {
			t.Fatalf("live claude %s, ahead %+v; want stable's", c, a)
		}
	}
	if f.listed["2.1.410"] != 1 {
		t.Fatalf("2.1.410 listed %d times, want once", f.listed["2.1.410"])
	}
}

// A latest no project could be asked about (decision
// 2026-12-21-claude-ahead-of-stable, point 6: only one that listed no new
// model is asked once) is asked again at the next update, and taken then.
func TestUpdateLatestNotAskedIsAskedAgain(t *testing.T) {
	f := newAheadFixture(t)
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
	list := f.u.NewModels
	f.u.NewModels = func(context.Context, Versions) ([]string, error) { return nil, ErrNotAsked }
	if c, a := f.update(t); c != "2.1.400" || a != nil {
		t.Fatalf("not asked: live claude %s, ahead %+v; want stable's", c, a)
	}
	f.u.NewModels = list // the user signed in
	if c, a := f.update(t); c != "2.1.410" || a == nil || !slices.Equal(a.Models, []string{"b"}) {
		t.Fatalf("live claude %s, ahead %+v; want 2.1.410 for b", c, a)
	}
}

// A pinned Claude Code asks no latest, and pinning while ahead removes the mark.
func TestUpdatePinnedNeverJumps(t *testing.T) {
	f := newAheadFixture(t)
	f.v.claudeLatest = "2.1.410"
	f.lists["2.1.410"] = []string{"a", "b"}
	f.u.Pins = map[string]string{"claude": "2.1.400"}
	if c, a := f.update(t); c != "2.1.400" || a != nil || slices.Contains(f.v.paths, "/claude/latest") {
		t.Fatalf("pinned: live claude %s, ahead %+v, asked %v", c, a, f.v.paths)
	}
	f.u.Pins = nil
	if c, a := f.update(t); c != "2.1.410" || a == nil {
		t.Fatalf("live claude %s, ahead %+v; want ahead", c, a)
	}
	f.u.Pins = map[string]string{"claude": "2.1.400"}
	if c, a := f.update(t); c != "2.1.400" || a != nil {
		t.Fatalf("pinned while ahead: live claude %s, ahead %+v", c, a)
	}
}

// A latest that fails to resolve, to list or its check changes nothing for
// Claude Code but a warning, and stable and the other CLIs still update; a
// stable that fails its own check then does not go live either.
func TestUpdateLatestFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		latest string
		want   string // the live Claude Code
		change func(f *aheadFixture)
	}{
		{"not resolved", "", "2.1.400", func(*aheadFixture) {}},
		{"not a version", "2.1.410/../x", "2.1.400", func(*aheadFixture) {}},
		{"not listed", "2.1.410", "2.1.400", func(f *aheadFixture) {
			f.u.NewModels = func(context.Context, Versions) ([]string, error) {
				f.listed["2.1.410"]++
				return nil, errors.New("no image")
			}
		}},
		{"fails its check", "2.1.410", "2.1.400", func(f *aheadFixture) { f.failOn, f.failed = []string{"2.1.410"}, []string{"claude"} }},
		{"fails its check, as does stable", "2.1.410", ClaudeVersion, func(f *aheadFixture) {
			f.failOn, f.failed = []string{"2.1.410", "2.1.400"}, []string{"claude"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAheadFixture(t)
			f.v.claudeLatest = tc.latest
			f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
			tc.change(f)
			f.u.update(context.Background())
			l := loadLive(f.u.State)
			if l.Current.Claude != tc.want || l.Ahead != nil || l.Current.Codex != "0.172.0" || l.Current.Gemini != "0.71.1" {
				t.Fatalf("live %s, ahead %+v; want claude %s and the others' latest", l.Current, l.Ahead, tc.want)
			}
			if !strings.Contains(f.log.String(), "level=WARN") {
				t.Fatalf("no warning:\n%s", f.log.String())
			}
			if tc.name == "not listed" {
				f.u.update(context.Background())
				if f.listed["2.1.410"] != 2 {
					t.Fatalf("listed %d times, want again at the next update", f.listed["2.1.410"])
				}
			}
		})
	}
}

// A latest that fails its check while stable is live switches nothing.
func TestUpdateLatestFailsOnLiveStable(t *testing.T) {
	f := newAheadFixture(t)
	f.update(t) // stable's 2.1.400 goes live
	before := loadLive(f.u.State)
	f.v.claudeLatest, f.lists["2.1.410"] = "2.1.410", []string{"a", "b"}
	f.failOn, f.failed = []string{"2.1.410"}, []string{"claude"}
	f.u.Switched = func(context.Context) { t.Error("switched to what is live") }
	f.update(t)
	if l := loadLive(f.u.State); !same(*l.Current, *before.Current) || !same(*l.Previous, *before.Previous) {
		t.Fatalf("live %s, previous %s; want %s and %s kept", l.Current, l.Previous, before.Current, before.Previous)
	}
}

// A state file from before the mark loads, without one; a damaged mark is
// dropped.
func TestLiveWithoutAhead(t *testing.T) {
	state := t.TempDir()
	p := Pinned()
	b, _ := json.Marshal(map[string]any{"current": p})
	if err := os.MkdirAll(filepath.Dir(liveFile(state)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveFile(state), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if l := loadLive(state); l.Current == nil || l.Ahead != nil {
		t.Fatalf("loaded %+v", l)
	}
	if err := saveLive(state, live{Current: &p, Ahead: &Ahead{Version: "../x"}}); err != nil {
		t.Fatal(err)
	}
	if l := loadLive(state); l.Current == nil || l.Ahead != nil {
		t.Fatalf("damaged mark kept: %+v", l)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"2.1.9", "2.1.10", -1}, {"2.1.410", "2.1.410", 0}, {"2.2.0", "2.1.999", 1}, {"10.0.0", "9.9.9", 1}, {"2.1.4-beta", "2.1.4", 0}} {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compare %s %s = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
