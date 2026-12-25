package tools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func sriSHA512(b []byte) string {
	s := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

func serve(t *testing.T, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestDownloadChecksHash(t *testing.T) {
	body := []byte("the real binary")
	base := serve(t, map[string][]byte{"/claude": body})
	for _, tc := range []struct {
		name, sum string
		ok        bool
	}{
		{"sha256 match", sha256Hex(body), true},
		{"sha256 tampered", sha256Hex([]byte("other")), false},
		{"sha512 match", sriSHA512(body), true},
		{"sha512 tampered", sriSHA512([]byte("other")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "claude")
			err := Download(context.Background(), http.DefaultClient, base+"/claude", dst, tc.sum)
			_, statErr := os.Stat(dst)
			if tc.ok {
				if err != nil || statErr != nil {
					t.Fatalf("download: %v, stat: %v", err, statErr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "mismatch") {
				t.Fatalf("tampered download accepted: %v", err)
			}
			if statErr == nil {
				t.Fatal("tampered download left on disk")
			}
		})
	}
}

func TestDownloadRefusesHTTPError(t *testing.T) {
	base := serve(t, nil)
	dst := filepath.Join(t.TempDir(), "x")
	if err := Download(context.Background(), http.DefaultClient, base+"/missing", dst, sha256Hex(nil)); err == nil {
		t.Fatal("404 accepted")
	}
}

func tgz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for n, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestExtractOpenCode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "oc.tgz")
	if err := os.WriteFile(src, tgz(t, map[string]string{"package/package.json": "{}", "package/bin/opencode": "ELF"}), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "opencode")
	if err := Extract(src, "package/bin/opencode", dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "ELF" {
		t.Fatalf("got %q", b)
	}
	if err := Extract(src, "package/bin/missing", filepath.Join(dir, "m")); err == nil {
		t.Fatal("missing entry accepted")
	}
}

func TestPinsCoverEveryPlatform(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, musl := range []bool{false, true} {
			s, err := Pinned().set(arch, musl)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.ClaudeSHA256) != 64 || !strings.HasPrefix(s.OpenCodeSRI, "sha512-") {
				t.Fatalf("%s musl=%v: bad pins %+v", arch, musl, s)
			}
			// Codex ships static musl builds only, from its GitHub release;
			// glibc and musl images share them.
			target := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch] + "-unknown-linux-musl"
			if s.CodexBinary != "codex-"+target || len(s.CodexSHA256) != 64 ||
				s.CodexURL != "https://github.com/openai/codex/releases/download/rust-v"+CodexVersion+"/codex-"+target+".tar.gz" {
				t.Fatalf("%s musl=%v: bad Codex pins %+v", arch, musl, s)
			}
			// Antigravity CLI has a build per platform, musl ones included.
			pl := map[string]string{"amd64": "linux-x64", "arm64": "linux-arm64"}[arch] + map[bool]string{true: "-musl"}[musl]
			if s.AgyURL != agyURL(AgyVersion, AgyBuild, pl) || s.AgySRI != agySRI[pl] || !strings.HasPrefix(s.AgySRI, "sha512-") {
				t.Fatalf("%s musl=%v: bad Antigravity CLI pins %q %q", arch, musl, s.AgyURL, s.AgySRI)
			}
			// Codex runs code mode in this host, which it looks for next to itself.
			if s.CodexHostBinary != "codex-code-mode-host-"+target || len(s.CodexHostSHA256) != 64 ||
				s.CodexHostURL != "https://github.com/openai/codex/releases/download/rust-v"+CodexVersion+"/codex-code-mode-host-"+target+".tar.gz" {
				t.Fatalf("%s musl=%v: bad Codex code-mode host pins %+v", arch, musl, s)
			}
		}
	}
	if _, err := Pinned().set("riscv64", false); err == nil {
		t.Fatal("unknown arch accepted")
	}
}

