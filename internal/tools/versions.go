package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Clients are the agent CLIs of the tools volume, as a team's agent names
// its client.
var Clients = []string{"agy", "claude", "codex", "gemini", "opencode", "vibe"}

// Versions are the agent CLIs of a tools volume, each with the hashes its
// vendor publishes. The runner resolves them from the vendors' release
// channels and makes them live once they pass a check (CLR-317, decision
// 2026-11-27-agent-cli-updates); Node and ripgrep stay in pins.go.
type Versions struct {
	Claude       string            `json:"claude"`
	ClaudeSHA256 map[string]string `json:"claude_sha256"` // by platform: linux-x64, linux-arm64, each also -musl
	OpenCode     string            `json:"opencode"`
	OpenCodeSRI  map[string]string `json:"opencode_sri"` // by platform
	Codex        string            `json:"codex"`
	CodexSHA256  map[string]string `json:"codex_sha256"` // by arch: amd64, arm64
	// CodexHostSHA256 is per arch, the code-mode host of the same release.
	CodexHostSHA256 map[string]string `json:"codex_host_sha256"`
	Gemini          string            `json:"gemini"`
	GeminiSRI       string            `json:"gemini_sri"`
	// Vibe is Mistral Vibe's PyPI release; "": none, as pins.go has none and
	// a release that failed its check is left out. VibeWheels are, per arch,
	// the wheels of Vibe and of every package it pins, for PythonVersion on
	// glibc (decision 2026-12-07-vibe-tools-volume).
	Vibe       string             `json:"vibe,omitempty"`
	VibeWheels map[string][]Wheel `json:"vibe_wheels,omitempty"`
	// Agy is Antigravity CLI's release, AgyBuild the build number of its
	// tarballs' path and AgySRI their SHA-512 by platform (agy.go); "":
	// none, as in a state file from before it.
	Agy      string            `json:"agy,omitempty"`
	AgyBuild string            `json:"agy_build,omitempty"`
	AgySRI   map[string]string `json:"agy_sri,omitempty"`
}

// Wheel is a wheel file on PyPI and its SHA-256, as PyPI lists them.
type Wheel struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// Version is v's version of client; "" for another name.
func (v Versions) Version(client string) string {
	return map[string]string{"claude": v.Claude, "opencode": v.OpenCode, "codex": v.Codex, "gemini": v.Gemini, "vibe": v.Vibe, "agy": v.Agy}[client]
}

// String names each client's version, for log lines.
func (v Versions) String() string {
	return fmt.Sprintf("agy %s, claude %s, codex %s, gemini %s, opencode %s, vibe %s", cmp.Or(v.Agy, "none"), v.Claude, v.Codex, v.Gemini, v.OpenCode, cmp.Or(v.Vibe, "none"))
}

// same says a and b fill the same volumes. fmt prints maps sorted.
func same(a, b Versions) bool { return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b) }

// with is v with old's version of each client in clients.
func (v Versions) with(old Versions, clients []string) Versions {
	for _, c := range clients {
		switch c {
		case "claude":
			v.Claude, v.ClaudeSHA256 = old.Claude, old.ClaudeSHA256
		case "opencode":
			v.OpenCode, v.OpenCodeSRI = old.OpenCode, old.OpenCodeSRI
		case "codex":
			v.Codex, v.CodexSHA256, v.CodexHostSHA256 = old.Codex, old.CodexSHA256, old.CodexHostSHA256
		case "gemini":
			v.Gemini, v.GeminiSRI = old.Gemini, old.GeminiSRI
		case "vibe":
			v.Vibe, v.VibeWheels = old.Vibe, old.VibeWheels
		case "agy":
			v.Agy, v.AgyBuild, v.AgySRI = old.Agy, old.AgyBuild, old.AgySRI
		}
	}
	return v
}

var (
	// VersionPat is a version the runner accepts from a vendor or a pin:
	// it becomes part of a URL.
	VersionPat = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}(-[0-9A-Za-z.]{1,40})?$`)
	sha256Pat  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sriPat     = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	// wheelURL is a wheel file on PyPI's file host; fill names its download
	// by number, never by this name.
	wheelURL = regexp.MustCompile(`^https://files\.pythonhosted\.org/packages/[0-9a-f/]+/[A-Za-z0-9_.+!-]+\.whl$`)
)

