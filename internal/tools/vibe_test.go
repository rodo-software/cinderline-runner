package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Each arch gets the best wheel of every requirement that applies to
// CPython on Linux: this Python's own build over an older stable-ABI one,
// the oldest glibc, never musl or Windows (decision 2026-12-07-vibe-tools-volume).
func TestResolveVibeWheels(t *testing.T) {
	hc := serveVendors(t, &vendors{vibe: "3.2.1"})
	ver, wheels, err := resolveVibe(context.Background(), hc, "")
	if err != nil || ver != "3.2.1" {
		t.Fatalf("resolved %q, %v", ver, err)
	}
	names := func(arch string) []string {
		var n []string
		for _, w := range wheels[arch] {
			n = append(n, path.Base(w.URL))
		}
		return n
	}
	if want := []string{"mistral_vibe-3.2.1-cp312-abi3-manylinux_2_28_x86_64.whl", "pure-1.0-py3-none-any.whl", "native-2.0-cp314-cp314-manylinux_2_17_x86_64.manylinux2014_x86_64.whl"}; !slices.Equal(names("amd64"), want) {
		t.Errorf("amd64 %v, want %v", names("amd64"), want)
	}
	if want := []string{"mistral_vibe-3.2.1-cp312-abi3-manylinux_2_28_aarch64.whl", "pure-1.0-py3-none-any.whl", "native-2.0-cp314-cp314-manylinux2014_aarch64.whl"}; !slices.Equal(names("arm64"), want) {
		t.Errorf("arm64 %v, want %v", names("arm64"), want)
	}
}

