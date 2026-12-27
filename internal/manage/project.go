package manage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// NewProject is what `add` asks for a project. Its key and workspace are
// not asked: they come from the instance.
type NewProject struct {
	URL         string `json:"url"`
	RunnerToken string `json:"runner_token"`
	// Repository is typed on this machine only: the instance's is neither
	// offered nor compared (decision 2026-12-08-runner-owns-repository).
	Repository string `json:"repository"`
	GitToken   string `json:"git_token"`
	// Forge is one of config.ForgeKinds; "": told from the repository's host.
	Forge string `json:"forge"`
	// NoRepository adds the project without a repository, and then without
	// a forge and a git token (decision 2026-12-20-no-repository).
	NoRepository bool `json:"no_repository"`
}

// ErrTokenRejected is the instance refusing the runner token; add asks it again.
var ErrTokenRejected = errors.New("the instance rejected this runner token")

// ErrTokenInUse is a 423 to the token check: a runner that is online uses the
// token, perhaps this machine's own, as the CLI sends no instance id
// (decision 2026-12-05-one-active-runner); add asks the token again. A project
// has a runner per person (decision 2026-12-24-runner-per-person).
var ErrTokenInUse = errors.New("this runner token is in use by a runner that is online, and one runner token is for one runner: create a new runner token on the project's Runners page in " + name.Name + " to move your runner to this machine (that stops your other runner, not your colleagues' runners), or stop the other runner and try again after two minutes (about four in a project where nothing happened for a while)")

// CheckInstanceURL refuses a URL the runner token may not be sent to
// (decision 2026-11-19-https-instance) and returns it without a trailing slash.
func CheckInstanceURL(v string) (string, error) {
	if err := config.CheckInstanceURL(v); err != nil {
		return "", Refused{fmt.Errorf("%q %w", v, err)}
	}
	return strings.TrimRight(v, "/"), nil
}

// Instance asks the instance at url, checked first, which project token is
// for. A refused token is Refused with ErrTokenRejected, one in use with
// ErrTokenInUse, any other failure Refused too: add asks the URL again. Each is a Field of NewProject's.
// No error holds the token.
func Instance(ctx context.Context, url, token, version string) (cinderline.Project, error) {
	url, err := CheckInstanceURL(url)
	if err != nil {
		return cinderline.Project{}, Field{"url", err}
	}
	if token == "" {
		return cinderline.Project{}, Field{"runner_token", Refused{errors.New("a runner token is needed")}}
	}
	proj, err := cinderline.New(url, token, version).Project(ctx)
	var apiErr *cinderline.APIError
	if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
		return proj, Field{"runner_token", Refused{ErrTokenRejected}}
	}
	if cinderline.AnotherInstance(err) {
		return proj, Field{"runner_token", Refused{ErrTokenInUse}}
	}
	if err != nil {
		msg := strings.ReplaceAll(err.Error(), token, "[redacted runner token]") // an app could echo it
		return proj, Field{"url", Refused{fmt.Errorf("%s could not be reached as a %s instance: %s", url, name.Name, msg)}}
	}
	return proj, nil
}

// Entry is the config entry for the instance's project proj at url, or
// why cfg cannot take it.
func Entry(cfg *config.Config, url string, proj cinderline.Project) (config.Project, error) {
	p := config.Project{URL: url, Key: proj.Key, Workspace: proj.WorkspaceSlug()}
	p.LocalID = p.Label() // stays until `rename`, whatever the key becomes in the app
	if err := checkKey(p.Key); err != nil {
		return p, Field{"url", err} // the instance's answer is wrong, as in Instance
	}
	for _, q := range cfg.Projects {
		if q.URL == p.URL && q.Key == p.Key && q.Workspace == p.Workspace {
			return p, Refused{text.Wrap(fmt.Errorf("%s at %s is already added, in workspace %s; run `%s remove -url %s -workspace %s %s` first", p.Key, p.URL, q.Workspace, name.Name, q.URL, q.Workspace, q.Key), codeAlreadyAdded, nil)}
		}
		// Docker volumes are named by the ID (decision 2026-11-11-audit-fixes, CSR-97).
		if q.ID() == p.ID() {
			return p, Refused{text.Wrap(fmt.Errorf("%s at %s already names its Docker volumes and secrets %s, perhaps its key before a rename; two projects with one name would share them", q.Key, q.URL, p.ID()), codeAlreadyAdded, nil)}
		}
	}
	return p, nil
}