var (
	platforms    = []string{"linux-x64", "linux-arm64", "linux-x64-musl", "linux-arm64-musl"}
	codexTargets = map[string]string{"amd64": "x86_64-unknown-linux-musl", "arm64": "aarch64-unknown-linux-musl"}
)

// valid checks every version and hash, so a vendor's odd answer or a
// damaged state file never reaches a URL or a volume.
func (v Versions) valid() error {
	for _, c := range Clients {
		if c == "vibe" && v.Vibe == "" && v.VibeWheels == nil || c == "agy" && v.Agy == "" && v.AgyBuild == "" && v.AgySRI == nil {
			continue
		}
		if err := v.validClient(c); err != nil {
			return fmt.Errorf("%s: %w", c, err)
		}
	}
	return nil
}

// validClient checks client c's version and hashes.
func (v Versions) validClient(c string) error {
	if !VersionPat.MatchString(v.Version(c)) {
		return fmt.Errorf("bad version %q", v.Version(c))
	}
	switch c {
	case "claude":
		return validHashes(sha256Pat, v.ClaudeSHA256, platforms)
	case "opencode":
		return validHashes(sriPat, v.OpenCodeSRI, platforms)
	case "codex":
		arches := slices.Sorted(maps.Keys(codexTargets)) // so the same refusal has the same words each time
		return cmp.Or(validHashes(sha256Pat, v.CodexSHA256, arches), validHashes(sha256Pat, v.CodexHostSHA256, arches))
	case "gemini":
		if !sriPat.MatchString(v.GeminiSRI) {
			return errors.New("no hash")
		}
	case "agy":
		if !agyBuildPat.MatchString(v.AgyBuild) {
			return fmt.Errorf("bad build %q", v.AgyBuild)
		}
		return validHashes(sriPat, v.AgySRI, platforms)
	case "vibe":
		for arch := range codexTargets {
			if len(v.VibeWheels[arch]) == 0 {
				return fmt.Errorf("no wheels for %s", arch)
			}
			for _, w := range v.VibeWheels[arch] {
				if !wheelURL.MatchString(w.URL) || !sha256Pat.MatchString(w.SHA256) {
					return fmt.Errorf("bad wheel %q", w.URL)
				}
			}
		}
	}
	return nil
}

// validHashes says each of keys has a hash of the form pat.
func validHashes(pat *regexp.Regexp, hashes map[string]string, keys []string) error {
	for _, k := range keys {
		if !pat.MatchString(hashes[k]) {
			return fmt.Errorf("no hash for %s", k)
		}
	}
	return nil
}

// The vendors' release channels; variables so tests can serve them.
var (
	claudeReleases = "https://downloads.claude.ai/claude-code-releases"
	npmRegistry    = "https://registry.npmjs.org"
	githubAPI      = "https://api.github.com"
	pypi           = "https://pypi.org/pypi"
)

// Resolve asks each vendor for its latest release, or the version pins
// holds for the client, and the hashes it publishes for it. Each client is
// resolved on its own (decision 2026-12-22-cli-updates-per-vendor): one whose
// release cannot be read, or whose answer is refused, is in unread with why
// and has no version in v. The error is a bad pin's only.
func Resolve(ctx context.Context, hc *http.Client, pins map[string]string) (v Versions, unread map[string]error, err error) {
	for c, p := range pins {
		if !slices.Contains(Clients, c) || !VersionPat.MatchString(p) || c == "agy" {
			return Versions{}, nil, fmt.Errorf("bad pin %s %q", c, p)
		}
	}
	unread = map[string]error{}
	for _, c := range Clients {
		r, err := resolveClient(ctx, hc, c, pins[c])
		if err == nil {
			err = r.validClient(c)
		}
		if err != nil {
			unread[c] = err
			continue
		}
		v = v.with(r, []string{c})
	}
	return v, unread, nil
}

