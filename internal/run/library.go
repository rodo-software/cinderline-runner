package run

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/skillzip"
)

const (
	maxLibrarySkills    = 10     // the most library skills a job names (the app's contract)
	maxLibrarySkillText = 106241 // the longest SKILL.md, in characters (the app's contract)
)

// checkLibrarySkill says why the runner cannot use a library skill as the
// app sent it, before its name or its bundle's hash becomes a path, a URL
// or an argument; nil: it can. The text is only counted, never read.
func checkLibrarySkill(s cinderline.LibrarySkill) error {
	switch {
	case !config.ValidSkillName(s.Name):
		return errors.New("its name is not lower-case letters and digits with single hyphens, at most 64 characters")
	case utf8.RuneCountInString(s.Text) > maxLibrarySkillText:
		return errors.New("its text is over 106,241 characters")
	case s.Bundle != nil && !sha256ID.MatchString(s.Bundle.SHA256):
		return errors.New("its bundle's sha256 is not 64 lower-case hex characters")
	case s.Bundle != nil && (s.Bundle.Size < 1 || s.Bundle.Size > cinderline.MaxSkillBundleBytes):
		return errors.New("its bundle's size is not from 1 byte to 8 MiB")
	}
	return nil
}

// libraryDir is the host folder of the library skills of the run on ref,
// mounted read-only at workspace.LibrarySkillsPath: outside the clone and
// apart from the packages' volumes (decision 2026-12-01-library-skill-mounts).
func libraryDir(state string, p config.Project, ref string) string {
	return filepath.Join(state, "library-skills", p.ID(), ref)
}

// writeLibrarySkills writes each library skill the job names that passes
// the checks as skills/<name>/SKILL.md in the run's folder, unchanged,
// after its bundle's files, which c downloads into the cache on a miss. It
// returns the folder ("" when none was written), the names written, and
// each named skill's state for next. A failed one is logged, without its
// text, its folder is removed, and the run goes on without it. packages are
// the skill packages loaded, for the log of a name Gemini CLI gives to a
// package's skill.
func (p *Project) writeLibrarySkills(ctx context.Context, c *cinderline.Client, ref string, skills []cinderline.LibrarySkill, packages []client.SkillMount) (dir string, names []string, states []cinderline.SkillState) {
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	dir = libraryDir(p.State, p.Config, ref)
	if err := os.RemoveAll(dir); err != nil { // a crashed run's
		log.Warn("library skills not loaded: their folder could not be emptied", "err", err)
		dir = ""
	}
	for i, s := range skills {
		state := cinderline.SkillFailed
		err := checkLibrarySkill(s)
		switch {
		case i >= maxLibrarySkills:
			log.Warn("library skill not loaded: the job names more than 10", "skill", s.Name)
		case err != nil:
			log.Warn("library skill not loaded: it failed the runner's check", "skill", s.Name, "err", err)
		case slices.Contains(names, s.Name):
			log.Warn("library skill not loaded: an earlier library skill of the job has its name", "skill", s.Name)
		case dir == "":
		default:
			folder := filepath.Join(dir, "skills", s.Name)
			if s.Bundle != nil {
				if err := p.unpackBundle(ctx, c, *s.Bundle, folder); err != nil {
					_ = os.RemoveAll(folder) // never the text without its files
					log.Warn("library skill not loaded: its files could not be loaded", "skill", s.Name, "err", err)
					break
				}
			}
			if err := writeSkillFile(folder, s.Text); err != nil {
				_ = os.RemoveAll(folder)
				log.Warn("library skill not loaded: it could not be written", "skill", s.Name, "err", err)
				break
			}
			state, names = cinderline.SkillLoaded, append(names, s.Name)
			log.Info("library skill loaded", "skill", s.Name)
			if first := geminiOwner(packages, s.Name); first != "" {
				log.Warn("library skill not loaded in Gemini CLI turns, and shadowed in OpenCode's: a skill package has a skill of its name", "skill", s.Name, "package", first)
			}
		}
		states = append(states, cinderline.SkillState{Name: s.Name, State: state})
	}
	if names == nil {
		dir = ""
	}
	return dir, names, states
}

// writeSkillFile writes text as SKILL.md in folder, readable by the
// container's agent user.
func writeSkillFile(folder, text string) error {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte(text), 0o644)
}

// unpackBundle unpacks bundle b into folder, which it makes.
func (p *Project) unpackBundle(ctx context.Context, c *cinderline.Client, b cinderline.SkillBundle, folder string) error {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	zip, err := p.cachedBundle(ctx, c, b)
	if err != nil {
		return err
	}
	_, err = skillzip.Extract(zip, folder)
	return err
}

// bundleDir is the machine's cache of skill bundles, each <sha256>.zip:
// named by its content, so every project and run may share it.
func bundleDir(state string) string {
	return filepath.Join(state, "skill-bundles")
}

// cachedBundle is the path of b's zip in the cache. A cached file is used
// when its hash is b's, and touched for the tidy; otherwise c downloads it
// to a temporary file, whose size and hash are checked before it is renamed
// into place. Two runs that miss at once each write their own temporary
// file and the rename is atomic, so no lock is needed.
func (p *Project) cachedBundle(ctx context.Context, c *cinderline.Client, b cinderline.SkillBundle) (string, error) {
	dir := bundleDir(p.State)
	zip := filepath.Join(dir, b.SHA256+".zip")
	now := time.Now()
	if os.Chtimes(zip, now, now) == nil { // touched first, so the tidy keeps it while it is hashed
		if sum, err := fileSHA256(zip); err == nil && sum == b.SHA256 {
			return zip, nil
		}
		p.Log.Warn("cached skill bundle thrown away: its hash is not its name", "project", p.Config.Key, "sha256", b.SHA256)
		if err := os.Remove(zip); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, b.SHA256+"."+rand.Text()+bundleTemp)
	if err := c.DownloadSkillBundle(ctx, b.SHA256, tmp, b.Size); err != nil {
		return "", err
	}
	sum, err := fileSHA256(tmp)
	if err == nil && sum != b.SHA256 {
		err = errors.New("the downloaded bundle's sha256 is not the job's")
	}
	if err == nil {
		// shortcut: on Windows a rename over a zip another run has open fails that skill; handle it when Windows runs bundles in parallel.
		err = os.Rename(tmp, zip)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return zip, nil
}

// bundleTemp ends the name of a bundle being downloaded.
const bundleTemp = ".tmp"

// fileSHA256 is the hex SHA-256 of the file at path.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// geminiOwner is the package that has skill folder name as a plain skill,
// the one Gemini CLI loads under that name; "": none.
func geminiOwner(packages []client.SkillMount, name string) string {
	for _, s := range packages {
		if !s.Extension && slices.Contains(s.Skills, name) {
			return s.Name
		}
	}
	return ""
}

// dropLibrarySkills deletes the library skills of the run on ref, at its
// end. A failure only logs; the next run of ref empties the folder first.
func (p *Project) dropLibrarySkills(ref string) {
	if err := os.RemoveAll(libraryDir(p.State, p.Config, ref)); err != nil {
		p.Log.Warn("library skills not removed", "project", p.Config.Key, "issue", ref, "err", err)
	}
}
