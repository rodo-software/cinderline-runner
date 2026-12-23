// Package manage holds the operations on the runner's config and secrets
// that both the CLI and the local web page call: one write path (decision
// 2026-11-26-local-web-page, Config management). Each loads config.json,
// changes it, validates it and saves it, under the file's lock
// (loadToChange); reloading the daemon is the caller's.
package manage

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// Refused is a value the config cannot take: the request was wrong, not
// the runner.
type Refused struct{ Err error }

func (r Refused) Error() string { return r.Err.Error() }
func (r Refused) Unwrap() error { return r.Err }

// Field is err, a refusal of the value of one field of a request, named
// Name as its JSON key, so the page can show it at that field.
type Field struct {
	Name string
	Err  error
}

func (f Field) Error() string { return f.Err.Error() }
func (f Field) Unwrap() error { return f.Err }

// NotFound is a project the request names that the config does not have.
type NotFound struct{ Err error }

func (n NotFound) Error() string { return n.Err.Error() }
func (n NotFound) Unwrap() error { return n.Err }

// Writes is held by everything in the daemon that changes config.json
// (CLR-494). The page holds it around each write route, reload included, so
// the functions here do not take it; only those the loops and the setup
// window call do: SetConnections, TakeForge and AddSetupItem. It does not
// hold back the CLI, another process: the lock loadToChange takes, always
// after this one, does.
var Writes sync.Mutex

// Load returns config.json, or an empty config when it does not exist yet.
func Load(paths config.Paths) (*config.Config, error) {
	cfg, err := config.Load(paths.File)
	if errors.Is(err, fs.ErrNotExist) {
		return &config.Config{}, nil
	}
	return cfg, err
}

// loadToChange is Load for a change: until unlock, no other change, by this
// process or another, reads or saves config.json, so no save erases another
// (CLR-565). Never held during a request, a docker command or a question to
// the person: load again after those. The secrets that go with a change are
// written under it, so an undo restores what no one else has changed.
func loadToChange(paths config.Paths) (cfg *config.Config, unlock func(), err error) {
	unlock, err = config.LockWrites(paths.File)
	if err != nil {
		return nil, nil, err
	}
	if cfg, err = Load(paths); err != nil {
		unlock()
		return nil, nil, err
	}
	return cfg, unlock, nil
}

// save writes cfg to config.json, or refuses it when it is not valid.
func save(paths config.Paths, cfg *config.Config) error {
	if err := cfg.Validate(); err != nil {
		return Refused{err}
	}
	return cfg.Save(paths.File)
}

// SetHostPolicy sets the host policy, one of the config.Hosts* policies
// (CLR-341), of the whole runner, or of the project which names or the
// provider named provider (CLR-446); "" clears it. A runner-wide consent
// is stored as consent and counts as its level, so a project's or
// provider's log does not loosen it (decision
// 2026-12-16-host-policy-runner-consent); "" clears the runner's own
// policy, and a runner that made no choice still lets a project choose log.
func SetHostPolicy(paths config.Paths, which Project, provider, policy string) error {
	if policy != "" && !slices.Contains([]string{config.HostsLog, config.HostsConsent, config.HostsStrict}, policy) {
		return Refused{fmt.Errorf("host policy %q must be %s, %s or %s", policy, config.HostsLog, config.HostsConsent, config.HostsStrict)}
	}
	if which.Key != "" && provider != "" {
		return Refused{errors.New("a host policy is set for a project or a provider, not both")}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := find(cfg, which)
	if err != nil {
		return err
	}
	switch {
	case p != nil:
		p.HostPolicy = policy
	case provider != "":
		j, err := findProvider(cfg, provider)
		if err != nil {
			return err
		}
		cfg.Providers[j].HostPolicy = policy
	default:
		cfg.HostPolicy = policy
	}
	return save(paths, cfg)
}

// SetAutoUpdate turns auto-update on or off for the whole runner. On removes
// the field, as absent is on (decision 2026-12-05-auto-update).
func SetAutoUpdate(paths config.Paths, on bool) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	cfg.AutoUpdate = "off"
	if on {
		cfg.AutoUpdate = ""
	}
	return save(paths, cfg)
}