// resolveClient is client c's release alone: Claude Code's stable channel
// (Willem, CLR-317; Updater.update may go ahead to its latest one) and the
// release's manifest.json, npm's latest dist-tag and dist.integrity for
// OpenCode and Gemini CLI, and Codex's latest GitHub release with its assets'
// digests, Mistral Vibe's latest PyPI release with its pinned packages'
// wheels (resolveVibe), and Antigravity CLI's release in Google's manifests
// (resolveAgy). Those name only the latest release, so Antigravity CLI takes
// no pin.
func resolveClient(ctx context.Context, hc *http.Client, c, pin string) (v Versions, err error) {
	switch c {
	case "claude":
		v.Claude, v.ClaudeSHA256, err = resolveClaude(ctx, hc, cmp.Or(pin, "stable"))
	case "opencode":
		v.OpenCode, v.OpenCodeSRI, err = resolveOpenCode(ctx, hc, cmp.Or(pin, "latest"))
	case "codex":
		v.Codex, v.CodexSHA256, v.CodexHostSHA256, err = resolveCodex(ctx, hc, pin)
	case "gemini":
		var g npmVersion
		err = getJSON(ctx, hc, npmRegistry+"/@google/gemini-cli/"+cmp.Or(pin, "latest"), &g)
		if err == nil && pin != "" && g.Version != pin {
			err = fmt.Errorf("got %q, not %s", g.Version, pin)
		}
		v.Gemini, v.GeminiSRI = g.Version, g.Dist.Integrity
	case "vibe":
		v.Vibe, v.VibeWheels, err = resolveVibe(ctx, hc, pin)
	case "agy":
		v.Agy, v.AgyBuild, v.AgySRI, err = resolveAgy(ctx, hc)
	}
	return v, err
}

// resolveOpenCode resolves OpenCode's version ver, or its dist-tag "latest".
func resolveOpenCode(ctx context.Context, hc *http.Client, ver string) (string, map[string]string, error) {
	sri := map[string]string{}
	for _, p := range platforms {
		var n npmVersion
		if err := getJSON(ctx, hc, npmRegistry+"/opencode-"+p+"/"+ver, &n); err != nil {
			return "", nil, err
		}
		// The first platform's latest names the version of all four.
		if ver == "latest" {
			if !VersionPat.MatchString(n.Version) {
				return "", nil, fmt.Errorf("bad version %q", n.Version)
			}
			ver = n.Version
		}
		if n.Version != ver {
			return "", nil, fmt.Errorf("opencode-%s is %q, not %s", p, n.Version, ver)
		}
		sri[p] = n.Dist.Integrity
	}
	return ver, sri, nil
}

// npmVersion is the part of an npm registry version document the runner reads.
type npmVersion struct {
	Version string `json:"version"`
	Dist    struct {
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

// resolveClaude resolves Claude Code's version ver, or its channel ver:
// "stable" or "latest", which VersionPat never matches.
func resolveClaude(ctx context.Context, hc *http.Client, ver string) (string, map[string]string, error) {
	if ver == "stable" || ver == "latest" {
		b, err := get(ctx, hc, claudeReleases+"/"+ver)
		if err != nil {
			return "", nil, err
		}
		ver = strings.TrimSpace(string(b))
	}
	if !VersionPat.MatchString(ver) {
		return "", nil, fmt.Errorf("bad version %q", ver)
	}
	var m struct {
		Version   string `json:"version"`
		Platforms map[string]struct {
			Checksum string `json:"checksum"`
		} `json:"platforms"`
	}
	if err := getJSON(ctx, hc, claudeReleases+"/"+ver+"/manifest.json", &m); err != nil {
		return "", nil, err
	}
	if m.Version != ver {
		return "", nil, fmt.Errorf("manifest of %s is for %q", ver, m.Version)
	}
	sums := map[string]string{}
	for _, p := range platforms {
		sums[p] = m.Platforms[p].Checksum
	}
	return ver, sums, nil
}

func resolveCodex(ctx context.Context, hc *http.Client, pin string) (string, map[string]string, map[string]string, error) {
	url := githubAPI + "/repos/openai/codex/releases/latest"
	if pin != "" {
		url = githubAPI + "/repos/openai/codex/releases/tags/rust-v" + pin
	}
	var r struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := getJSON(ctx, hc, url, &r); err != nil {
		return "", nil, nil, err
	}
	ver, ok := strings.CutPrefix(r.Tag, "rust-v")
	if !ok || !VersionPat.MatchString(ver) || pin != "" && ver != pin {
		return "", nil, nil, fmt.Errorf("unexpected release %q", r.Tag)
	}
	digest := func(asset string) string {
		for _, a := range r.Assets {
			if a.Name == asset {
				return strings.TrimPrefix(a.Digest, "sha256:")
			}
		}
		return ""
	}
	bin, host := map[string]string{}, map[string]string{}
	for arch, target := range codexTargets {
		bin[arch] = digest("codex-" + target + ".tar.gz")
		host[arch] = digest("codex-code-mode-host-" + target + ".tar.gz")
	}
	return ver, bin, host, nil
}

// maxReleaseBody is the most of a vendor's answer Resolve reads; Codex's
// release lists some hundred assets.
const maxReleaseBody = 8 << 20

func get(ctx context.Context, hc *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxReleaseBody))
}