func TestVolumeNaming(t *testing.T) {
	g, _ := Pinned().set("amd64", false)
	m, _ := Pinned().set("amd64", true)
	a, _ := Pinned().set("arm64", false)
	again, _ := Pinned().set("amd64", false)
	if g.volume() != again.volume() || !strings.HasPrefix(g.volume(), "cinderline-tools-") {
		t.Fatalf("volume %q", g.volume())
	}
	names := map[string]bool{g.volume(): true, m.volume(): true, a.volume(): true}
	changed := g
	changed.NodeSHA256 = strings.Repeat("0", 64)
	names[changed.volume()] = true
	if len(names) != 4 {
		t.Fatalf("pinned sets share a volume: %v", names)
	}
}

// fakeDocker answers docker commands by argv prefix and records them.
type fakeDocker struct {
	calls   [][]string
	answers map[string]string
	fail    map[string]error
}

func (f *fakeDocker) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	f.calls = append(f.calls, argv)
	key := strings.Join(argv[:3], " ")
	return f.answers[key], f.fail[key]
}

func TestDetectMusl(t *testing.T) {
	for out, want := range map[string]bool{"musl\n": true, "glibc\n": false} {
		f := &fakeDocker{answers: map[string]string{"docker run --rm": out}}
		got, err := detectMusl(context.Background(), f.exec, "php:8.4-cli-alpine")
		if err != nil || got != want {
			t.Fatalf("%q: got %v, %v", out, got, err)
		}
		wantArgv := []string{"docker", "run", "--rm", "--network", "none", "--entrypoint", "sh", "php:8.4-cli-alpine",
			"-c", "ls /lib/ld-musl-* >/dev/null 2>&1 && echo musl || echo glibc"}
		if !reflect.DeepEqual(f.calls[0], wantArgv) {
			t.Fatalf("argv %q", f.calls[0])
		}
	}
	f := &fakeDocker{answers: map[string]string{"docker run --rm": "what\n"}}
	if _, err := detectMusl(context.Background(), f.exec, "x"); err == nil {
		t.Fatal("odd answer accepted")
	}
}

// pinsServer serves the claude binary, the opencode tarball, the codex
// tarballs and the gemini tarball of the musl arm64 set, which takes node
// from the musl libraries image instead of a download.
func pinsServer(t *testing.T, claude, oc []byte) (string, set) {
	s, _ := Pinned().set("arm64", true)
	codex := tgz(t, map[string]string{s.CodexBinary: "CODEX"})
	host := tgz(t, map[string]string{s.CodexHostBinary: "HOST"})
	gemini := tgz(t, map[string]string{"package/bundle/gemini.js": "GEMINI"})
	agy := tgz(t, map[string]string{agyBinary: "AGY"})
	s.AgySRI = sriSHA512(agy)
	s.ClaudeSHA256 = sha256Hex(claude)
	s.OpenCodeSRI = sriSHA512(oc)
	s.CodexSHA256 = sha256Hex(codex)
	s.CodexHostSHA256 = sha256Hex(host)
	s.GeminiSRI = sriSHA512(gemini)
	base := serve(t, map[string][]byte{"/claude": claude, "/oc.tgz": oc, "/codex.tgz": codex, "/host.tgz": host, "/gemini.tgz": gemini, "/agy.tgz": agy})
	s.ClaudeURL, s.OpenCodeURL, s.CodexURL, s.CodexHostURL, s.GeminiURL = base+"/claude", base+"/oc.tgz", base+"/codex.tgz", base+"/host.tgz", base+"/gemini.tgz"
	s.AgyURL = base + "/agy.tgz"
	return base, s
}

