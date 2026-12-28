package run

import (
	"context"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/skillzip"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

const (
	maxSkills    = 10 // the most skill packages a job names (the app's contract)
	maxDownloads = 10 // the most downloads a package names (decision 2026-11-28-skill-downloads)
)

var (
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256ID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// skillPathChars keeps a package's path free of what a docker --mount
	// value or a shell would read: commas, quotes, colons, whitespace.
	skillPathChars = regexp.MustCompile(`^[A-Za-z0-9._@+/-]+$`)
)

// checkSkill says why the runner cannot use a skill package as the app
// named it, before any of its fields becomes a path or an argument; nil:
// it can. The errors leave the URL out, which may hold user info.
func checkSkill(s cinderline.Skill) error {
	switch {
	case !config.ValidSkillName(s.Name):
		return errors.New("its name is not lower-case letters and digits with single hyphens, at most 64 characters")
	case config.CheckSkillURL(s.URL) != nil:
		return errors.New("its URL is not an https URL without user info, query or fragment, at most 500 characters")
	case !commitID.MatchString(s.Commit):
		return errors.New("its commit is not 40 lower-case hex digits")
	case s.Path != "" && !validSkillPath(s.Path):
		return errors.New("its path is not a clean relative path without .., at most 200 characters")
	case len(s.Downloads) > maxDownloads:
		return errors.New("it names more than 10 downloads")
	case s.Bundle != nil && !sha256ID.MatchString(s.Bundle.SHA256):
		return errors.New("its bundle's sha256 is not 64 lower-case hex characters")
	case s.Bundle != nil && (s.Bundle.Size < 1 || s.Bundle.Size > cinderline.MaxSkillBundleBytes):
		return errors.New("its bundle's size is not from 1 byte to 8 MiB")
	case s.Bundle != nil && s.Path != "":
		return errors.New("it has a bundle and a path; a bundle is the package's root")
	case s.Bundle != nil && len(s.Downloads) > 0:
		return errors.New("it has a bundle and downloads, which the app never sends together")
	}
	for _, d := range s.Downloads {
		switch {
		case d.Arch != "amd64" && d.Arch != "arm64":
			return errors.New("a download's arch is not amd64 or arm64")
		case !validSkillPath(d.Path):
			return errors.New("a download's path is not a clean relative path without .., at most 200 characters")
		case config.CheckSkillURL(d.URL) != nil:
			return errors.New("a download's URL is not an https URL without user info, query or fragment, at most 500 characters")
		case !sha256ID.MatchString(d.SHA256):
			return errors.New("a download's sha256 is not 64 lower-case hex digits")
		}
	}
	return nil
}

// validSkillPath says p is a clean relative path in the repository.
func validSkillPath(p string) bool {
	return len(p) <= 200 && skillPathChars.MatchString(p) && !path.IsAbs(p) && path.Clean(p) == p && p != "." &&
		!slices.Contains(strings.Split(p, "/"), "..")
}

// skillAllowed says the runner's local config allows s on a strict runner:
// an allow_skills entry with its name and its URL.
func (p *Project) skillAllowed(s cinderline.Skill) bool {
	return slices.Contains(p.AllowSkills, config.AllowedSkill{Name: s.Name, URL: s.URL})
}

// skillPackages checks the skill packages the job names, refuses them under
// the job's host policy hosts strict unless config allows them, and fetches the others at their
// commit. A package with a bundle comes from c, under every host policy, and
// never from its URL (decision 2026-12-16-bundled-skill-packages). It
// returns those loaded, and the state of each one for next. One that is not
// loaded is logged and the run goes on without it.
func (p *Project) skillPackages(ctx context.Context, c *cinderline.Client, ref string, skills []cinderline.Skill, hosts config.HostLevel) (loaded []client.SkillMount, states []cinderline.SkillState) {
	log := p.Log.With("project", p.Config.Key, "issue", ref)
	names := map[string]bool{}
	geminiSkills := map[string]string{} // skill folder: the package that has it as a plain skill
	strict := hosts.Policy == config.HostsStrict
	for i, s := range skills {
		state := cinderline.SkillFailed
		err := checkSkill(s)
		switch {
		case i >= maxSkills:
			log.Warn("skill package not loaded: the job names more than 10", "skill", s.Name)
		case err != nil:
			log.Warn("skill package not loaded: it failed the runner's check", "skill", s.Name, "err", err)
		case names[s.Name]:
			log.Warn("skill package not loaded: an earlier package of the job has its name", "skill", s.Name)
		case s.Bundle == nil && strict && !p.skillAllowed(s):
			state = cinderline.SkillRefusedStrict
			log.Info("skill package refused: the host policy is strict and `"+name.Name+" allow-skill` does not allow it with this URL", "skill", s.Name, "url", s.URL, "host_policy", hosts.String())
		case s.Bundle == nil && strict && len(s.Downloads) > 0:
			// The allowance names the package's URL only, not the URLs of its downloads.
			state = cinderline.SkillRefusedStrict
			log.Info("skill package refused: the host policy is strict and it has downloads, which `"+name.Name+" allow-skill` cannot allow", "skill", s.Name, "host_policy", hosts.String())
		case s.Bundle == nil && p.fillSkill == nil || s.Bundle != nil && p.fillBundle == nil:
			log.Warn("skill package not loaded: this runner cannot fetch it", "skill", s.Name)
		default:
			vol, contents, err := p.fillPackage(ctx, c, s)
			if err != nil {
				log.Warn("skill package not loaded: it, its bundle or a download of it could not be fetched or failed its checks", "skill", s.Name, "url", s.URL, "commit", s.Commit, "bundled", s.Bundle != nil, "err", err)
				break
			}
			state = cinderline.SkillLoaded
			loaded = append(loaded, client.SkillMount{Name: s.Name, Volume: vol, Path: s.Path, SkillContents: contents})
			log.Info("skill package loaded", "skill", s.Name, "commit", s.Commit, "bundled", s.Bundle != nil, "volume", vol)
			if contents.Extension {
				break // an extension's skills are Gemini CLI's own to name
			}
			for _, k := range contents.Skills {
				if first, ok := geminiSkills[k]; ok {
					log.Warn("skill not loaded in Gemini CLI turns: an earlier package has a skill folder of its name", "skill", s.Name, "skill_folder", k, "earlier", first)
				} else {
					geminiSkills[k] = s.Name
				}
			}
		}
		if i < maxSkills && err == nil {
			names[s.Name] = true
		}
		states = append(states, cinderline.SkillState{Name: s.Name, State: state})
	}
	return loaded, states
}

// agentSkills are the run's loaded packages that agent gets: those its skills
// names, or all of them without that list. A name that is not among them is
// ignored (decision 2026-12-28-skill-packages-per-agent).
func agentSkills(loaded []client.SkillMount, agent cinderline.TeamAgent) []client.SkillMount {
	if agent.Skills == nil {
		return loaded
	}
	var own []client.SkillMount
	for _, s := range loaded {
		if slices.Contains(agent.Skills, s.Name) {
			own = append(own, s)
		}
	}
	return own
}

// fillPackage is the volume of checked package s: with a bundle, filled
// from the zip c downloads into the cache, never from s.URL, with no
// fallback to it; otherwise fetched from s.URL.
func (p *Project) fillPackage(ctx context.Context, c *cinderline.Client, s cinderline.Skill) (string, tools.SkillContents, error) {
	if s.Bundle == nil {
		return p.fillSkill(ctx, s.URL, s.Commit, s.Path, s.Downloads)
	}
	b := *s.Bundle
	return p.fillBundle(ctx, b.SHA256, func(dir string) error {
		zip, err := p.cachedBundle(ctx, c, b)
		if err == nil {
			_, err = skillzip.ExtractPackage(zip, dir)
		}
		return err
	})
}
