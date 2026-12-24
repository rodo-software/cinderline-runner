package workspace

import (
	"cmp"
	"context"
	"log/slog"
	"path"
	"slices"
	"strings"
)

// placeholder is the name of the index entry nestedAsFiles puts in a nested
// repository. No such file exists, so git add --all takes the entry out again.
const placeholder = ".runner-placeholder"

// filledScript prints those of the folders $1... in the clone that hold
// anything, each ended by a NUL.
const filledScript = `for p; do [ -z "$(ls -A "./$p" 2>/dev/null)" ] || printf '%s\0' "$p"; done`

// nestedAsFiles makes the next git add --all take the files of each
// repository inside the clone as the clone's own (decision
// 2026-12-24-nested-repositories-as-files). By itself git adds such a
// repository as a link without its files, or fails when it has no commit.
// Submodules listed in .gitmodules stay links, and so does a link whose
// folder is empty: there are no files to put in its place.
//
// Git takes a folder for a repository of its own only while the index has
// nothing in it, so one entry in each is enough. The nested .git stays: a
// later turn or the check may use it. No git runs in a nested repository,
// and git itself finds them, so ignored folders and symlinks are left out as
// for any other file.
func (d *Docker) nestedAsFiles(ctx context.Context, dir string) error {
	seen := map[string]bool{}
	for { // a repository inside a repository shows once the outer one is a normal folder
		out, err := d.git(ctx, dir, "ls-files", "-t", "-s", "-o", "--exclude-standard", "-z")
		if err != nil {
			return err
		}
		var repos, links []string
		for _, e := range strings.Split(out, "\x00") {
			if p, ok := strings.CutPrefix(e, "? "); ok { // untracked: "? <path>", a repository's ends in /
				if p, ok = strings.CutSuffix(p, "/"); ok && !seen[p] {
					repos = append(repos, p)
				}
			} else if info, p, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(info, "H 160000 ") && !seen[p] {
				links = append(links, p)
			}
		}
		if len(repos)+len(links) == 0 {
			return nil
		}
		submodules, err := d.submodules(ctx, dir)
		if err != nil {
			return err
		}
		listed := func(p string) bool { seen[p] = true; return slices.Contains(submodules, p) }
		repos, links = slices.DeleteFunc(repos, listed), slices.DeleteFunc(links, listed)
		if len(links) > 0 {
			if out, err = d.cloneShell(ctx, dir, filledScript, links...); err != nil {
				return err
			}
			repos = append(repos, strings.FieldsFunc(out, func(r rune) bool { return r == 0 })...)
		}
		if len(repos) == 0 {
			return nil
		}
		blob, err := d.git(ctx, dir, "hash-object", "-w", "/dev/null")
		if err != nil {
			return err
		}
		args := []string{"update-index", "--add", "--replace"} // --replace: the entry takes a link's place
		for _, p := range repos {
			args = append(args, "--cacheinfo", "100644,"+strings.TrimSpace(blob)+","+p+"/"+placeholder)
		}
		if _, err := d.git(ctx, dir, args...); err != nil {
			return err
		}
		cmp.Or(d.Logger, slog.Default()).Info("repositories inside the clone committed as normal files", "project", d.Project, "issue", path.Base(dir), "paths", repos)
	}
}

// submodules lists the paths of the submodules in the clone's .gitmodules.
func (d *Docker) submodules(ctx context.Context, dir string) ([]string, error) {
	out, err := d.git(ctx, dir, "config", "--file", ".gitmodules", "-z", "--get-regexp", `^submodule\..*\.path$`)
	if found, err := ExitedZero(err); !found { // exit 1: none, or no such file
		return nil, err
	}
	var paths []string
	for _, kv := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		_, p, _ := strings.Cut(kv, "\n")
		paths = append(paths, path.Clean(p))
	}
	return paths, nil
}
