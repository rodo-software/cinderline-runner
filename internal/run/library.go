package run

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
)

const (
	maxLibrarySkills    = 10     // the most library skills a job names (the app's contract)
	maxLibrarySkillText = 106241 // the longest SKILL.md, in characters (the app's contract)
)

// checkLibrarySkill says why the runner cannot use a library skill as the
// app sent it, before its name becomes a path or an argument; nil: it can.
// The text is only counted, never read.
func checkLibrarySkill(s cinderline.LibrarySkill) error {
	switch {
	case !config.ValidSkillName(s.Name):
		return errors.New("its name is not lower-case letters and digits with single hyphens, at most 64 characters")
	case utf8.RuneCountInString(s.Text) > maxLibrarySkillText:
		return errors.New("its text is over 106,241 characters")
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
// the checks as skills/<name>/SKILL.md in the run's folder, unchanged. It
// returns the folder ("" when none was written), the names written, and
// each named skill's state for next. A failed one is logged, without its
// text, and the run goes on without it. packages are the skill packages
// loaded, for the log of a name Gemini CLI gives to a package's skill.
func (p *Project) writeLibrarySkills(ref string, skills []cinderline.LibrarySkill, packages []client.SkillMount) (dir string, names []string, states []cinderline.SkillState) {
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
			if err := writeSkillFile(filepath.Join(dir, "skills", s.Name), s.Text); err != nil {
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
