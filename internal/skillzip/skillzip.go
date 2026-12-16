// Package skillzip unpacks a library skill's bundle, a zip the app made from
// a person's upload, or a built-in skill package's bundle, unpacked on the developer's own machine, so nothing in
// it is trusted, not its paths, its modes nor the sizes it declares.
package skillzip

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The limits, each the app's own (CL's spec "Skills with files").
const (
	maxEntries  = 300      // app: 300 entries
	maxFile     = 5 << 20  // app: 5 MiB per file
	maxTotal    = 25 << 20 // app: 25 MiB unpacked
	maxPath     = 200      // app: 200 characters
	maxSegments = 8        // app: 8 segments
)

// Extract unpacks the library skill bundle at zipPath into dir, which must
// exist and be empty, and returns the number of files written. On any error
// dir is left empty.
func Extract(zipPath, dir string) (files int, err error) {
	return extract(zipPath, dir, false)
}

// ExtractPackage is Extract for a skill package's bundle, the package's
// root, where a SKILL.md at the root is allowed (the app's contract).
func ExtractPackage(zipPath, dir string) (files int, err error) {
	return extract(zipPath, dir, true)
}

func extract(zipPath, dir string, rootSkill bool) (files int, err error) {
	if left, err := os.ReadDir(dir); err != nil {
		return 0, err
	} else if len(left) > 0 {
		return 0, fmt.Errorf("skill bundle: folder %s is not empty", dir)
	}
	zr, err := zip.OpenReader(zipPath)
	if zr != nil { // also on ErrInsecurePath, under GODEBUG=zipinsecurepath=0
		defer zr.Close()
	}
	if err != nil {
		return 0, fmt.Errorf("skill bundle: %w", err)
	}
	if err := check(zr.File, rootSkill); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	files, err = write(root, zr.File)
	if err != nil {
		return 0, errors.Join(err, empty(root, dir))
	}
	return files, nil
}

// check walks the central directory and fails the bundle on its first entry
// that breaks a rule, before anything is written. rootSkill allows SKILL.md
// at the root.
func check(entries []*zip.File, rootSkill bool) error {
	if len(entries) > maxEntries {
		return fmt.Errorf("skill bundle: %d entries, more than %d", len(entries), maxEntries)
	}
	// Keys are lower case: the path rule allows ASCII only, where that is
	// the same as strings.EqualFold.
	seen := map[string]bool{}
	folders := map[string]bool{}
	for _, f := range entries {
		name, folder := strings.CutSuffix(f.Name, "/")
		if err := checkPath(name); err != nil {
			return fmt.Errorf("skill bundle entry %q: %w", f.Name, err)
		}
		if t := f.Mode().Type(); folder && t != fs.ModeDir || !folder && t != 0 {
			return fmt.Errorf("skill bundle entry %q: not a regular file or folder (%s)", f.Name, f.Mode())
		}
		first, _, _ := strings.Cut(name, "/")
		if !rootSkill && strings.EqualFold(first, "SKILL.md") {
			return fmt.Errorf("skill bundle entry %q: SKILL.md at the root", f.Name)
		}
		key := strings.ToLower(name)
		if seen[key] {
			return fmt.Errorf("skill bundle entry %q: a duplicate, ignoring case", f.Name)
		}
		seen[key] = true
		if folder {
			folders[key] = true
		}
		for i := range len(key) {
			if key[i] == '/' {
				folders[key[:i]] = true
			}
		}
	}
	for _, f := range entries {
		if !strings.HasSuffix(f.Name, "/") && folders[strings.ToLower(f.Name)] {
			return fmt.Errorf("skill bundle entry %q: both a file and a folder", f.Name)
		}
	}
	return nil
}

// checkPath is the path rule, the same as the app's SkillBundleRules: the two
// must agree.
func checkPath(p string) error {
	if len(p) > maxPath {
		return fmt.Errorf("path longer than %d characters", maxPath)
	}
	segments := strings.Split(p, "/")
	if len(segments) > maxSegments {
		return fmt.Errorf("more than %d segments", maxSegments)
	}
	for _, s := range segments {
		if s == "" {
			return errors.New("empty segment or absolute path")
		}
		for _, c := range s {
			if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
				return fmt.Errorf("character %q not allowed", c)
			}
		}
		if strings.HasSuffix(s, ".") {
			return fmt.Errorf("segment %q ends in a dot", s)
		}
		if base, _, _ := strings.Cut(s, "."); isDevice(base) {
			return fmt.Errorf("segment %q is a Windows device name", s)
		}
	}
	return nil
}

func isDevice(base string) bool {
	switch b := strings.ToUpper(base); b {
	case "CON", "PRN", "AUX", "NUL":
		return true
	default:
		return len(b) == 4 && (b[:3] == "COM" || b[:3] == "LPT") && '1' <= b[3] && b[3] <= '9'
	}
}

// write creates the checked entries under root, counting the bytes it really
// writes: the sizes the zip declares are not believed.
func write(root *os.Root, entries []*zip.File) (files int, err error) {
	var total int64
	for _, f := range entries {
		name, folder := strings.CutSuffix(f.Name, "/")
		name = filepath.FromSlash(name)
		if folder {
			if err := root.MkdirAll(name, 0o755); err != nil {
				return files, err
			}
			continue
		}
		if parent := filepath.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return files, err
			}
		}
		n, err := writeFile(root, name, f, min(maxFile, maxTotal-total))
		total += n
		switch {
		case err != nil:
			return files, fmt.Errorf("skill bundle entry %q: %w", f.Name, err)
		case n > maxFile:
			return files, fmt.Errorf("skill bundle entry %q: larger than %d bytes", f.Name, maxFile)
		case total > maxTotal:
			return files, fmt.Errorf("skill bundle: larger than %d bytes unpacked", maxTotal)
		}
		files++
	}
	return files, nil
}

// writeFile copies f to name, at most limit+1 bytes, and returns how many it
// wrote: one past limit means f is over it.
func writeFile(root *os.Root, name string, f *zip.File, limit int64) (int64, error) {
	mode := os.FileMode(0o644)
	if f.Mode()&0o111 != 0 {
		mode = 0o755
	}
	in, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	return n, errors.Join(err, out.Close())
}

// empty removes everything in dir, which was empty before Extract wrote.
func empty(root *os.Root, dir string) error {
	left, err := os.ReadDir(dir)
	for _, e := range left {
		err = errors.Join(err, root.RemoveAll(e.Name()))
	}
	return err
}
