package tools

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Mistral Vibe in the tools volume (decision 2026-12-07-vibe-tools-volume):
// a standalone CPython from pins.go, with Vibe's wheels and those of every
// package Vibe pins unpacked into its site-packages, as pip would, but on the
// host and without running anything from them.

// VibeBin is where agent containers find Vibe's console scripts (vibe,
// vibe-app-server) and its python3. Only a glibc set has it.
const VibeBin = Path + "/vibe/python/bin"

// vibeTargets are the wheels' and Python's arch per Docker engine arch.
var vibeTargets = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}

// pypiRelease is the part of PyPI's JSON of one release that resolveVibe reads.
type pypiRelease struct {
	Info struct {
		Version      string   `json:"version"`
		RequiresDist []string `json:"requires_dist"`
	} `json:"info"`
	URLs []struct {
		Filename string `json:"filename"`
		URL      string `json:"url"`
		Digests  struct {
			SHA256 string `json:"sha256"`
		} `json:"digests"`
	} `json:"urls"`
}

// vibeCache is the last release resolveVibe resolved: a release's files do
// not change, so the hourly update asks PyPI only for the latest version
// until Vibe has a new one.
var vibeCache struct {
	sync.Mutex
	version string
	wheels  map[string][]Wheel
}

// resolveVibe is Mistral Vibe's latest PyPI release, or pin, and per arch
// the wheels of it and of every package it requires. Vibe pins each
// requirement to one version, the whole tree (checked with 3.2.1), so this
// resolves nothing itself: a requirement that is not "==", or a marker it
// cannot read, refuses the release.
func resolveVibe(ctx context.Context, hc *http.Client, pin string) (string, map[string][]Wheel, error) {
	var rel pypiRelease
	url := pypi + "/mistral-vibe/json"
	if pin != "" {
		url = pypi + "/mistral-vibe/" + pin + "/json"
	}
	if err := getJSON(ctx, hc, url, &rel); err != nil {
		return "", nil, err
	}
	ver := rel.Info.Version
	if !VersionPat.MatchString(ver) || pin != "" && ver != pin {
		return "", nil, fmt.Errorf("unexpected release %q", ver)
	}
	vibeCache.Lock()
	defer vibeCache.Unlock()
	if vibeCache.version == ver {
		return ver, maps.Clone(vibeCache.wheels), nil
	}
	rels, names := []pypiRelease{rel}, []string{"mistral-vibe"}
	for _, req := range rel.Info.RequiresDist {
		name, v, ok, err := requirement(req)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			continue
		}
		var dep pypiRelease
		if err := getJSON(ctx, hc, pypi+"/"+name+"/"+v+"/json", &dep); err != nil {
			return "", nil, err
		}
		rels, names = append(rels, dep), append(names, name)
	}
	wheels := map[string][]Wheel{}
	for _, arch := range slices.Sorted(maps.Keys(vibeTargets)) { // so the same refusal has the same words each time
		target := vibeTargets[arch]
		for i, r := range rels {
			best, rank := -1, 0
			for j, u := range r.URLs {
				if k, ok := wheelRank(u.Filename, target); ok && (best < 0 || k < rank) {
					best, rank = j, k
				}
			}
			if best < 0 {
				return "", nil, fmt.Errorf("no wheel of %s %s for %s on %s", names[i], r.Info.Version, pythonTag, target)
			}
			u := r.URLs[best]
			wheels[arch] = append(wheels[arch], Wheel{URL: u.URL, SHA256: u.Digests.SHA256})
		}
	}
	vibeCache.version, vibeCache.wheels = ver, wheels
	return ver, maps.Clone(wheels), nil
}

var (
	// pypiName and pypiVersion are what a requirement may name, as they go
	// into a URL: PEP 508 names and PEP 440 versions.
	pypiName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	pypiVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+!]{0,39}$`)
	// marker is the one form of environment marker Vibe's requirements use.
	marker = regexp.MustCompile(`^(sys_platform|platform_python_implementation|implementation_name|extra) *(==|!=) *"([^"]*)"$`)
	// markerEnv is the agent container's Python: CPython on Linux, no extras.
	markerEnv = map[string]string{"sys_platform": "linux", "platform_python_implementation": "CPython", "implementation_name": "cpython", "extra": ""}
)

// requirement reads one requires_dist entry, "name==version[; marker]":
// its name and version, and whether the agent container's Python needs it.
func requirement(req string) (name, version string, needed bool, err error) {
	spec, cond, hasCond := strings.Cut(req, ";")
	name, version, ok := strings.Cut(strings.TrimSpace(spec), "==")
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if !ok || !pypiName.MatchString(name) || !pypiVersion.MatchString(version) {
		return "", "", false, fmt.Errorf("requirement %q is not one exact version", req)
	}
	if !hasCond {
		return name, version, true, nil
	}
	m := marker.FindStringSubmatch(strings.TrimSpace(cond))
	if m == nil {
		return "", "", false, fmt.Errorf("requirement %q: marker not understood", req)
	}
	return name, version, (markerEnv[m[1]] == m[3]) == (m[2] == "=="), nil
}