// SetPin holds the agent CLI client at version for every project, or lets it
// follow its vendor again with "latest" (CLR-317).
func SetPin(paths config.Paths, client, version string) error {
	switch {
	case !slices.Contains(tools.Clients, client):
		return Refused{fmt.Errorf("unknown client %q; use %s", client, strings.Join(tools.Clients, ", "))}
	case version == "latest":
	case client == "agy":
		return Refused{errors.New("agy cannot be pinned: Google's release manifests name only Antigravity CLI's latest release; a release that fails the runner's check is not taken anyway")}
	case !tools.VersionPat.MatchString(version):
		return Refused{fmt.Errorf("version %q is not like 2.1.316", version)}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	if version == "latest" {
		delete(cfg.Pinned, client)
	} else {
		if cfg.Pinned == nil {
			cfg.Pinned = map[string]string{}
		}
		cfg.Pinned[client] = version
	}
	return save(paths, cfg)
}

// SetWebLanguage sets the page's language, one of config.PageLanguages, or
// clears it with "" to take it from Cinderline (decision
// 2026-12-10-page-language).
func SetWebLanguage(paths config.Paths, lang string) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	cfg.WebLanguage = lang
	return save(paths, cfg)
}

// SetTranscriptMaxSize sets the runner-wide transcript_max_size, such as
// "2g", or clears it with "" (decision 2026-11-26-local-web-page).
func SetTranscriptMaxSize(paths config.Paths, value string) error {
	size := strings.ToLower(value)
	if size != "" {
		if _, err := config.ParseTranscriptSize(size); err != nil {
			return Refused{err}
		}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	cfg.TranscriptMaxSize = size
	return save(paths, cfg)
}

// SetWeb turns the local web page on or off and sets its port, runner-wide;
// nil leaves either as it is (decision 2026-11-26-local-web-page).
func SetWeb(paths config.Paths, on *bool, port *int) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	if on != nil {
		cfg.Web = "off"
		if *on {
			cfg.Web = "on"
		}
	}
	if port != nil {
		cfg.WebPort = *port // save refuses a port out of range
	}
	return save(paths, cfg)
}