// A release is resolved once: the next update asks PyPI only for the
// latest version until there is a new one.
func TestResolveVibeAsksOnce(t *testing.T) {
	v := &vendors{vibe: "3.2.1"}
	hc := serveVendors(t, v)
	for range 2 {
		if _, _, err := resolveVibe(context.Background(), hc, ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(v.paths); n != 4 { // the release and its two requirements, then the release again
		t.Fatalf("asked %v", v.paths)
	}
}

func TestRequirement(t *testing.T) {
	for _, tc := range []struct {
		req, name, version string
		needed, bad        bool
	}{
		{req: "pydantic==2.14.3", name: "pydantic", version: "2.14.3", needed: true},
		{req: "python-dateutil==2.9.0.post0", name: "python-dateutil", version: "2.9.0.post0", needed: true},
		{req: `brotli==1.2.1; platform_python_implementation == "CPython"`, name: "brotli", version: "1.2.1", needed: true},
		{req: `brotlicffi==1.2.1.0; platform_python_implementation != "CPython"`, name: "brotlicffi", version: "1.2.1.0"},
		{req: `jeepney==0.9.0; sys_platform == "linux"`, name: "jeepney", version: "0.9.0", needed: true},
		{req: `pywin32==312; sys_platform == "win32"`, name: "pywin32", version: "312"},
		{req: `pycparser==3.0; implementation_name != "PyPy"`, name: "pycparser", version: "3.0", needed: true},
		{req: `pytest==9.0; extra == "dev"`, name: "pytest", version: "9.0"},
		{req: "httpx>=0.28", bad: true},
		{req: "httpx[http2]==0.28.1", bad: true},
		{req: "../x==1.0", bad: true},
		{req: "x==1.0/../y", bad: true},
		{req: `x==1.0; python_version < "3.11"`, bad: true},
		{req: `x==1.0; sys_platform == "linux" and python_version < "3.11"`, bad: true},
	} {
		name, version, needed, err := requirement(tc.req)
		if tc.bad {
			if err == nil {
				t.Errorf("%q accepted", tc.req)
			}
			continue
		}
		if err != nil || name != tc.name || version != tc.version || needed != tc.needed {
			t.Errorf("%q: %q %q %v %v", tc.req, name, version, needed, err)
		}
	}
}

func TestWheelRank(t *testing.T) {
	rank := func(f string) int {
		r, ok := wheelRank(f, "x86_64")
		if !ok {
			return -1
		}
		return r
	}
	for f, ok := range map[string]bool{
		"a-1-py3-none-any.whl":                                   true,
		"a-1-py2.py3-none-any.whl":                               true,
		"a-1-cp314-cp314-manylinux_2_17_x86_64.whl":              true,
		"a-1-cp39-abi3-manylinux2014_x86_64.whl":                 true,
		"a-1-1build-cp314-cp314-manylinux1_x86_64.whl":           true,
		"a-1-cp314-cp314t-manylinux_2_17_x86_64.whl":             false, // free-threaded
		"a-1-cp313-cp313-manylinux_2_17_x86_64.whl":              false,
		"a-1-cp315-abi3-manylinux_2_17_x86_64.whl":               false,
		"a-1-cp314-cp314-musllinux_1_2_x86_64.whl":               false,
		"a-1-cp314-cp314-manylinux_2_17_aarch64.whl":             false,
		"a-1-cp314-cp314-win_amd64.whl":                          false,
		"a-1-py2-none-any.whl":                                   false,
		"a-1.tar.gz":                                             false,
		"a-1-cp314-cp314-macosx_11_0_arm64.manylinux_x86_64.whl": false,
	} {
		if (rank(f) >= 0) != ok {
			t.Errorf("%s: rank %d, want usable %v", f, rank(f), ok)
		}
	}
	if !(rank("a-1-cp314-cp314-manylinux_2_28_x86_64.whl") < rank("a-1-cp312-abi3-manylinux_2_17_x86_64.whl") &&
		rank("a-1-cp312-abi3-manylinux_2_17_x86_64.whl") < rank("a-1-py3-none-any.whl") &&
		rank("a-1-cp314-cp314-manylinux_2_17_x86_64.whl") < rank("a-1-cp314-cp314-manylinux_2_28_x86_64.whl")) {
		t.Fatal("wrong order")
	}
}

func wheelFile(t *testing.T, files map[string]string, exec ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, body := range files {
		h := &zip.FileHeader{Name: n}
		h.SetMode(0o644)
		if slices.Contains(exec, n) {
			h.SetMode(0o755)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A wheel is unpacked as pip would: its package and dist-info into
// site-packages, purelib and platlib too, the rest of .data left out, and a
// script per console_scripts entry that the volume's python3 runs.
func TestUnpackWheel(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "w.whl")
	whl := wheelFile(t, map[string]string{
		"vibe/__init__.py":          "",
		"vibe/_bin/vibe-rs":         "ELF",
		"x-1.data/purelib/extra.py": "EXTRA",
		"x-1.data/scripts/old":      "OLD",
		"x-1.dist-info/METADATA":    "M",
		"x-1.dist-info/entry_points.txt": "[console_scripts]\nvibe = vibe.cli.launcher:main\nvibe-app-server=vibe.app_server.stdio:main\n" +
			"dotted = a.b:c.d\nbad/name = a:b\n\n[gui_scripts]\ngui = a:b\n",
	}, "vibe/_bin/vibe-rs")
	if err := os.WriteFile(f, whl, 0o600); err != nil {
		t.Fatal(err)
	}
	site, bin := filepath.Join(dir, "site"), filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0o755)
	if err := unpackWheel(f, site, bin); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(site, "extra.py")); string(b) != "EXTRA" {
		t.Fatalf("purelib not unpacked: %q", b)
	}
	if fi, err := os.Stat(filepath.Join(site, "vibe/_bin/vibe-rs")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755) {
		t.Fatalf("vibe-rs %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(site, "vibe/__init__.py")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644) {
		t.Fatalf("__init__.py %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(site, "old")); err == nil {
		t.Fatal("a .data script unpacked")
	}
	scripts, _ := os.ReadDir(bin)
	var got []string
	for _, s := range scripts {
		got = append(got, s.Name())
	}
	if !slices.Equal(got, []string{"vibe", "vibe-app-server"}) {
		t.Fatalf("scripts %v", got)
	}
	b, _ := os.ReadFile(filepath.Join(bin, "vibe"))
	if want := "#!/opt/cinderline/vibe/python/bin/python3\nimport sys\nfrom vibe.cli.launcher import main\nsys.exit(main())\n"; string(b) != want {
		t.Fatalf("script %q", b)
	}

	for _, evil := range []string{"../escape.py", "/abs.py", "x-1.data/platlib/../../escape.py"} {
		if err := os.WriteFile(f, wheelFile(t, map[string]string{evil: "X"}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := unpackWheel(f, site, bin); err == nil {
			t.Errorf("%s unpacked", evil)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.py")); err == nil {
		t.Fatal("a file landed outside site-packages")
	}
}

// A glibc set with Vibe stages Python and the unpacked, checked wheels for
// the fill script, which puts them in the volume; a tampered wheel fills
// nothing. Without Vibe, or on musl, the set has none.
func TestMountStagesVibe(t *testing.T) {
	_, s := pinsServer(t, []byte("CLAUDE"), tgz(t, map[string]string{"package/bin/opencode": "OC"}))
	py := tgz(t, map[string]string{"python/bin/python3": "PY"})
	whl := wheelFile(t, map[string]string{"vibe/x.py": "X", "v-1.dist-info/entry_points.txt": "[console_scripts]\nvibe=vibe.cli.launcher:main\n"})
	base := serve(t, map[string][]byte{"/py.tgz": py, "/v.whl": whl})
	s.PythonURL, s.PythonSHA256 = base+"/py.tgz", sha256Hex(py)
	s.VibeWheels = []Wheel{{URL: base + "/v.whl", SHA256: sha256Hex(whl)}}
	var staged map[string]string
	f := &fakeDocker{answers: map[string]string{"docker version --format": "arm64\n", "docker run --rm": "musl\n"}}
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := f.exec(ctx, env, argv...)
		if len(f.calls) == 3 {
			return "", errors.New("exit status 1")
		}
		for _, a := range argv {
			if st, ok := strings.CutSuffix(a, ":/s:ro"); ok {
				staged = map[string]string{}
				for _, n := range []string{"python.tgz", "site-packages/vibe/x.py", "scripts/vibe"} {
					b, _ := os.ReadFile(filepath.Join(st, n))
					staged[n] = string(b)
				}
			}
		}
		return out, err
	}
	tl := &Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}
	if _, err := tl.Mount(context.Background(), "img"); err != nil {
		t.Fatal(err)
	}
	if staged["python.tgz"] != string(py) || staged["site-packages/vibe/x.py"] != "X" || !strings.Contains(staged["scripts/vibe"], "vibe.cli.launcher") {
		t.Fatalf("staged %q", staged)
	}
	for _, want := range []string{"tar -xzf /s/python.tgz -C vibe", "cp -R /s/site-packages/. vibe/python/lib/python3.14/site-packages/", "cp -R /s/scripts/. vibe/python/bin/"} {
		if !strings.Contains(fillScript, want) {
			t.Fatalf("fill script lacks %q:\n%s", want, fillScript)
		}
	}

	s.VibeWheels[0].SHA256 = sha256Hex([]byte("something else"))
	f.calls = nil
	if _, err := (&Tools{State: t.TempDir(), Exec: exec, pins: func(string, bool) (set, error) { return s, nil }}).Mount(context.Background(), "img"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered wheel accepted: %v", err)
	}
}

func TestVibeInSet(t *testing.T) {
	if !strings.HasPrefix(PythonVersion, strings.TrimPrefix(pythonLib, "python")+".") || pythonTag != "cp"+strings.ReplaceAll(strings.TrimPrefix(pythonLib, "python"), ".", "") {
		t.Fatalf("PythonVersion %s, pythonLib %s, pythonTag %s disagree", PythonVersion, pythonLib, pythonTag)
	}
	v := Pinned()
	for _, arch := range []string{"amd64", "arm64"} {
		if s, _ := v.set(arch, false); s.PythonURL != "" || s.VibeWheels != nil {
			t.Fatalf("pinned set has Vibe: %+v", s)
		}
	}
	v.Vibe = "3.2.1"
	v.VibeWheels = map[string][]Wheel{"amd64": {{URL: "https://files.pythonhosted.org/packages/a/b.whl", SHA256: hex64("e")}}, "arm64": {{URL: "https://files.pythonhosted.org/packages/a/c.whl", SHA256: hex64("e")}}}
	if err := v.valid(); err != nil {
		t.Fatal(err)
	}
	s, _ := v.set("arm64", false)
	if s.PythonURL != "https://github.com/astral-sh/python-build-standalone/releases/download/"+PythonBuild+"/cpython-"+PythonVersion+"+"+PythonBuild+"-aarch64-unknown-linux-gnu-install_only_stripped.tar.gz" ||
		s.PythonSHA256 != pythonSHA256["arm64"] || len(s.PythonSHA256) != 64 || !slices.Equal(s.VibeWheels, v.VibeWheels["arm64"]) {
		t.Fatalf("set %+v", s)
	}
	if m, _ := v.set("arm64", true); m.PythonURL != "" || m.VibeWheels != nil {
		t.Fatalf("musl set has Vibe: %+v", m)
	}
	for _, bad := range []Wheel{{URL: "https://evil.example/x.whl", SHA256: hex64("e")}, {URL: "https://files.pythonhosted.org/packages/a/../b.whl", SHA256: hex64("e")}, {URL: "https://files.pythonhosted.org/packages/a/b.whl", SHA256: "x"}} {
		w := v
		w.VibeWheels = map[string][]Wheel{"amd64": {bad}, "arm64": v.VibeWheels["arm64"]}
		if w.valid() == nil {
			t.Errorf("wheel %+v accepted", bad)
		}
	}
	w := v
	w.VibeWheels = map[string][]Wheel{"amd64": v.VibeWheels["amd64"]}
	if w.valid() == nil {
		t.Error("vibe without arm64 wheels accepted")
	}
}