func getJSON(ctx context.Context, hc *http.Client, url string, v any) error {
	b, err := get(ctx, hc, url)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}

// live is the state file of the agent CLIs new runs take, and the ones
// before, kept for a rollback.
type live struct {
	Current  *Versions `json:"current"`
	Previous *Versions `json:"previous,omitempty"`
	// Ahead marks a live Claude Code that is a latest release taken for a
	// new model; nil: it follows stable (decision 2026-12-21-claude-ahead-of-stable).
	Ahead *Ahead `json:"claude_ahead,omitempty"`
}

// Ahead is the latest release of Claude Code the runner took ahead of
// stable, and the models it listed that the live one lacked.
type Ahead struct {
	Version string   `json:"version"`
	Models  []string `json:"models"`
}

// compareVersions compares two versions VersionPat accepts by their numbers,
// part by part; a suffix is not compared.
func compareVersions(a, b string) int {
	num := func(v string) []int {
		v, _, _ = strings.Cut(v, "-")
		var n []int
		for p := range strings.SplitSeq(v, ".") {
			i, _ := strconv.Atoi(p)
			n = append(n, i)
		}
		return n
	}
	return slices.Compare(num(a), num(b))
}

func liveFile(state string) string { return filepath.Join(state, "tools", "versions.json") }

// loadLive reads the state file; a missing or damaged one is empty.
func loadLive(state string) live {
	var l live
	b, err := os.ReadFile(liveFile(state))
	if err != nil || json.Unmarshal(b, &l) != nil || l.Current == nil || l.Current.valid() != nil {
		return live{}
	}
	if l.Previous != nil && l.Previous.valid() != nil {
		l.Previous = nil
	}
	if l.Ahead != nil && !VersionPat.MatchString(l.Ahead.Version) {
		l.Ahead = nil
	}
	return l
}

// Current is the agent CLIs new runs take: the last ones that passed their
// check, else pins.go's.
func Current(state string) Versions {
	if l := loadLive(state); l.Current != nil {
		return *l.Current
	}
	return Pinned()
}

// ClaudeAhead is the mark of a live Claude Code taken ahead of stable; nil:
// it follows stable (decision 2026-12-21-claude-ahead-of-stable).
func ClaudeAhead(state string) *Ahead { return loadLive(state).Ahead }

// saveLive replaces the state file at once, so a reader never sees half.
func saveLive(state string, l live) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(liveFile(state)), 0o700); err != nil {
		return err
	}
	tmp := liveFile(state) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, liveFile(state))
}

// updateEvery is how often the runner looks for new agent CLIs after the
// first time (CLR-317), as often as the client detection.
const updateEvery = time.Hour

// toolsUnused is how long a tools volume of neither the current nor the
// previous versions is kept after its last mount. shortcut: a run holds its
// mount from its start, so one that runs longer than this after two
// updates loses its CLIs; track runs' volumes when runs get that long.
const toolsUnused = 24 * time.Hour

// toolsVolume matches the volumes set.volume names.
var toolsVolume = regexp.MustCompile("^" + name.Name + `-tools-[0-9a-f]{12}$`)

// Updater keeps the agent CLIs current: it resolves the vendors' releases,
// has Check try them and makes them live for the runs that start after.
type Updater struct {
	State string         // the host state folder
	Exec  workspace.Exec // runs docker
	HTTP  *http.Client   // asks the vendors
	Pins  map[string]string
	// Check fills the tools volume of v and returns the clients whose CLI in
	// it failed; an error means it could not check.
	Check func(ctx context.Context, v Versions) (failed []string, err error)
	// NewModels fills the tools volume of v and returns the models its
	// Claude Code lists that a running project's live one does not; an error
	// means it could not list them, ErrNotAsked that no project could ask.
	NewModels func(ctx context.Context, v Versions) (models []string, err error)
	// Switched is called after new versions went live; nil: none.
	Switched func(ctx context.Context)
	Failures *Failures // counts each update's failed CLIs
	Log      *slog.Logger

	// noNew is the latest Claude Code whose models were all live, not
	// asked again: its volume is filled once.
	noNew string
}

// firstUpdate is how long after start the first update waits, so the
// projects' first detection and model lists, which Check compares with,
// are there. shortcut: a fixed wait; wait for the projects' first lists if
// a check at start keeps missing them.
const firstUpdate = 5 * time.Minute