// checkKey refuses a key from the instance that Docker names cannot hold.
// Not in config's Validate, so a config.json that has one still loads (CLR-539).
func checkKey(key string) error {
	if !config.DockerName.MatchString(key) {
		return Refused{fmt.Errorf("the instance gives the project the key %q, but a key must be letters, digits, - and _, as it names Docker volumes", key)}
	}
	return nil
}

// CheckRepository refuses a repository the git token may not be sent to.
func CheckRepository(v string) error {
	if v == "" {
		return Refused{errors.New("a repository is needed")}
	}
	if err := config.CheckRepositoryURL(v); err != nil {
		return Refused{err}
	}
	return nil
}

// CheckForge refuses a forge kind config.json does not take, or one the
// repository cannot be on; "" tells it from the host and is always fine.
func CheckForge(repository, kind string) error {
	if kind == "" {
		return nil
	}
	if !slices.Contains(config.ForgeKinds, kind) {
		return Refused{fmt.Errorf("forge %q must be %s, or empty to tell it from the repository's host", kind, strings.Join(config.ForgeKinds, ", "))}
	}
	if _, err := forge.New(kind, repository, ""); err != nil {
		return Refused{err}
	}
	return nil
}

// SetForge sets a project's forge kind, or clears it with "" so it is told
// from the repository's host (decision 2026-12-08-runner-owns-repository).
func SetForge(paths config.Paths, project Project, kind string) error {
	return setForge(paths, project, kind, false)
}

// TakeForge sets kind, the forge the instance names, as the project's own
// unless it has one by now: the one-time takeover (decision
// 2026-12-08-runner-owns-repository), which never replaces one set meanwhile.
func TakeForge(paths config.Paths, project Project, kind string) error {
	Writes.Lock() // not in setForge: the page calls SetForge with it held
	defer Writes.Unlock()
	return setForge(paths, project, kind, true)
}

// SetConnections saves cs, the connections the app's project block lists
// now, as the project's, for secrets.Kinds and `key set` (decision
// 2026-12-20-connection-credentials). The loop calls it when they change.
func SetConnections(paths config.Paths, project Project, cs []config.Connection) error {
	Writes.Lock()
	defer Writes.Unlock()
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := find(cfg, project)
	if err != nil || p == nil {
		return cmp.Or(err, error(Refused{errors.New("connections are a project's; name one")}))
	}
	p.Connections = cs
	return save(paths, cfg)
}

// MoveProject makes to the address of the project with ID id, which was at
// from, as its workspace moved there, in one write of config.json. Nothing
// else moves: what the runner keeps for it stays named by StoredAt (decision
// 2026-12-27-follow-moved-workspace). A project at to already is left as it
// is. The loop calls it, after its checks of to.
func MoveProject(paths config.Paths, id, from, to string) error {
	Writes.Lock()
	defer Writes.Unlock()
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	p, i, err := findProject(cfg, id)
	if err != nil {
		return err
	}
	switch p.URL {
	case to:
		return nil
	case from:
	default:
		return Refused{fmt.Errorf("%s is at %s now, not at %s", p.Key, p.URL, from)}
	}
	p.StoredURL, p.URL, p.Moved = p.StoredAt(), to, &config.Move{From: from, To: to, At: time.Now().UTC().Truncate(time.Second)}
	cfg.Projects[i] = p
	return save(paths, cfg)
}