// Gemini CLI is the npm package, the same tarball on every platform, checked
// by its npm integrity. Node comes from nodejs.org on glibc, checked by the
// SHA-256 of its SHASUMS256.txt, and from the pinned musl libraries image on
// musl, so a musl set downloads none (decision 2026-11-08-gemini-node-in-tools-volume).
func TestGeminiPins(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		a := map[string]string{"amd64": "x64", "arm64": "arm64"}[arch]
		for _, musl := range []bool{false, true} {
			s, err := Pinned().set(arch, musl)
			if err != nil {
				t.Fatal(err)
			}
			if s.GeminiURL != "https://registry.npmjs.org/@google/gemini-cli/-/gemini-cli-"+GeminiVersion+".tgz" || !strings.HasPrefix(s.GeminiSRI, "sha512-") {
				t.Fatalf("%s musl=%v: bad Gemini pins %+v", arch, musl, s)
			}
			if musl {
				if s.NodeURL != "" || s.NodeSHA256 != "" || s.NodeBinary != "" {
					t.Fatalf("%s musl: node is downloaded, want it from the musl libraries image: %+v", arch, s)
				}
				continue
			}
			dir := "node-v" + NodeVersion + "-linux-" + a
			if s.NodeURL != "https://nodejs.org/dist/v"+NodeVersion+"/"+dir+".tar.gz" || len(s.NodeSHA256) != 64 || s.NodeBinary != dir+"/bin/node" {
				t.Fatalf("%s glibc: bad Node pins %+v", arch, s)
			}
		}
	}
}

// ripgrep is the GitHub release OpenCode would download, checked by the
// SHA-256 the release API lists: the static x86_64 musl build on amd64, the
// glibc build on arm64 glibc, and none on arm64 musl, which has no build
// (CLR-251).
func TestRipgrepPins(t *testing.T) {
	for _, tc := range []struct {
		arch   string
		musl   bool
		target string
	}{
		{"amd64", false, "x86_64-unknown-linux-musl"},
		{"amd64", true, "x86_64-unknown-linux-musl"},
		{"arm64", false, "aarch64-unknown-linux-gnu"},
		{"arm64", true, ""},
	} {
		s, err := Pinned().set(tc.arch, tc.musl)
		if err != nil {
			t.Fatal(err)
		}
		if tc.target == "" {
			if s.RgURL != "" || s.RgSHA256 != "" || s.RgBinary != "" {
				t.Fatalf("%s musl=%v: rg pinned without a build: %+v", tc.arch, tc.musl, s)
			}
			continue
		}
		dir := "ripgrep-" + RipgrepVersion + "-" + tc.target
		if s.RgURL != "https://github.com/BurntSushi/ripgrep/releases/download/"+RipgrepVersion+"/"+dir+".tar.gz" ||
			len(s.RgSHA256) != 64 || s.RgBinary != dir+"/rg" {
			t.Fatalf("%s musl=%v: bad ripgrep pins %+v", tc.arch, tc.musl, s)
		}
	}
}