// Run updates firstUpdate after start and then every updateEvery until ctx
// is done.
func (u *Updater) Run(ctx context.Context) {
	wait := time.NewTimer(firstUpdate)
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return
	case <-wait.C:
	}
	t := time.NewTicker(updateEvery)
	defer t.Stop()
	for u.update(ctx); ; u.update(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// update makes the resolved versions live once they pass the check. A
// client whose release cannot be read, or that fails the check, keeps its
// live version and is tried again at the next update; the others go live
// without it (decision 2026-12-22-cli-updates-per-vendor). Claude Code goes
// ahead of stable to its latest release for a new model, and holds there
// until stable catches up (decision 2026-12-21-claude-ahead-of-stable).
// Failures log, and count per client in u.Failures; an update that ctx cut
// short, or that a bad pin stopped, says nothing of any client and does not.
func (u *Updater) update(ctx context.Context) {
	l := loadLive(u.State)
	cur := Current(u.State)
	keep := []Versions{cur}
	if l.Previous != nil {
		keep = append(keep, *l.Previous)
	}
	defer func() { u.prune(ctx, keep) }()
	resolved, unread, err := Resolve(ctx, u.HTTP, u.Pins)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		u.Log.Warn("agent CLI releases not resolved, keeping the live ones", "live", cur.String(), "err", err)
		return
	}
	fails := map[string]Failure{}
	for _, c := range Clients {
		if err := unread[c]; err != nil {
			fails[c] = Failure{Err: err}
			u.Log.Warn("agent CLI release not read, keeping the live version", "client", c, "live", cmp.Or(cur.Version(c), "none"), "err", err)
			resolved = resolved.with(cur, []string{c})
		}
	}
	keep = append(keep, resolved) // its volume is filled: the next try need not download it again
	pinned := u.Pins["claude"] != ""
	// Without stable's or the pin's release, resolved has the live Claude
	// Code: that is no return to stable, and nothing to go ahead of.
	claudeRead := unread["claude"] == nil
	if l.Ahead != nil && claudeRead && (pinned || compareVersions(resolved.Claude, l.Ahead.Version) >= 0) {
		u.Log.Info("Claude Code follows stable again", "ahead", l.Ahead.Version, "stable", resolved.Claude, "pinned", pinned)
		l.Ahead = nil
		if err := saveLive(u.State, l); err != nil {
			u.Log.Warn("Claude Code's return to stable not saved", "err", err)
		}
	}
	base := resolved // the candidate without a jump
	if l.Ahead != nil {
		base = base.with(cur, []string{"claude"}) // held: stable is older
	}
	cand, ahead, jump := base, l.Ahead, false
	if !pinned && claudeRead {
		next, models, err := u.latest(ctx, base, cur)
		if err != nil {
			fails["claude"] = Failure{Version: next.Claude, Err: err}
		}
		if len(models) > 0 {
			cand, ahead, jump = next, &Ahead{Version: next.Claude, Models: models}, true
		}
	}
	// notLive counts every new release of cand as failed by err.
	notLive := func(err error) {
		for _, c := range Clients {
			if cand.Version(c) != cur.Version(c) {
				fails[c] = Failure{Version: cand.Version(c), Err: err}
			}
		}
		u.Failures.Record(cur, fails)
	}
	for !same(cand, cur) {
		failed, err := u.Check(ctx, cand)
		if err != nil && jump {
			u.Log.Warn("Claude Code latest not checked, trying without it", "version", cand.Claude, "err", err)
			fails["claude"] = Failure{Version: cand.Claude, Err: err}
			cand, ahead, jump = cand.with(base, []string{"claude"}), l.Ahead, false
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				u.Log.Warn("agent CLI update not checked, keeping the live ones", "new", cand.String(), "err", err)
				notLive(err)
			}
			return
		}
		// A client the update leaves as it is did not fail by it.
		failed = slices.DeleteFunc(failed, func(c string) bool { return cand.Version(c) == cur.Version(c) })
		if jump && slices.Contains(failed, "claude") {
			// A latest that fails must not stop stable's Claude Code, which
			// has its own check to pass.
			u.Log.Warn("Claude Code latest failed its check, trying without it", "version", cand.Claude)
			fails["claude"] = Failure{Version: cand.Claude}
			cand, ahead, jump = cand.with(base, []string{"claude"}), l.Ahead, false
			continue
		}
		if len(failed) == 0 {
			if err := saveLive(u.State, live{Current: &cand, Previous: &cur, Ahead: ahead}); err != nil {
				u.Log.Warn("agent CLI update not saved, keeping the live ones", "err", err)
				notLive(err)
				return
			}
			u.Failures.Record(cand, fails)
			keep = []Versions{cand, cur, resolved}
			if jump {
				u.Log.Info("Claude Code goes ahead of stable for a new model", "version", cand.Claude, "models", ahead.Models, "stable", resolved.Claude)
			}
			u.Log.Info("agent CLIs updated for the next runs", "live", cand.String(), "previous", cur.String())
			if u.Switched != nil {
				u.Switched(ctx)
			}
			return
		}
		for _, c := range failed {
			u.Log.Warn("agent CLI update failed its check, keeping the live version", "client", c, "new", cand.Version(c), "live", cur.Version(c))
			fails[c] = Failure{Version: cand.Version(c)}
		}
		cand = cand.with(cur, failed)
	}
	if ctx.Err() == nil {
		u.Failures.Record(cur, fails)
	}
}