func setForge(paths config.Paths, project Project, kind string, keep bool) error {
	if project.Key == "" {
		return Refused{errors.New("forge is set for a project; name one")}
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
	if keep && p.Forge != "" {
		return nil
	}
	if !p.HasRepository() {
		return Refused{fmt.Errorf("%s has no repository, so no forge", p.Key)}
	}
	if err := CheckForge(p.Repository, kind); err != nil {
		return err
	}
	p.Forge = kind
	return save(paths, cfg)
}

// AddProject adds the project in, with the checks add makes in its order:
// the URL before the runner token is sent, the token against the
// instance, that the project is not added yet, the repository, its forge,
// the git token (stored, not checked against the forge). It stores both tokens in
// sec and returns the project and where the runner and the git token went.
// No error holds a token.
func AddProject(ctx context.Context, paths config.Paths, sec *secrets.Secrets, version string, in NewProject) (config.Project, [2]secrets.Store, error) {
	proj, err := Instance(ctx, in.URL, in.RunnerToken, version)
	if err != nil {
		return config.Project{}, [2]secrets.Store{}, err
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return config.Project{}, [2]secrets.Store{}, err
	}
	defer unlock()
	return addChecked(paths, sec, cfg, proj, in)
}

// addChecked is AddProject once the instance has said the token is proj's,
// on cfg, which the caller got from loadToChange.
func addChecked(paths config.Paths, sec *secrets.Secrets, cfg *config.Config, proj cinderline.Project, in NewProject) (config.Project, [2]secrets.Store, error) {
	var stores [2]secrets.Store
	p, err := Entry(cfg, strings.TrimRight(in.URL, "/"), proj)
	if err != nil {
		return config.Project{}, stores, err
	}
	if err := checkRepository(in); err != nil {
		return config.Project{}, stores, err
	}
	p.Repository, p.Forge, p.NoRepository = in.Repository, in.Forge, in.NoRepository
	redact.Add("runner token", in.RunnerToken) // so the log never shows them either
	redact.Add("git token", in.GitToken)

	// The config first, so a failed save stores no secrets.
	others := cfg.Projects
	cfg.Projects = append(slices.Clone(others), p)
	if err := save(paths, cfg); err != nil {
		return config.Project{}, stores, err
	}
	for i, s := range []struct {
		kind  secrets.Kind
		value string
	}{{secrets.RunnerToken, in.RunnerToken}, {secrets.GitToken, in.GitToken}} {
		if s.value == "" {
			continue // no git token without a repository
		}
		if stores[i], err = sec.Set(p, s.kind, s.value); err != nil {
			return config.Project{}, stores, undoAdd(paths, sec, cfg, others, p, err)
		}
	}
	return p, stores, nil
}

// checkRepository checks in's repository, its forge and its git token, or,
// for a project without a repository, that it names none of the three.
func checkRepository(in NewProject) error {
	if in.NoRepository {
		for _, f := range []struct{ field, value string }{{"repository", in.Repository}, {"forge", in.Forge}, {"git_token", in.GitToken}} {
			if f.value != "" {
				return Field{f.field, Refused{errors.New("a project without a repository takes no repository, forge or git token")}}
			}
		}
		return nil
	}
	if err := CheckRepository(in.Repository); err != nil {
		return Field{"repository", err}
	}
	if err := CheckForge(in.Repository, in.Forge); err != nil {
		return Field{"forge", err}
	}
	if in.GitToken == "" {
		return Field{"git_token", Refused{errors.New("a git token is needed")}}
	}
	return nil
}

// undoAdd removes p and its tokens again after err, a failed Set, and
// returns err with what failed in the undo.
func undoAdd(paths config.Paths, sec *secrets.Secrets, cfg *config.Config, others []config.Project, p config.Project, err error) error {
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if derr := sec.Delete(p, k); derr != nil {
			err = fmt.Errorf("%w; deleting the %s again: %v", err, k, derr)
		}
	}
	cfg.Projects = others
	if serr := cfg.Save(paths.File); serr != nil {
		err = fmt.Errorf("%w; restoring %s: %v", err, paths.File, serr)
	}
	return err
}