// Project names one project of the config, as the CLI's --project, -url and
// -workspace do and the routes' bodies with the same names: its key, and its
// URL or workspace when several projects share the key (CSR-97). An empty
// Key names none: the runner-wide value, where a setting has one. Not the
// key alone, as CLR-297 first had it: Willem chose the key with an optional
// URL and workspace, so the CLI keeps -url and -workspace and the page
// reaches a project whose key another shares.
type Project struct {
	Key       string `json:"project"`
	URL       string `json:"url,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// find returns the project of cfg that which names, or nil for none.
func find(cfg *config.Config, which Project) (*config.Project, error) {
	if which.Key == "" {
		if which.URL != "" || which.Workspace != "" {
			return nil, Refused{errors.New("url and workspace need a project")}
		}
		return nil, nil
	}
	p, err := FindByKey(cfg, which.Key, which.URL, which.Workspace)
	if err != nil {
		return nil, Refused{err}
	}
	return &cfg.Projects[slices.IndexFunc(cfg.Projects, func(q config.Project) bool {
		return q.URL == p.URL && q.Workspace == p.Workspace && q.Key == p.Key
	})], nil
}

// FindByKey returns the one project with key, at instance and in ws when
// those are not empty; a key in several places needs them. None is
// NotFound, several Refused.
func FindByKey(cfg *config.Config, key, instance, ws string) (config.Project, error) {
	want := strings.TrimRight(instance, "/")
	var matches []config.Project
	for _, p := range cfg.Projects {
		if p.Key == key && (want == "" || p.URL == want) && (ws == "" || p.Workspace == ws) {
			matches = append(matches, p)
		}
	}
	switch {
	case len(matches) == 0 && (want != "" || ws != ""):
		return config.Project{}, NotFound{fmt.Errorf("no project %s at %s in workspace %s", key, cmp.Or(want, "any URL"), cmp.Or(ws, "any"))}
	case len(matches) == 0:
		return config.Project{}, NotFound{fmt.Errorf("no project %s", key)}
	case len(matches) > 1:
		var places []string
		for _, p := range matches {
			places = append(places, Where(p))
		}
		return config.Project{}, Refused{fmt.Errorf("several projects have key %s; choose one with -url or -workspace: %s", key, strings.Join(places, ", "))}
	}
	return matches[0], nil
}

// Where is p's URL and, outside the default one, its workspace: what tells
// apart two projects with one key (CSR-97).
func Where(p config.Project) string {
	if p.Workspace == config.DefaultWorkspace {
		return p.URL
	}
	return p.URL + " (workspace " + p.Workspace + ")"
}

// SetMemory sets the memory limit of a project's agent containers, such as
// "8g", or clears it with "" (decision 2026-11-24-agent-memory-limit).
func SetMemory(paths config.Paths, project Project, value string) error {
	if project.Key == "" {
		return Refused{errors.New("memory is set for a project; name one")}
	}
	size := strings.ToLower(value)
	if size != "" {
		if _, err := config.ParseMemory(size); err != nil {
			return Refused{err}
		}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := find(cfg, project)
	if err != nil {
		return err
	}
	p.Memory = size
	return save(paths, cfg)
}

// SetParallel sets max_parallel_runs, runner-wide or a project's own, which
// wins over it, or clears it with 0 (decision 2026-11-25-parallel-runs-default).
func SetParallel(paths config.Paths, project Project, n int) error {
	if n < 0 || n > config.MaxParallel {
		return Refused{fmt.Errorf("max_parallel_runs %q must be 1 to %d", strconv.Itoa(n), config.MaxParallel)}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := find(cfg, project)
	if err != nil {
		return err
	}
	if p != nil {
		p.MaxParallelRuns = n
	} else {
		cfg.MaxParallelRuns = n
	}
	return save(paths, cfg)
}

// SetTranscriptDays sets transcript_days, runner-wide or a project's own,
// which wins over it, or clears it with nil (decision 2026-11-26-local-web-page).
func SetTranscriptDays(paths config.Paths, project Project, days *int) error {
	if days != nil && (*days < 0 || *days > config.MaxTranscriptDays) {
		return Refused{fmt.Errorf("transcript_days %q must be 0 to %d", strconv.Itoa(*days), config.MaxTranscriptDays)}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := find(cfg, project)
	if err != nil {
		return err
	}
	if p != nil {
		p.TranscriptDays = days
	} else {
		cfg.TranscriptDays = days
	}
	return save(paths, cfg)
}

// SetLimits sets the runner-wide percents of a client's subscription
// 5-hour and weekly windows at which no run with an agent of that client
// starts, each 1 to 100; nil clears it: no limit. The client is one of
// config.LimitClients (CLR-362; decision 2026-12-08-codex-usage-limits). A
// refusal names the page's field, five_hour or week.
func SetLimits(paths config.Paths, client string, fiveHour, week *int) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	toFiveHour, toWeek := cfg.Limits(client)
	if toFiveHour == nil {
		return Refused{fmt.Errorf("%q has no subscription limits", client)}
	}
	for _, l := range []struct {
		field, key string
		n          *int
		to         *int
	}{{"five_hour", client + "_five_hour_limit", fiveHour, toFiveHour}, {"week", client + "_week_limit", week, toWeek}} {
		*l.to = 0
		if l.n == nil {
			continue
		}
		if *l.n < 1 || *l.n > 100 {
			return Field{l.field, Refused{fmt.Errorf("%s %d must be 1 to 100", l.key, *l.n)}}
		}
		*l.to = *l.n
	}
	return save(paths, cfg)
}