// latest is cand with Claude Code's latest release, and the models it lists
// that a running project's live one lacks, when it is newer than both cur's
// and cand's; no models: no jump. A failure is a warning, and the next update
// tries again; with an error the Versions' Claude Code is the latest that
// could not be listed, "" when it could not be read.
func (u *Updater) latest(ctx context.Context, cand, cur Versions) (Versions, []string, error) {
	ver, sums, err := resolveClaude(ctx, u.HTTP, "latest")
	if err != nil {
		if ctx.Err() == nil {
			u.Log.Warn("Claude Code latest not resolved", "err", err)
		}
		return Versions{}, nil, err
	}
	if ver == u.noNew || compareVersions(ver, cur.Claude) <= 0 || compareVersions(ver, cand.Claude) <= 0 {
		return cand, nil, nil
	}
	cand.Claude, cand.ClaudeSHA256 = ver, sums
	if err := cand.valid(); err != nil {
		u.Log.Warn("Claude Code latest refused", "version", ver, "err", err)
		return Versions{}, nil, err
	}
	models, err := u.NewModels(ctx, cand)
	if err != nil {
		if ctx.Err() == nil {
			u.Log.Warn("models of Claude Code latest not listed", "version", ver, "err", err)
		}
		if errors.Is(err, ErrNotAsked) {
			err = nil
		}
		return cand, nil, err
	}
	if len(models) == 0 {
		u.noNew = ver
	}
	return cand, models, nil
}

// prune removes the tools volumes of sets other than keep's that no mount
// used for toolsUnused, each behind its lock, as Skills.Tidy does. A volume
// in use stays: no --force. Failures only log.
func (u *Updater) prune(ctx context.Context, keep []Versions) {
	kept := map[string]bool{}
	for _, v := range keep {
		for arch := range codexTargets {
			for _, musl := range []bool{false, true} {
				if s, err := v.set(arch, musl); err == nil {
					kept[s.volume()] = true
				}
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(u.State, "tools"), 0o700); err != nil {
		u.Log.Warn("tools volumes not pruned", "err", err)
		return
	}
	out, err := u.Exec(ctx, nil, "docker", "volume", "ls", "--quiet", "--filter", "name="+name.Name+"-tools-")
	if err != nil {
		u.Log.Warn("tools volumes not listed", "err", err)
		return
	}
	for _, vol := range strings.Fields(out) {
		if !toolsVolume.MatchString(vol) || kept[vol] {
			continue
		}
		if err := u.remove(ctx, vol); err != nil {
			u.Log.Info("old tools volume not removed", "volume", vol, "err", err)
		}
	}
}

func (u *Updater) remove(ctx context.Context, vol string) error {
	unlock, err := config.Lock(toolsLock(u.State, vol))
	if err != nil {
		return err
	}
	defer unlock()
	fi, err := os.Stat(toolsLock(u.State, vol))
	if err != nil || time.Since(fi.ModTime()) < toolsUnused {
		return err // used lately, or lock just made the record
	}
	if _, err := u.Exec(ctx, nil, "docker", "volume", "rm", vol); err != nil {
		return err
	}
	u.Log.Info("old tools volume removed", "volume", vol)
	return nil
}

// toolsLock is vol's lock file, whose time is its last mount.
func toolsLock(state, vol string) string { return filepath.Join(state, "tools", vol+".lock") }
