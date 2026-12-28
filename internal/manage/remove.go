package manage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// RemoveProject deletes the project which names from config.json and
// returns it. Its secrets, which its runs in flight still read (CLR-522),
// and what its ID names elsewhere are DropLocal's, once its loop has ended.
func RemoveProject(paths config.Paths, which Project) (config.Project, error) {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return config.Project{}, err
	}
	defer unlock()
	p, err := FindByKey(cfg, which.Key, which.URL, which.Workspace)
	if err != nil {
		return config.Project{}, err
	}
	cfg.Projects = slices.DeleteFunc(cfg.Projects, func(q config.Project) bool {
		return q.URL == p.URL && q.Workspace == p.Workspace && q.Key == p.Key
	})
	if err := cfg.Save(paths.File); err != nil {
		return config.Project{}, err
	}
	return p, nil
}

// RenameProject sets the key of the project which names to the one its
// instance gives it now, asked with its stored runner token, and its ID
// with it: a remove and an add in one, that keeps the config entry and the
// secrets (decision 2026-11-17-rename-moves-local-names). instance is
// TokenProject's: the daemon's own id, or empty from the CLI. newKey, when not
// empty, must be that key. It refuses while Busy, with the daemon's status
// that status answers once the instance has. It copies the secrets to the
// new ID, saves, then deletes the old ones; one not deleted goes to warn.
// It returns the project before and after: with one ID it had the key
// already, and nothing changed. The old ID's Docker volumes, files, notes
// and outbox are DropLocal's, once its loop has ended.
func RenameProject(ctx context.Context, paths config.Paths, sec *secrets.Secrets, x workspace.Exec, version, instance string, status func() (localapi.Status, error), which Project, newKey string, warn func(error)) (old, p config.Project, err error) {
	cfg, err := Load(paths)
	if err != nil {
		return old, p, err
	}
	old, err = FindByKey(cfg, which.Key, which.URL, which.Workspace)
	if err != nil {
		return old, p, err
	}
	token, _, err := sec.Get(old, secrets.RunnerToken)
	if err != nil {
		return old, p, Refused{fmt.Errorf("%s has no runner token to ask its instance with: %w", old.Key, err)}
	}
	proj, err := TokenProject(ctx, old, token, version, instance)
	if err != nil {
		return old, p, fmt.Errorf("%s: %w", old.Key, err)
	}
	if proj.WorkspaceSlug() != old.Workspace {
		return old, p, Refused{fmt.Errorf("%s's runner token is for workspace %s, not %s", old.Key, proj.WorkspaceSlug(), old.Workspace)}
	}
	if newKey != "" && newKey != proj.Key {
		return old, p, Refused{fmt.Errorf("the instance gives %s the key %s, not %s", old.Key, proj.Key, newKey)}
	}
	p = old
	p.Key = proj.Key
	p.LocalID = p.Label()
	// An entry renamed by 0.4.1 has the new key and still the old ID.
	if p.ID() == old.ID() {
		return old, p, nil
	}
	if err := checkKey(p.Key); err != nil {
		return old, p, err
	}
	st, err := status()
	if err != nil {
		return old, p, err
	}
	if err := Busy(ctx, paths, x, st, old); err != nil {
		return old, p, err
	}

	// Again, as another change may have been saved since.
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return old, p, err
	}
	defer unlock()
	now, err := find(cfg, Project{Key: old.Key, URL: old.URL, Workspace: old.Workspace})
	if err != nil {
		return old, p, err
	}
	for _, q := range cfg.Projects {
		if q.ID() == p.ID() {
			return old, p, Refused{fmt.Errorf("%s at %s already names its Docker volumes and secrets %s; two projects with one name would share them", q.Key, q.URL, p.ID())}
		}
	}
	old = *now
	p = old
	p.Key = proj.Key
	p.LocalID = p.Label()

	// Copy, save, then delete: a failure before the save leaves the old names whole.
	var moved []secrets.Kind
	undo := func(err error) (config.Project, config.Project, error) {
		for _, k := range moved {
			sec.Delete(p, k)
		}
		return old, p, err
	}
	for _, k := range secrets.Kinds(old) {
		v, _, err := sec.Get(old, k)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err == nil {
			moved = append(moved, k) // before Set: it may have stored it and still fail
			_, err = sec.Set(p, k, v)
		}
		if err != nil {
			return undo(err)
		}
	}
	*now = p
	if err := cfg.Save(paths.File); err != nil {
		return undo(err)
	}
	for _, k := range moved {
		if err := sec.Delete(old, k); err != nil {
			warn(err)
		}
	}
	return old, p, nil
}

