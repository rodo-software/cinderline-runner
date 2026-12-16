package skillzip

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// entry is one zip entry of a test; a name ending in "/" is a folder.
type entry struct {
	name string
	mode fs.FileMode
	data []byte
}

func file(name string, data string) entry { return entry{name, 0o644, []byte(data)} }

// bundle writes entries as a zip in a temp folder, with exactly the names and
// modes given, and returns its path.
func bundle(t *testing.T, entries ...entry) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(e.mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return save(t, b.Bytes())
}

func save(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bundle.zip")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("dir holds %d entries after the error, want none", len(left))
	}
}

func TestExtractGoodBundle(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 0xff, 0x00}
	zipPath := bundle(t,
		entry{"scripts/", fs.ModeDir | 0o755, nil},
		entry{"scripts/run.sh", 0o700, []byte("#!/bin/sh\necho hi\n")},
		entry{"scripts/other", 0o641, []byte("x")}, // others may execute
		file("references/deep/er/notes.md", "# Notes\n"),
		entry{"images/logo.png", 0o600, png},
		file("docs/SKILL.md", "a deeper SKILL.md is any file"),
		entry{"empty/", fs.ModeDir | 0o700, nil},
	)
	dir := t.TempDir()
	n, err := Extract(zipPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Errorf("files = %d, want 5", n)
	}
	for _, c := range []struct {
		name string
		mode fs.FileMode
		data []byte
	}{
		{"scripts/run.sh", 0o755, []byte("#!/bin/sh\necho hi\n")},
		{"scripts/other", 0o755, []byte("x")},
		{"references/deep/er/notes.md", 0o644, []byte("# Notes\n")},
		{"images/logo.png", 0o644, png},
		{"docs/SKILL.md", 0o644, []byte("a deeper SKILL.md is any file")},
		{"empty", fs.ModeDir | 0o755, nil},
		{"references/deep", fs.ModeDir | 0o755, nil},
	} {
		p := filepath.Join(dir, filepath.FromSlash(c.name))
		info, err := os.Lstat(p)
		if err != nil {
			t.Error(err)
			continue
		}
		// Windows keeps no Unix modes: the host's behaviour, not ours.
		if runtime.GOOS != "windows" && info.Mode() != c.mode {
			t.Errorf("%s: mode %s, want %s", c.name, info.Mode(), c.mode)
		}
		if c.mode.IsDir() {
			continue
		}
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, c.data) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.data)
		}
	}
}

func TestExtractRefusesBadBundles(t *testing.T) {
	many := make([]entry, maxEntries) // with good.txt: 301
	for i := range many {
		many[i] = file(fmt.Sprintf("f%d", i), "x")
	}
	for _, c := range []struct {
		name    string
		entries []entry
		want    string // in the error
	}{
		{"parent", []entry{file("../evil", "x")}, `"../evil"`},
		{"parent inside", []entry{file("a/../../evil", "x")}, `"a/../../evil"`},
		{"absolute", []entry{file("/abs", "x")}, `"/abs"`},
		{"drive", []entry{file(`C:\x`, "x")}, `"C:\\x"`},
		{"backslash", []entry{file(`a\b`, "x")}, `"a\\b"`},
		{"space", []entry{file("my file.txt", "x")}, `"my file.txt"`},
		{"device with extension", []entry{file("con.txt", "x")}, "device"},
		{"device", []entry{file("NUL", "x")}, "device"},
		{"device as folder", []entry{file("a/Lpt9/b", "x")}, "device"},
		{"trailing dot", []entry{file("x.", "x")}, "dot"},
		{"ninth segment", []entry{file("1/2/3/4/5/6/7/8/9", "x")}, "segments"},
		{"201 characters", []entry{file(strings.Repeat("a", 201), "x")}, "200"},
		{"duplicate ignoring case", []entry{file("a.txt", "x"), file("A.txt", "y")}, `"A.txt": a duplicate`},
		{"file and folder", []entry{file("a", "x"), file("a/b", "y")}, `"a": both`},
		{"folder then file", []entry{file("A/b", "y"), file("a", "x")}, `"a": both`},
		{"folder entry and file", []entry{{"a/", fs.ModeDir | 0o755, nil}, file("a", "x")}, `"a": a duplicate`},
		{"symlink", []entry{{"link", fs.ModeSymlink | 0o777, []byte("/etc/passwd")}}, `"link": not a regular`},
		{"named pipe", []entry{{"pipe", fs.ModeNamedPipe | 0o644, nil}}, "not a regular"},
		{"device file", []entry{{"dev", fs.ModeDevice | 0o644, nil}}, "not a regular"},
		{"folder mode without slash", []entry{{"dir", fs.ModeDir | 0o755, nil}}, "not a regular"},
		{"root SKILL.md", []entry{file("SKILL.md", "x")}, "SKILL.md at the root"},
		{"root skill.md", []entry{file("skill.md", "x")}, "SKILL.md at the root"},
		{"root SKILL.md folder", []entry{file("Skill.MD/x", "x")}, "SKILL.md at the root"},
		{"entry 301", many, "301 entries"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// A good entry first: the check must refuse before writing it.
			dir := t.TempDir()
			_, err := Extract(bundle(t, append([]entry{file("good.txt", "x")}, c.entries...)...), dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one with %s", err, c.want)
			}
			assertEmpty(t, dir)
		})
	}
}