// A failed step stops the fill script before it writes the complete marker:
// a marked volume is never filled again (CLR-518).
func TestFillScriptMarksOnlyACompleteFill(t *testing.T) {
	sitePackages := "vibe/python/lib/" + pythonLib + "/site-packages"
	for _, tc := range []struct {
		name   string
		block  []string // folders already in the volume, which make a step fail
		gemini []byte   // the gemini package, when not a good one
		ok     bool
	}{
		{name: "every step works", ok: true},
		{name: "node copy fails", block: []string{"bin/node"}},
		{name: "rg copy fails", block: []string{"rg/rg"}},
		{name: "agy copy fails", block: []string{"bin/agy"}},
		{name: "gemini unpack fails", gemini: []byte("not a tarball")},
		{name: "vibe folder fails", block: []string{sitePackages, "vibe/python/bin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			files := map[string][]byte{
				"gemini.tgz":         tgz(t, map[string]string{"package/bundle/gemini.js": "GEMINI"}),
				"python.tgz":         tgz(t, map[string]string{"python/bin/python3": "PY", "python/lib/" + pythonLib + "/site-packages/pip.py": "PIP"}),
				"site-packages/x.py": []byte("X"),
				"scripts/vibe":       []byte("VIBE"),
			}
			for _, n := range []string{"claude", "opencode", "codex", "codex-code-mode-host", "node", "rg", "agy"} {
				files[n] = []byte(n)
			}
			if tc.gemini != nil {
				files["gemini.tgz"] = tc.gemini
			}
			for n, b := range files {
				p := filepath.Join(src, n)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, d := range tc.block {
				if err := os.MkdirAll(filepath.Join(dst, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.NewReplacer("cd /t\n", "cd "+dst+"\n", "/s/", src+"/").Replace(fillScript)
			out, err := exec.Command("sh", "-c", script).CombinedOutput()
			_, statErr := os.Stat(filepath.Join(dst, "complete"))
			if !tc.ok {
				if err == nil || !os.IsNotExist(statErr) {
					t.Fatalf("a failed fill passed: script %v, marker %v\n%s", err, statErr, out)
				}
				return
			}
			if err != nil || statErr != nil {
				t.Fatalf("script %v, marker %v\n%s", err, statErr, out)
			}
			for _, n := range []string{"bin/claude", "bin/node", "rg/rg", "bin/agy", "gemini/bundle/gemini.js", sitePackages + "/x.py", "vibe/python/bin/vibe"} {
				if _, err := os.Stat(filepath.Join(dst, n)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// The fill script puts a downloaded rg alone in RgDir, which agents get on PATH.
func TestFillScriptInstallsRg(t *testing.T) {
	if RgDir != Path+"/rg" || !strings.Contains(fillScript, "if [ -f /s/rg ]; then\n  mkdir -p rg\n  cp /s/rg rg/\n  chmod 755 rg/rg\nfi") {
		t.Fatalf("fill script does not install rg in %s:\n%s", RgDir, fillScript)
	}
}

// The fill script unpacks the gemini package into gemini/ (gemini/bundle/gemini.js)
// and installs a downloaded node next to the other CLIs.
func TestFillScriptInstallsGemini(t *testing.T) {
	for _, want := range []string{"/s/gemini.tgz", "gemini", "/s/node", "bin/node"} {
		if !strings.Contains(fillScript, want) {
			t.Fatalf("fill script lacks %q:\n%s", want, fillScript)
		}
	}
}

// On glibc the checked node binary from the nodejs.org tarball, rg from its
// release tarball and the gemini tarball are staged for the fill script, and
// no musl step runs.
func TestMountStagesGlibcNode(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	nodeTgz := tgz(t, map[string]string{"node-v" + NodeVersion + "-linux-arm64/bin/node": "NODE"})
	rgBin := "ripgrep-" + RipgrepVersion + "-aarch64-unknown-linux-gnu/rg"
	rgTgz := tgz(t, map[string]string{rgBin: "RG"})
	base := serve(t, map[string][]byte{"/node.tgz": nodeTgz, "/rg.tgz": rgTgz})
	s.Musl, s.Platform = false, "linux-arm64"
	s.NodeURL, s.NodeSHA256, s.NodeBinary = base+"/node.tgz", sha256Hex(nodeTgz), "node-v"+NodeVersion+"-linux-arm64/bin/node"
	s.RgURL, s.RgSHA256, s.RgBinary = base+"/rg.tgz", sha256Hex(rgTgz), rgBin
	staging := ""
	var node, rg, gemini, agy []byte
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "glibc\n"}}
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", skillExit(1)
		}
		for i, a := range argv {
			if strings.HasSuffix(a, ":/s:ro") {
				staging = strings.TrimSuffix(argv[i], ":/s:ro")
				node, _ = os.ReadFile(filepath.Join(staging, "node"))
				rg, _ = os.ReadFile(filepath.Join(staging, "rg"))
				gemini, _ = os.ReadFile(filepath.Join(staging, "gemini.tgz"))
				agy, _ = os.ReadFile(filepath.Join(staging, "agy"))
			}
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err != nil {
		t.Fatal(err)
	}
	if staging == "" || string(node) != "NODE" || string(rg) != "RG" || len(gemini) == 0 || string(agy) != "AGY" {
		t.Fatalf("staged node %q, rg %q, gemini %d bytes, agy %q, staging %q", node, rg, len(gemini), agy, staging)
	}
	for _, c := range f.calls {
		if slices.Contains(c, muslLibsImage) {
			t.Fatalf("musl step on glibc: %q", c)
		}
	}
}

func TestMountRefusesTamperedRg(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	rgTgz := tgz(t, map[string]string{"rg-dir/rg": "RG"})
	s.RgURL, s.RgSHA256, s.RgBinary = serve(t, map[string][]byte{"/rg.tgz": rgTgz})+"/rg.tgz", sha256Hex([]byte("something else")), "rg-dir/rg"
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered rg accepted: %v", err)
	}
	for _, c := range f.calls {
		if c[1] == "volume" && c[2] == "create" {
			t.Fatal("volume filled from a tampered rg")
		}
	}
}

func TestMountRefusesTamperedGemini(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	s.GeminiSRI = sriSHA512([]byte("something else"))
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered gemini accepted: %v", err)
	}
}

// The fill script puts Antigravity CLI next to the other CLIs, as agy.
func TestFillScriptInstallsAgy(t *testing.T) {
	if !strings.Contains(fillScript, "if [ -f /s/agy ]; then\n  cp /s/agy bin/\n  chmod 755 bin/agy\nfi") {
		t.Fatalf("fill script does not install agy:\n%s", fillScript)
	}
}

func TestMountRefusesTamperedAgy(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	s.AgySRI = sriSHA512([]byte("something else"))
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered agy accepted: %v", err)
	}
}

// The fill script puts codex and its code-mode host next to claude and opencode.
func TestFillScriptInstallsCodex(t *testing.T) {
	if !strings.Contains(fillScript, "/s/codex") || !strings.Contains(fillScript, "bin/codex") ||
		!strings.Contains(fillScript, "/s/codex-code-mode-host") || !strings.Contains(fillScript, "bin/codex-code-mode-host") {
		t.Fatalf("fill script does not install codex:\n%s", fillScript)
	}
}

func TestMountRefusesTamperedCodex(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	s.CodexSHA256 = sha256Hex([]byte("something else"))
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	n := 0
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		n++
		out, err := f.exec(ctx, env, argv...)
		if n == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered codex accepted: %v", err)
	}
}

func TestMountFillsMissingVolume(t *testing.T) {
	oc := tgz(t, map[string]string{"package/bin/opencode": "OC"})
	_, s := pinsServer(t, []byte("CLAUDE"), oc)
	vol := s.volume()
	state := t.TempDir()
	f := &fakeDocker{
		answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"},
		fail:    map[string]error{},
	}
	// The completeness check is the third call; make it fail like `test -f`.
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: state, Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	m, err := tl.Mount(context.Background(), "php:8.4-cli-alpine")
	if err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(state, "tools", vol)
	want := [][]string{
		{"docker", "version", "--format", "{{.Server.Arch}}"},
		{"docker", "run", "--rm", "--network", "none", "--entrypoint", "sh", "php:8.4-cli-alpine", "-c", "ls /lib/ld-musl-* >/dev/null 2>&1 && echo musl || echo glibc"},
		{"docker", "run", "--rm", "--network", "none", "-v", vol + ":/t:ro", "--entrypoint", "test", workspace.GitImage, "-f", "/t/complete"},
		{"docker", "volume", "rm", "--force", vol},
		{"docker", "volume", "create", vol},
		{"docker", "run", "--rm", "--platform", "linux/arm64", "--network", "none", "-v", vol + ":/t", "--entrypoint", "sh", muslLibsImage,
			"-c", "mkdir -p /t/lib /t/bin && cp -L /usr/lib/libstdc++.so.6 /usr/lib/libgcc_s.so.1 /t/lib/ && cp /usr/local/bin/node /t/bin/node"},
		{"docker", "run", "--rm", "-v", vol + ":/t", "-v", staging + ":/s:ro", "--entrypoint", "sh", workspace.GitImage, "-c", fillScript},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("argv\n got %q\nwant %q", f.calls, want)
	}
	wantMount := Mount{
		Args:        []string{"-v", vol + ":" + Path + ":ro"},
		Env:         []string{"DISABLE_AUTOUPDATER=1", "AGY_CLI_DISABLE_AUTO_UPDATE=true"},
		OpenCodeEnv: []string{"LD_LIBRARY_PATH=" + Path + "/lib"},
		Empty:       "type=volume,src=" + vol + ",volume-subpath=complete,readonly",
	}
	if !reflect.DeepEqual(m, wantMount) {
		t.Fatalf("mount %+v", m)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("staging left behind: %v", err)
	}
}

func TestMountSkipsCompleteVolume(t *testing.T) {
	s, _ := Pinned().set("amd64", false)
	f := &fakeDocker{answers: map[string]string{"docker version --format": "amd64\n", "docker run --rm": "glibc\n"}}
	tl := &Tools{State: t.TempDir(), Exec: f.exec}
	m, err := tl.Mount(context.Background(), "img")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls %q", f.calls)
	}
	if m.OpenCodeEnv != nil || m.Args[1] != s.volume()+":"+Path+":ro" {
		t.Fatalf("mount %+v", m)
	}
}

// Only test's own exit 1 says the volume is not filled. Any other failure of
// the check is returned, and the volume, maybe mounted by a run, is kept.
func TestMountKeepsVolumeWhenCheckFails(t *testing.T) {
	for _, fail := range []error{skillExit(125), errors.New("docker not found")} {
		_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
		f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
		exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
			out, err := f.exec(ctx, env, argv...)
			if len(f.calls) == 3 {
				return "", fail
			}
			return out, err
		}
		filled := false
		tl := &Tools{State: t.TempDir(), Exec: exec, OnFill: func() { filled = true }, pins: func(string, bool) (set, error) { return s, nil }}
		if _, err := tl.Mount(context.Background(), "img"); !errors.Is(err, fail) {
			t.Fatalf("got %v, want %v", err, fail)
		}
		if filled || len(f.calls) != 3 {
			t.Fatalf("%v: filled %v, calls %q", fail, filled, f.calls)
		}
	}
}

func TestMountRefusesTamperedDownload(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	s.ClaudeSHA256 = sha256Hex([]byte("something else"))
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	n := 0
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		n++
		out, err := f.exec(ctx, env, argv...)
		if n == 3 {
			return "", skillExit(1)
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered download accepted: %v", err)
	}
	for _, c := range f.calls {
		if c[1] == "volume" && c[2] == "create" {
			t.Fatal("volume filled from a tampered download")
		}
	}
}

// A server that sends half a file and then nothing ends the fill at
// downloadTime, names the file and frees the volume's lock (CLR-611).
func TestMountEndsStalledDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "12")
			_, _ = w.Write([]byte("CLAUDE"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		hc := srv.Client() // sets srv.URL
		s, _ := Pinned().set("arm64", true)
		s.ClaudeURL = srv.URL + "/claude"
		f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
		exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
			out, err := f.exec(ctx, env, argv...)
			if len(f.calls) == 3 {
				return "", skillExit(1)
			}
			return out, err
		}
		state := t.TempDir()
		tl := &Tools{State: state, Exec: exec, HTTP: hc, pins: func(string, bool) (set, error) { return s, nil }}
		// Without a limit of its own the download would run into this one.
		ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		defer cancel()
		start := time.Now()
		_, err := tl.Mount(ctx, "img")
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), s.ClaudeURL) {
			t.Errorf("err %v, want the deadline and the file's URL", err)
		}
		if took := time.Since(start); took != downloadTime {
			t.Errorf("ended after %v, want %v", took, downloadTime)
		}
		if len(f.calls) != 3 {
			t.Errorf("volume touched: %q", f.calls)
		}
		if _, err := os.Stat(filepath.Join(state, "tools", s.volume())); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("staging kept: %v", err)
		}
		unlock, err := config.Lock(toolsLock(state, s.volume())) // hangs the test when still held
		if err != nil {
			t.Fatal(err)
		}
		unlock()
	})
}
