// Package tools fills and mounts the tools volume: the agent CLIs (Claude
// Code, OpenCode, Codex, Gemini CLI, Mistral Vibe, Antigravity CLI), Node and ripgrep, downloaded on the
// user's machine from their official sources and checked by hash (EMBER-57),
// in a read-only volume per set that every agent container mounts. The CLIs
// follow the vendors' releases (CLR-317, versions.go). No image of ours carries them, so Claude
// Code is never redistributed (2026-11-04-licences-before-publishing).
package tools

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Path is where agent containers see the volume: the CLIs (Claude Code, OpenCode,
// Codex, Antigravity CLI as agy) in Path/bin, Gemini CLI in Path/gemini, node in Path/bin, ripgrep in
// RgDir, on glibc Mistral Vibe with its Python in Path/vibe (VibeBin) and, on
// musl, OpenCode's and Gemini's libraries in Path/lib.
const Path = "/opt/" + name.Name

// RgDir holds only rg, so that putting it on an agent's PATH adds nothing
// else: Path/bin on PATH would put the volume's node before the image's.
const RgDir = Path + "/rg"

// fillScript fills the volume at /t from the checked downloads at /s. The
// marker comes last, so an interrupted fill is redone. One command per line:
// set -e ignores a failure before the last && of a list.
const fillScript = `set -e
cd /t
mkdir -p bin
cp /s/claude /s/opencode /s/codex /s/codex-code-mode-host bin/
chmod 755 bin/claude bin/opencode bin/codex bin/codex-code-mode-host
if [ -f /s/node ]; then
  cp /s/node bin/
  chmod 755 bin/node
fi
if [ -f /s/rg ]; then
  mkdir -p rg
  cp /s/rg rg/
  chmod 755 rg/rg
fi
if [ -f /s/agy ]; then
  cp /s/agy bin/
  chmod 755 bin/agy
fi
tar -xzf /s/gemini.tgz
mv package gemini
if [ -f /s/python.tgz ]; then
  mkdir vibe
  tar -xzf /s/python.tgz -C vibe
  cp -R /s/site-packages/. vibe/python/lib/` + pythonLib + `/site-packages/
  cp -R /s/scripts/. vibe/python/bin/
fi
touch complete`

// Mount is how an agent container gets the tools volume.
type Mount struct {
	Args []string // docker run flags that mount the volume read-only at Path
	// Env is for every agent container. DISABLE_AUTOUPDATER stops Claude
	// Code from updating itself on every run from a read-only volume
	// (review item 11), and AGY_CLI_DISABLE_AUTO_UPDATE Antigravity CLI
	// (checked with 1.5.26: its log says so and it asks no update host).
	Env []string
	// OpenCodeEnv is added for OpenCode and Gemini runs: on musl, the libraries
	// they need from the volume. Only for those runs, so the image's own
	// programs keep their libraries.
	OpenCodeEnv []string
	// Empty is a --mount without its dst: an empty read-only file, the
	// volume's own complete marker, to cover a file an agent may not read.
	Empty string
}

// Tools fills and mounts the tools volume.
type Tools struct {
	State string         // the host state folder: the lock and the downloads
	Exec  workspace.Exec // runs docker
	HTTP  *http.Client   // nil means http.DefaultClient
	// OnFill is called before an incomplete volume is filled, a slow
	// first-time step; nil: none.
	OnFill func()

	// Versions are the agent CLIs to mount; nil: the live ones (Current).
	Versions *Versions

	pins func(arch string, musl bool) (set, error) // nil: Versions' set; tests swap it
}

// Mount detects image's libc, fills the volume of the matching set if it
// isn't complete yet, and says how to mount it.
func (t *Tools) Mount(ctx context.Context, image string) (Mount, error) {
	x := t.Exec
	// The engine's arch, not the runner's: an amd64 runner can drive an
	// arm64 engine.
	arch, err := x(ctx, nil, "docker", "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return Mount{}, err
	}
	musl, err := detectMusl(ctx, x, image)
	if err != nil {
		return Mount{}, err
	}
	pins := t.pins
	if pins == nil {
		v := t.Versions
		if v == nil {
			cur := Current(t.State)
			v = &cur
		}
		pins = v.set
	}
	s, err := pins(strings.TrimSpace(arch), musl)
	if err != nil {
		return Mount{}, err
	}
	if err := t.fill(ctx, x, s); err != nil {
		return Mount{}, fmt.Errorf("tools volume %s: %w", s.volume(), err)
	}
	m := Mount{Args: []string{"-v", s.volume() + ":" + Path + ":ro"}, Env: []string{"DISABLE_AUTOUPDATER=1", "AGY_CLI_DISABLE_AUTO_UPDATE=true"},
		Empty: "type=volume,src=" + s.volume() + ",volume-subpath=complete,readonly"}
	if musl {
		m.OpenCodeEnv = []string{"LD_LIBRARY_PATH=" + Path + "/lib"}
	}
	return m, nil
}

// fill makes s's volume unless it is complete, behind a file lock so
// projects running in parallel fill it once and share it.
func (t *Tools) fill(ctx context.Context, x workspace.Exec, s set) error {
	vol := s.volume()
	dir := filepath.Join(t.State, "tools")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := config.Lock(toolsLock(t.State, vol))
	if err != nil {
		return err
	}
	defer unlock()
	// Under the lock, so Updater.prune never removes a volume between this
	// mount and its record.
	now := time.Now()
	if err := os.Chtimes(toolsLock(t.State, vol), now, now); err != nil {
		return err
	}
	// Only test's own exit 1 means not filled (or not completely). On any
	// other failure a run may still have the volume mounted: keep it.
	_, err = x(ctx, nil, "docker", "run", "--rm", "--network", "none", "-v", vol+":/t:ro", "--entrypoint", "test", workspace.GitImage, "-f", "/t/complete")
	if filled, err := workspace.ExitedZero(err); err != nil || filled {
		return err
	}

	if t.OnFill != nil {
		t.OnFill()
	}
	// Download and check everything before the volume is touched.
	staging := filepath.Join(dir, vol)
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := os.Mkdir(staging, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	hc := t.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	if err := Download(ctx, hc, s.ClaudeURL, filepath.Join(staging, "claude"), s.ClaudeSHA256); err != nil {
		return err
	}
	tgz := filepath.Join(staging, "opencode.tgz")
	if err := Download(ctx, hc, s.OpenCodeURL, tgz, s.OpenCodeSRI); err != nil {
		return err
	}
	if err := Extract(tgz, "package/bin/opencode", filepath.Join(staging, "opencode")); err != nil {
		return err
	}
	codexTgz := filepath.Join(staging, "codex.tgz")
	if err := Download(ctx, hc, s.CodexURL, codexTgz, s.CodexSHA256); err != nil {
		return err
	}
	if err := Extract(codexTgz, s.CodexBinary, filepath.Join(staging, "codex")); err != nil {
		return err
	}
	hostTgz := filepath.Join(staging, "codex-code-mode-host.tgz")
	if err := Download(ctx, hc, s.CodexHostURL, hostTgz, s.CodexHostSHA256); err != nil {
		return err
	}
	if err := Extract(hostTgz, s.CodexHostBinary, filepath.Join(staging, "codex-code-mode-host")); err != nil {
		return err
	}
	geminiTgz := filepath.Join(staging, "gemini.tgz")
	if err := Download(ctx, hc, s.GeminiURL, geminiTgz, s.GeminiSRI); err != nil {
		return err
	}
	if s.NodeURL != "" {
		nodeTgz := filepath.Join(staging, "node.tgz")
		if err := Download(ctx, hc, s.NodeURL, nodeTgz, s.NodeSHA256); err != nil {
			return err
		}
		if err := Extract(nodeTgz, s.NodeBinary, filepath.Join(staging, "node")); err != nil {
			return err
		}
	}
	if s.RgURL != "" {
		rgTgz := filepath.Join(staging, "rg.tgz")
		if err := Download(ctx, hc, s.RgURL, rgTgz, s.RgSHA256); err != nil {
			return err
		}
		if err := Extract(rgTgz, s.RgBinary, filepath.Join(staging, "rg")); err != nil {
			return err
		}
	}
	if s.AgyURL != "" {
		agyTgz := filepath.Join(staging, "agy.tgz")
		if err := Download(ctx, hc, s.AgyURL, agyTgz, s.AgySRI); err != nil {
			return err
		}
		if err := Extract(agyTgz, agyBinary, filepath.Join(staging, "agy")); err != nil {
			return err
		}
	}
	if s.PythonURL != "" {
		if err := Download(ctx, hc, s.PythonURL, filepath.Join(staging, "python.tgz"), s.PythonSHA256); err != nil {
			return err
		}
		if err := installWheels(ctx, hc, s.VibeWheels, filepath.Join(staging, "site-packages"), filepath.Join(staging, "scripts")); err != nil {
			return err
		}
	}

	steps := [][]string{
		{"docker", "volume", "rm", "--force", vol},
		{"docker", "volume", "create", vol},
	}
	if s.Musl {
		steps = append(steps, []string{"docker", "run", "--rm", "--platform", "linux/" + s.Arch, "--network", "none", "-v", vol + ":/t",
			"--entrypoint", "sh", muslLibsImage, "-c", "mkdir -p /t/lib /t/bin && cp -L /usr/lib/libstdc++.so.6 /usr/lib/libgcc_s.so.1 /t/lib/ && cp /usr/local/bin/node /t/bin/node"})
	}
	steps = append(steps, []string{"docker", "run", "--rm", "-v", vol + ":/t", "-v", staging + ":/s:ro",
		"--entrypoint", "sh", workspace.GitImage, "-c", fillScript})
	for _, argv := range steps {
		if _, err := x(ctx, nil, argv...); err != nil {
			return err
		}
	}
	return nil
}

// set is the tools for one platform; its hash names its volume.
type set struct {
	Arch, Platform                                 string
	Musl                                           bool
	ClaudeURL, ClaudeSHA256                        string
	OpenCodeURL, OpenCodeSRI                       string
	CodexURL, CodexSHA256, CodexBinary             string
	CodexHostURL, CodexHostSHA256, CodexHostBinary string
	GeminiURL, GeminiSRI                           string
	NodeURL, NodeSHA256, NodeBinary                string
	RgURL, RgSHA256, RgBinary                      string
	LibsImage                                      string
	// PythonURL is empty without Vibe: on musl, or before its first release.
	PythonURL, PythonSHA256 string
	VibeWheels              []Wheel
	// AgyURL is empty without Antigravity CLI, as in a set from before it.
	AgyURL, AgySRI string
}

// set is v's set for a Docker engine arch (amd64 or arm64) and libc, with
// Node and ripgrep from pins.go.
func (v Versions) set(arch string, musl bool) (set, error) {
	a := map[string]string{"amd64": "x64", "arm64": "arm64"}[arch]
	if a == "" {
		return set{}, fmt.Errorf("no tools for arch %q", arch)
	}
	p := "linux-" + a
	if musl {
		p += "-musl"
	}
	target := codexTargets[arch]
	cb := "codex-" + target
	chb := "codex-code-mode-host-" + target
	s := set{
		Arch: arch, Platform: p, Musl: musl,
		ClaudeURL:       "https://downloads.claude.ai/claude-code-releases/" + v.Claude + "/" + p + "/claude",
		ClaudeSHA256:    v.ClaudeSHA256[p],
		OpenCodeURL:     "https://registry.npmjs.org/opencode-" + p + "/-/opencode-" + p + "-" + v.OpenCode + ".tgz",
		OpenCodeSRI:     v.OpenCodeSRI[p],
		CodexURL:        "https://github.com/openai/codex/releases/download/rust-v" + v.Codex + "/" + cb + ".tar.gz",
		CodexSHA256:     v.CodexSHA256[arch],
		CodexBinary:     cb,
		CodexHostURL:    "https://github.com/openai/codex/releases/download/rust-v" + v.Codex + "/" + chb + ".tar.gz",
		CodexHostSHA256: v.CodexHostSHA256[arch],
		CodexHostBinary: chb,
		GeminiURL:       "https://registry.npmjs.org/@google/gemini-cli/-/gemini-cli-" + v.Gemini + ".tgz",
		GeminiSRI:       v.GeminiSRI,
		LibsImage:       muslLibsImage,
	}
	if !musl {
		dir := "node-v" + NodeVersion + "-linux-" + a
		s.NodeURL = "https://nodejs.org/dist/v" + NodeVersion + "/" + dir + ".tar.gz"
		s.NodeSHA256 = nodeSHA256[arch]
		s.NodeBinary = dir + "/bin/node"
	}
	// OpenCode downloads the same targets (1.19.5); none runs on arm64 musl.
	rgTarget := map[string]string{"amd64": "x86_64-unknown-linux-musl", "arm64": "aarch64-unknown-linux-gnu"}[arch]
	if arch == "amd64" || !musl {
		dir := "ripgrep-" + RipgrepVersion + "-" + rgTarget
		s.RgURL = "https://github.com/BurntSushi/ripgrep/releases/download/" + RipgrepVersion + "/" + dir + ".tar.gz"
		s.RgSHA256 = ripgrepSHA256[rgTarget]
		s.RgBinary = dir + "/rg"
	}
	if v.Agy != "" {
		s.AgyURL, s.AgySRI = agyURL(v.Agy, v.AgyBuild, p), v.AgySRI[p]
	}
	if !musl && v.Vibe != "" {
		s.PythonURL = "https://github.com/astral-sh/python-build-standalone/releases/download/" + PythonBuild + "/cpython-" + PythonVersion + "+" + PythonBuild + "-" + vibeTargets[arch] + "-unknown-linux-gnu-install_only_stripped.tar.gz"
		s.PythonSHA256 = pythonSHA256[arch]
		s.VibeWheels = v.VibeWheels[arch]
	}
	return s, nil
}

func (s set) volume() string {
	h := sha256.Sum256(fmt.Appendf(nil, "%+v", s))
	return name.Name + "-tools-" + hex.EncodeToString(h[:6])
}

// downloadTime is how long one file of the tools volume may take, so a server
// that stops sending does not hold the volume's lock forever. The largest,
// Claude Code, is some 330 MB: that fits on a line of 1.5 Mbit/s.
const downloadTime = 30 * time.Minute

// Download fetches url into dst and keeps it only if it matches sum: a hex
// SHA-256, or an npm integrity "sha512-<base64>". It fails after downloadTime.
func Download(ctx context.Context, hc *http.Client, url, dst, sum string) error {
	ctx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()
	return download(ctx, hc, url, dst, sum, 0)
}

// download is Download that refuses a body over limit bytes; 0: no limit.
func download(ctx context.Context, hc *http.Client, url, dst, sum string, limit int64) error {
	var h hash.Hash
	var encode func([]byte) string
	if b64, ok := strings.CutPrefix(sum, "sha512-"); ok {
		h, encode, sum = sha512.New(), base64.StdEncoding.EncodeToString, b64
	} else {
		h, encode = sha256.New(), hex.EncodeToString
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var body io.Reader = resp.Body
	if limit > 0 {
		body = io.LimitReader(resp.Body, limit+1)
	}
	n, err := io.Copy(io.MultiWriter(f, h), body)
	if err != nil {
		err = fmt.Errorf("download %s: %w", url, err) // a deadline's own error names no file
	}
	if err == nil && limit > 0 && n > limit {
		err = fmt.Errorf("download %s: larger than %d bytes, refused", url, limit)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && encode(h.Sum(nil)) != sum {
		err = fmt.Errorf("download %s: hash mismatch, refused", url)
	}
	if err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// Extract writes the regular file entry of the gzipped tarball src to dst.
func Extract(src, entry, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: no %s", src, entry)
		}
		if err != nil {
			return err
		}
		if hdr.Name != entry || hdr.Typeflag != tar.TypeReg {
			continue
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	}
}