// Busy says why p's Docker volumes cannot be removed now: they may hold
// work that is not on the forge, or the app is owed a report about it. st
// is the daemon's status, the zero one when no daemon runs.
func Busy(ctx context.Context, paths config.Paths, x workspace.Exec, st localapi.Status, p config.Project) error {
	for _, s := range st.Projects {
		switch {
		case s.Project == p.Label() && len(s.Issues) > 0:
			return Refused{fmt.Errorf("%s is running %s; rename it when the run has ended", p.Key, strings.Join(s.Issues, ", "))}
		case s.Project == p.Label() && len(s.Managers) > 0:
			return Refused{fmt.Errorf("%s is running the Project Manager on %s; rename it when the run has ended", p.Key, strings.Join(s.Managers, ", "))}
		}
	}
	if _, err := os.Stat(run.OutboxFile(paths.State, p)); err == nil {
		return Refused{fmt.Errorf("%s has reports its instance has not received yet; let the runner deliver them, then rename it", p.Key)}
	}
	dir := run.PausedDir(paths.State, p)
	entries, _ := os.ReadDir(dir) // no folder: no notes
	var paused []string
	for _, e := range entries {
		var n run.Note
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && json.Unmarshal(b, &n) == nil && n.Origin == "paused" {
			paused = append(paused, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	if len(paused) > 0 {
		return Refused{fmt.Errorf("%s has paused runs, whose work may not be pushed: %s; rename it when they have ended", p.Key, strings.Join(paused, ", "))}
	}
	if p.NoRepository {
		return nil // its folders are caches with nothing to push (decision 2026-12-20-no-repository)
	}
	// A clone without a kept note, such as one a plain stop cut, may hold
	// work only the runner's tidy pushes (CLR-231).
	dirs, err := (&workspace.Docker{Project: p.ID(), Exec: x}).List(ctx)
	if err != nil {
		return fmt.Errorf("%s's clones could not be listed to check for unpushed work: %w", p.Key, err)
	}
	var unpushed []string
	for _, d := range dirs {
		ref := path.Base(d)
		var n run.Note
		if b, err := os.ReadFile(filepath.Join(dir, ref+".json")); err != nil || json.Unmarshal(b, &n) != nil || n.Origin != "kept" {
			unpushed = append(unpushed, ref)
		}
	}
	if len(unpushed) > 0 {
		return Refused{fmt.Errorf("%s has clones whose work may not be pushed: %s; start the runner (`%s run` or its service) so its tidy pushes them, then rename it", p.Key, strings.Join(unpushed, ", "), name.Name)}
	}
	return nil
}

// Leftovers names what the runner keeps of p outside config.json and where,
// for a warning that DropLocal did not remove it.
func Leftovers(state string, p config.Project) string {
	return fmt.Sprintf("its volumes, listed with `docker volume ls --filter label=%s`; its secrets, the entries of `%s` in the keychain or in secrets.json in %s that end in `%s %s`; its session notes, %s; its outbox, %s; and its runs' files, the folders `%s` in attachments, agent-outbox and library-skills in %s",
		workspace.ProjectLabel(p.ID()), name.Name, state, p.ID(), p.StoredAt(), run.PausedDir(state, p), run.OutboxFile(state, p), p.ID(), state)
}

// DropLocal removes what p's ID names outside config.json: its Docker
// containers, networks and volumes (the clones and the clients' sign-ins,
// decision 2026-11-11-audit-fixes), its runs' attachments, outbox and
// library skills folders and the subscription windows last seen for it
// (CLR-566) unless a project in config.json still has the ID, and its
// secrets, its session notes and its outbox unless a project there still
// has both p's stored address and its ID (CLR-468): a project removed and added again
// keeps what its runs left there, and the secrets it may hold itself. With a
// config.json that cannot be read it removes nothing, as p may be in it
// again (CLR-604). Its runs hold them: call it once p's loop has ended. It
// only warns.
func DropLocal(ctx context.Context, paths config.Paths, sec *secrets.Secrets, x workspace.Exec, p config.Project, warn func(error)) {
	cfg, err := Load(paths)
	if err != nil {
		warn(fmt.Errorf("nothing %s left on this machine is removed, as config.json cannot be read to see whether the project was added again: %w; once it can be read, and only if no project in it has the id `%s`, remove by hand %s", p.Key, err, p.ID(), Leftovers(paths.State, p)))
		return
	}
	// These names carry only the ID, so a namesake on another instance still uses them.
	if !slices.ContainsFunc(cfg.Projects, func(q config.Project) bool { return q.ID() == p.ID() }) {
		label := "label=" + workspace.ProjectLabel(p.ID())
		if err := RemoveLabelled(ctx, x, label); err != nil {
			warn(fmt.Errorf("%s's Docker volumes, with its clones and sign-ins, are not all removed; list them with `docker volume ls --filter %s`: %w", p.Key, label, err))
		}
		if err := run.DropFiles(paths.State, p); err != nil {
			warn(err)
		}
		for _, client := range config.LimitClients {
			if err := run.ForgetWindows(paths.State, client, p); err != nil {
				warn(err)
			}
		}
	}
	keepNotes := false
	var keepSecrets []secrets.Kind
	// A project added again at the same URL keeps the notes and outbox its old runs left (CLR-468).
	if i := slices.IndexFunc(cfg.Projects, func(q config.Project) bool { return q.StoredAt() == p.StoredAt() && q.ID() == p.ID() }); i >= 0 {
		keepNotes, keepSecrets = true, secrets.Kinds(cfg.Projects[i])
	}
	for _, k := range secrets.Kinds(p) {
		if slices.Contains(keepSecrets, k) {
			continue
		}
		if err := sec.Delete(p, k); err != nil {
			warn(err)
		}
	}
	if !keepNotes {
		if err := os.RemoveAll(run.PausedDir(paths.State, p)); err != nil {
			warn(err)
		}
		if err := os.Remove(run.OutboxFile(paths.State, p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			warn(err)
		}
	}
}

// RemoveLabelled removes the containers, networks and volumes with label,
// which names one project or, without a value, all of them.
func RemoveLabelled(ctx context.Context, x workspace.Exec, label string) error {
	for _, step := range [][2][]string{
		{{"ps", "--all", "--quiet", "--filter", label}, {"rm", "--force", "--volumes"}},
		{{"network", "ls", "--quiet", "--filter", label}, {"network", "rm"}},
		{{"volume", "ls", "--quiet", "--filter", label}, {"volume", "rm", "--force"}},
	} {
		if err := DockerRemove(ctx, x, step[0], step[1], nil); err != nil {
			return err
		}
	}
	return nil
}

// DockerRemove lists what list finds and removes it, only what keep says
// when it is set; a list that names nothing runs no rm argument.
func DockerRemove(ctx context.Context, x workspace.Exec, list, rm []string, keep func(string) bool) error {
	out, err := x(ctx, nil, append([]string{"docker"}, list...)...)
	if err != nil {
		return err
	}
	ids := strings.Fields(out)
	if keep != nil {
		ids = slices.DeleteFunc(ids, func(id string) bool { return !keep(id) })
	}
	slices.Sort(ids)
	ids = slices.Compact(ids) // an image with two tags is listed twice
	if len(ids) == 0 {
		return nil
	}
	_, err = x(ctx, nil, append(append([]string{"docker"}, rm...), ids...)...)
	return err
}

// ownImage matches the images the runner builds, by its own tags, and the
// published default image older runners pulled by digest. One with a version
// tag is a project's: the README had compose files name it.
var ownImage = regexp.MustCompile("^(" + name.Name + "-(proxy|default):[0-9a-f]{12}|" + regexp.QuoteMeta(environment.PublishedImage) + "@sha256:[0-9a-f]{64})$")

// RemoveOldImages removes the proxy and default images of other versions of
// the runner, all but this binary's (decision 2026-12-22-old-images-removed).
// One in use stays, as there is no --force, and is an error after the others
// are removed.
func RemoveOldImages(ctx context.Context, x workspace.Exec) error {
	// During an update the old runner's last turns point LocalImage at its own
	// image again. Removing that image's other tag would then keep the image,
	// and leave it without any name once LocalImage moves on. So move it first;
	// while this version's image is not built yet, the old ones wait for the
	// next start.
	_, tagErr := x(ctx, nil, "docker", "tag", environment.DefaultRef(), environment.LocalImage)
	// --digests: without it the digest of an image with no tag is empty, also in a format that names it.
	return DockerRemove(ctx, x, []string{"image", "ls", "--digests", "--format", `{{.Repository}}{{if eq .Tag "<none>"}}@{{.Digest}}{{else}}:{{.Tag}}{{end}}`,
		"--filter", "reference=" + name.Name + "-proxy", "--filter", "reference=" + name.Name + "-default", "--filter", "reference=" + environment.PublishedImage,
	}, []string{"image", "rm"}, func(ref string) bool {
		if tagErr != nil && strings.HasPrefix(ref, name.Name+"-default:") {
			return false
		}
		return ownImage.MatchString(ref) && ref != environment.ProxyTag() && ref != environment.DefaultRef()
	})
}