// wheelRank says whether the wheel file runs on PythonVersion for the Linux
// arch target on glibc and, lower first, how well: built for this Python,
// for its stable ABI, or pure Python; then the oldest glibc it needs.
func wheelRank(file, target string) (int, bool) {
	tags := strings.Split(strings.TrimSuffix(file, ".whl"), "-")
	if !strings.HasSuffix(file, ".whl") || len(tags) < 5 {
		return 0, false
	}
	py, abi, plat := strings.Split(tags[len(tags)-3], "."), tags[len(tags)-2], tags[len(tags)-1]
	glibc := -1
	for _, p := range strings.Split(plat, ".") {
		if p == "any" {
			glibc = 0
		} else if g, ok := manylinux(p, target); ok && (glibc < 0 || g < glibc) {
			glibc = g
		}
	}
	if glibc < 0 {
		return 0, false
	}
	has := func(f func(string) bool) bool {
		for _, t := range py {
			if f(t) {
				return true
			}
		}
		return false
	}
	switch {
	case abi == pythonTag && has(func(t string) bool { return t == pythonTag }):
		return glibc, true
	case abi == "abi3" && has(func(t string) bool { return stableABI(t) }):
		return 1000 + glibc, true
	case abi == "none" && has(func(t string) bool { return t == "py3" || t == pythonTag }):
		return 2000 + glibc, true
	}
	return 0, false
}

// stableABI says a cp3N tag is no newer than PythonVersion.
func stableABI(tag string) bool {
	n, err := strconv.Atoi(strings.TrimPrefix(tag, "cp3"))
	own, _ := strconv.Atoi(strings.TrimPrefix(pythonTag, "cp3"))
	return strings.HasPrefix(tag, "cp3") && err == nil && n <= own
}

// manylinux is the glibc minor a manylinux platform tag for target needs.
func manylinux(tag, target string) (int, bool) {
	legacy := map[string]int{"manylinux1_": 5, "manylinux2010_": 12, "manylinux2014_": 17}
	for p, g := range legacy {
		if tag == p+target {
			return g, true
		}
	}
	rest, ok := strings.CutPrefix(tag, "manylinux_2_")
	if !ok {
		return 0, false
	}
	minor, arch, _ := strings.Cut(rest, "_")
	g, err := strconv.Atoi(minor)
	return g, err == nil && arch == target
}

// installWheels downloads each wheel, checks it and unpacks it into site,
// with the console scripts it declares in bin.
func installWheels(ctx context.Context, hc *http.Client, wheels []Wheel, site, bin string) error {
	for _, d := range []string{site, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	for i, w := range wheels {
		f := filepath.Join(filepath.Dir(site), fmt.Sprintf("wheel-%d.whl", i))
		if err := Download(ctx, hc, w.URL, f, w.SHA256); err != nil {
			return err
		}
		if err := unpackWheel(f, site, bin); err != nil {
			return fmt.Errorf("%s: %w", path.Base(w.URL), err)
		}
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	return nil
}

// unpackWheel unpacks a wheel into site as pip does: its .data folder's
// purelib and platlib into site too, its other .data folders (scripts,
// headers, data) left out. A file that would land outside site refuses the
// wheel.
func unpackWheel(file, site, bin string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, f := range z.File {
		name := f.Name
		if dir, rest, ok := strings.Cut(name, "/"); ok && strings.HasSuffix(dir, ".data") {
			kind, sub, _ := strings.Cut(rest, "/")
			if kind != "purelib" && kind != "platlib" {
				continue
			}
			name = sub
		}
		if f.Mode().Type() != 0 || strings.HasSuffix(name, "/") {
			continue // folders come with their files; a wheel has no links
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("file %q outside site-packages", f.Name)
		}
		if err := unpackFile(f, filepath.Join(site, name)); err != nil {
			return err
		}
		if d, b := path.Split(name); b == "entry_points.txt" && strings.HasSuffix(strings.TrimSuffix(d, "/"), ".dist-info") {
			r, err := f.Open()
			if err != nil {
				return err
			}
			err = consoleScripts(r, bin)
			r.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// unpackFile writes f to dst, executable when the wheel marks it so.
func unpackFile(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if f.Mode()&0o111 != 0 {
		mode = 0o755
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

var (
	scriptName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	scriptRef  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*):([A-Za-z_][A-Za-z0-9_]*)$`)
)

// consoleScripts writes a script into bin for each console_scripts entry
// of an entry_points.txt, as pip would: Python that calls the function with
// the volume's python3. An entry of another form (a dotted function, extras)
// is left out; Vibe's own are plain (checked with 3.2.1).
func consoleScripts(r io.Reader, bin string) error {
	section := ""
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		name, ref, ok := strings.Cut(line, "=")
		name, ref = strings.TrimSpace(name), strings.TrimSpace(ref)
		m := scriptRef.FindStringSubmatch(ref)
		if section != "[console_scripts]" || !ok || !scriptName.MatchString(name) || m == nil {
			continue
		}
		script := "#!" + VibeBin + "/python3\nimport sys\nfrom " + m[1] + " import " + m[2] + "\nsys.exit(" + m[2] + "())\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			return err
		}
	}
	return sc.Err()
}