// A skill package's bundle is the package's root, so its SKILL.md may be
// there; every other rule still holds.
func TestExtractPackage(t *testing.T) {
	dir := t.TempDir()
	if n, err := ExtractPackage(bundle(t, file("SKILL.md", "x"), entry{"scripts/run.sh", 0o755, []byte("#!/bin/sh\n")}), dir); err != nil || n != 2 {
		t.Fatalf("ExtractPackage = %d, %v", n, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "scripts", "run.sh")); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Errorf("run.sh: %v, %v", fi, err)
	}
	dir = t.TempDir()
	if _, err := ExtractPackage(bundle(t, file("SKILL.md", "x"), file("../evil", "x")), dir); err == nil {
		t.Error("a path outside the root was unpacked")
	}
	assertEmpty(t, dir)
}

func TestCheckPath(t *testing.T) {
	for _, c := range []struct {
		path string
		ok   bool
	}{
		{"a", true},
		{"scripts/run.sh", true},
		{"a-b_c.D.9", true},
		{".hidden", true},
		{"docs/SKILL.md", true},
		{"console.txt", true},
		{"COM0", true},
		{"COM10", true},
		{"nul_x", true},
		{"1/2/3/4/5/6/7/8", true},
		{strings.Repeat("a", 200), true},
		{"", false},
		{".", false},
		{"..", false},
		{"a/./b", false},
		{"../evil", false},
		{"a/../../evil", false},
		{"/abs", false},
		{"a//b", false},
		{"a/", false},
		{`C:\x`, false},
		{"C:x", false},
		{`a\b`, false},
		{"a b", false},
		{"a\tb", false},
		{"é", false},
		{"a\x00b", false},
		{"x.", false},
		{"a./b", false},
		{"con.txt", false},
		{"CON", false},
		{"Prn.tar.gz", false},
		{"aux", false},
		{"NUL", false},
		{"com1", false},
		{"LPT9.log", false},
		{"a/com3/b", false},
		{"1/2/3/4/5/6/7/8/9", false},
		{strings.Repeat("a", 201), false},
	} {
		if err := checkPath(c.path); (err == nil) != c.ok {
			t.Errorf("checkPath(%q) = %v, want ok %v", c.path, err, c.ok)
		}
	}
}

func TestExtractCountsRealBytes(t *testing.T) {
	big := make([]byte, maxFile+1)
	under := make([]byte, maxFile-1)
	for _, c := range []struct {
		name    string
		zipPath func(t *testing.T) string
		want    string
	}{
		{"file over 5 MiB", func(t *testing.T) string {
			return bundle(t, file("ok.txt", "x"), entry{"big.bin", 0o644, big})
		}, `"big.bin": larger than`},
		{"total over 25 MiB", func(t *testing.T) string {
			var es []entry
			for i := range 6 {
				es = append(es, entry{fmt.Sprintf("part%d.bin", i), 0o644, under})
			}
			return bundle(t, es...)
		}, "larger than 26214400 bytes unpacked"},
		// archive/zip itself stops reading one byte past the declared
		// size; "file over 5 MiB" proves our own cap.
		{"declares 10 bytes, inflates past 5 MiB", func(t *testing.T) string {
			return lyingBundle(t, big)
		}, `"liar.bin"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			_, err := Extract(c.zipPath(t), dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one with %s", err, c.want)
			}
			assertEmpty(t, dir)
		})
	}
}

// lyingBundle is a zip whose one entry declares 10 bytes and inflates to data.
func lyingBundle(t *testing.T, data []byte) string {
	t.Helper()
	var packed bytes.Buffer
	fw, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	h := &zip.FileHeader{Name: "liar.bin", Method: zip.Deflate, CompressedSize64: uint64(packed.Len()), UncompressedSize64: 10}
	h.SetMode(0o644)
	f, err := w.CreateRaw(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(packed.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return save(t, b.Bytes())
}

func TestExtractRefusesBrokenFiles(t *testing.T) {
	var good bytes.Buffer
	w := zip.NewWriter(&good)
	f, _ := w.Create("a.txt")
	_, _ = f.Write([]byte("hello"))
	_ = w.Close()
	for name, b := range map[string][]byte{
		"not a zip": []byte("this is not a zip file"),
		"truncated": good.Bytes()[:good.Len()/2],
		"empty":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Extract(save(t, b), dir); err == nil {
				t.Error("no error")
			}
			assertEmpty(t, dir)
		})
	}
}

func TestExtractWantsAnEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(bundle(t, file("a.txt", "x")), dir); err == nil {
		t.Error("no error for a folder that is not empty")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "mine")); err != nil || string(b) != "keep" {
		t.Errorf("the folder's own file changed: %q, %v", b, err)
	}
	if _, err := Extract(bundle(t, file("a.txt", "x")), filepath.Join(dir, "missing")); err == nil {
		t.Error("no error for a missing folder")
	}
}
