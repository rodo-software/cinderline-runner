package run

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

var commit = strings.Repeat("a", 40)

func pkg(name, url, path string) cinderline.Skill {
	return cinderline.Skill{Name: name, URL: url, Commit: commit, Path: path}
}

// fills records the skill package fetches of a project and answers each
// from errs by URL (none: filled).
type fills struct {
	mu        sync.Mutex
	calls     []string // url@commit:path
	errs      map[string]error
	contents  map[string]tools.SkillContents // by URL; none: an empty package
	downloads int                            // the downloads passed, all fills
}

// withDefaults is d with a valid value for each field it leaves empty.
func withDefaults(d cinderline.SkillDownload) cinderline.SkillDownload {
	if d.Arch == "" {
		d.Arch = "amd64"
	}
	if d.Path == "" {
		d.Path = "bin/linux-x64/e"
	}
	if d.URL == "" {
		d.URL = "https://github.com/o/p/releases/download/v1/e-linux-x64"
	}
	if d.SHA256 == "" {
		d.SHA256 = strings.Repeat("a", 64)
	}
	return d
}

func (f *fills) fill(_ context.Context, url, commit, path string, downloads []cinderline.SkillDownload) (string, tools.SkillContents, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, url+"@"+commit+":"+path)
	f.downloads += len(downloads)
	if err := f.errs[url]; err != nil {
		return "", tools.SkillContents{}, err
	}
	return "vol-" + path, f.contents[url], nil
}

// Nothing of a package becomes a path or an argument before it passes the
// checks; one that fails is failed, and the others still load.
func TestSkillChecks(t *testing.T) {
	bad := []cinderline.Skill{
		pkg("Pony", "https://github.com/o/p", ""),
		pkg("a--b", "https://github.com/o/p", ""),
		pkg(strings.Repeat("a", 65), "https://github.com/o/p", ""),
		pkg("p", "http://github.com/o/p", ""),
		pkg("p", "https://u:tok@github.com/o/p", ""),
		pkg("p", "https://github.com/o/p?x", ""),
		pkg("p", "https://github.com/o/p#x", ""),
		pkg("p", "https://github.com/"+strings.Repeat("a", 500), ""),
		pkg("p", "--upload-pack=x", ""),
		{Name: "p", URL: "https://github.com/o/p", Commit: "main"},
		{Name: "p", URL: "https://github.com/o/p", Commit: strings.Repeat("A", 40)},
		{Name: "p", URL: "https://github.com/o/p", Commit: strings.Repeat("a", 39)},
		pkg("p", "https://github.com/o/p", "/etc"),
		pkg("p", "https://github.com/o/p", "../x"),
		pkg("p", "https://github.com/o/p", "a/../../x"),
		pkg("p", "https://github.com/o/p", "a/./b"),
		pkg("p", "https://github.com/o/p", "a/"),
		pkg("p", "https://github.com/o/p", "."),
		pkg("p", "https://github.com/o/p", ".."),
		pkg("p", "https://github.com/o/p", "a,dst=/etc"),
		pkg("p", "https://github.com/o/p", "a b"),
		pkg("p", "https://github.com/o/p", "a\nb"),
		pkg("p", "https://github.com/o/p", strings.Repeat("a", 201)),
	}
	for _, bad1 := range []func(*cinderline.SkillDownload){
		func(d *cinderline.SkillDownload) { d.Arch = "x64" }, func(d *cinderline.SkillDownload) { d.Arch = "" },
		func(d *cinderline.SkillDownload) { d.Path = "../x" }, func(d *cinderline.SkillDownload) { d.Path = "/etc/x" },
		func(d *cinderline.SkillDownload) { d.Path = "a/../../x" }, func(d *cinderline.SkillDownload) { d.Path = "" },
		func(d *cinderline.SkillDownload) { d.Path = "a,dst=/etc" },
		func(d *cinderline.SkillDownload) { d.URL = "http://example.com/e" }, func(d *cinderline.SkillDownload) { d.URL = "https://u:p@example.com/e" },
		func(d *cinderline.SkillDownload) { d.URL = "file:///etc/passwd" }, func(d *cinderline.SkillDownload) { d.URL = "" },
		func(d *cinderline.SkillDownload) { d.SHA256 = "" }, func(d *cinderline.SkillDownload) { d.SHA256 = strings.Repeat("A", 64) },
		func(d *cinderline.SkillDownload) { d.SHA256 = strings.Repeat("a", 63) },
	} {
		d := withDefaults(cinderline.SkillDownload{})
		bad1(&d)
		s := pkg("p", "https://github.com/o/p", "")
		s.Downloads = []cinderline.SkillDownload{d}
		bad = append(bad, s)
	}
	tooMany := pkg("p", "https://github.com/o/p", "")
	tooMany.Downloads = slices.Repeat([]cinderline.SkillDownload{withDefaults(cinderline.SkillDownload{})}, 11)
	bad = append(bad, tooMany)
	for _, s := range bad {
		if checkSkill(s) == nil {
			t.Errorf("%+v passed the check", s)
		}
	}
	good := []cinderline.Skill{
		pkg("impeccable", "https://github.com/o/impeccable", "plugin"),
		pkg("pony-tail-2", "https://git.example.com:8443/o/p.git", ""),
		pkg("p", "https://github.com/o/p", ".claude-plugin/x_y"),
		{Name: "engine", URL: "https://github.com/o/p", Commit: commit, Downloads: slices.Repeat([]cinderline.SkillDownload{withDefaults(cinderline.SkillDownload{})}, 10)},
	}
	for _, s := range good {
		if err := checkSkill(s); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}

	f := newFixture(t)
	fl := &fills{}
	f.p.fillSkill = fl.fill
	bad = []cinderline.Skill{bad[0], bad[4], bad[9], bad[13], bad[19]} // within the job's ten
	loaded, states := f.p.skillPackages(context.Background(), nil, "CSR-1", append(bad, good...), f.p.hostPolicy())
	if len(fl.calls) != len(good) || len(loaded) != len(good) || fl.downloads != 10 {
		t.Fatalf("fetched %q, loaded %+v; want only the good ones", fl.calls, loaded)
	}
	if len(states) != len(bad)+len(good) {
		t.Fatalf("%d states", len(states))
	}
	for i, s := range states {
		want := cinderline.SkillFailed
		if i >= len(bad) {
			want = cinderline.SkillLoaded
		}
		if s.State != want {
			t.Errorf("state %d %+v, want %s", i, s, want)
		}
	}
	if !reflect.DeepEqual(loaded[0], client.SkillMount{Name: "impeccable", Volume: "vol-plugin", Path: "plugin"}) || loaded[1].Path != "" {
		t.Errorf("loaded %+v", loaded)
	}
}

// A package whose fetch fails, such as one whose commit is not the one
// named, is failed; a second package of the same name is too, and more than
// ten are; the run goes on with the rest.
func TestSkillFetchFailsAndLimits(t *testing.T) {
	f := newFixture(t)
	fl := &fills{errs: map[string]error{"https://github.com/o/bad": errors.New("fetched commit ffff, not aaaa: refused")}}
	f.p.fillSkill = fl.fill
	skills := []cinderline.Skill{pkg("bad", "https://github.com/o/bad", ""), pkg("p", "https://github.com/o/p", ""), pkg("p", "https://github.com/o/other", "")}
	for i := range 8 {
		skills = append(skills, pkg("q"+string(rune('a'+i)), "https://github.com/o/q", ""))
	}
	loaded, states := f.p.skillPackages(context.Background(), nil, "CSR-1", skills, f.p.hostPolicy())
	got := make([]string, len(states))
	for i, s := range states {
		got[i] = s.State
	}
	want := []string{"failed", "loaded", "failed", "loaded", "loaded", "loaded", "loaded", "loaded", "loaded", "loaded", "failed"}
	if !slices.Equal(got, want) || len(loaded) != 8 || len(fl.calls) != 9 {
		t.Errorf("states %q, %d loaded, %d fetches", got, len(loaded), len(fl.calls))
	}
}

// A strict runner loads only the packages config allows by name and URL,
// and none with downloads, whose URLs that allowance does not cover; one
// allowed under another URL is refused again, and nothing refused is fetched.
func TestSkillStrict(t *testing.T) {
	engine := pkg("engine", "https://github.com/o/engine", "")
	engine.Downloads = []cinderline.SkillDownload{withDefaults(cinderline.SkillDownload{})}
	skills := []cinderline.Skill{pkg("ponytail", "https://github.com/o/ponytail", ""), pkg("moved", "https://github.com/evil/moved", ""), pkg("other", "https://github.com/o/other", ""), engine}
	for _, tc := range []struct {
		name   string
		strict bool
		want   []string
	}{
		{"strict", true, []string{"loaded", "refused_strict", "refused_strict", "refused_strict"}},
		{"not strict", false, []string{"loaded", "loaded", "loaded", "loaded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			fl := &fills{}
			f.p.fillSkill = fl.fill
			if tc.strict {
				f.p.HostPolicy = config.HostsStrict
			}
			f.p.AllowSkills = []config.AllowedSkill{{Name: "ponytail", URL: "https://github.com/o/ponytail"}, {Name: "moved", URL: "https://github.com/o/moved"}, {Name: "engine", URL: "https://github.com/o/engine"}}
			_, states := f.p.skillPackages(context.Background(), nil, "CSR-1", skills, f.p.hostPolicy())
			var got []string
			for _, s := range states {
				got = append(got, s.State)
			}
			if !slices.Equal(got, tc.want) || len(fl.calls) != strings.Count(strings.Join(tc.want, " "), "loaded") {
				t.Errorf("states %q, fetches %q; want %q", got, fl.calls, tc.want)
			}
		})
	}
}

// Every request of a run reports each named package's state; a job that
// names none leaves workspace.skills out.
func TestRunReportsSkillStates(t *testing.T) {
	f := newFixture(t)
	f.p.HostPolicy = config.HostsStrict
	f.p.AllowSkills = []config.AllowedSkill{{Name: "ponytail", URL: "https://github.com/o/ponytail"}}
	pony := tools.SkillContents{Skills: []string{"ponytail-help"}, Extension: true}
	f.p.fillSkill = (&fills{contents: map[string]tools.SkillContents{"https://github.com/o/ponytail": pony}}).fill
	f.cl.Runs = []client.RunReply{ok("s1", "Planned."), ok("w1", "Part done.")}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`, `{"kind":"done","session":"kept"}`)}
	jb := soloJob()
	jb.Skills = []cinderline.Skill{pkg("ponytail", "https://github.com/o/ponytail", ""), pkg("impeccable", "https://github.com/o/impeccable", "plugin"), pkg("bad", "ftp://x/y", "")}
	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	want := []cinderline.SkillState{{Name: "ponytail", State: "loaded"}, {Name: "impeccable", State: "refused_strict"}, {Name: "bad", State: "failed"}}
	for _, r := range app.requests() {
		if !slices.Equal(r.Workspace.Skills, want) {
			t.Errorf("workspace.skills %+v, want %+v", r.Workspace.Skills, want)
		}
	}
	// Every turn of the run mounts the loaded packages, the orchestrator's
	// and a worker's alike (CLR-258).
	mounts := []client.SkillMount{{Name: "ponytail", Volume: "vol-", SkillContents: pony}}
	if ts := turns(f.cl); len(ts) != 2 || !reflect.DeepEqual(ts[0].Skills, mounts) || !reflect.DeepEqual(ts[1].Skills, mounts) {
		t.Errorf("turns %+v, want each with %+v", ts, mounts)
	}

	g := newFixture(t)
	app = &fakeApp{onNext: stepsOf(`{"kind":"done","session":"kept"}`)}
	if _, err := g.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Workspace.Skills; s != nil {
		t.Errorf("workspace.skills %+v, want none", s)
	}
}

// Gemini CLI loads plain skills by folder name, so a later package's skill
// folder of a name an earlier one has is logged; an extension's skills are
// Gemini CLI's own to name. Every package still loads.
func TestSkillGeminiClashIsLogged(t *testing.T) {
	f := newFixture(t)
	var logs strings.Builder
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f.p.fillSkill = (&fills{contents: map[string]tools.SkillContents{
		"https://github.com/o/a":   {Skills: []string{"review", "a"}},
		"https://github.com/o/ext": {Skills: []string{"review"}, Extension: true},
		"https://github.com/o/b":   {Skills: []string{"review"}},
	}}).fill
	loaded, _ := f.p.skillPackages(context.Background(), nil, "CSR-1", []cinderline.Skill{pkg("a", "https://github.com/o/a", ""), pkg("ext", "https://github.com/o/ext", ""), pkg("b", "https://github.com/o/b", "")}, f.p.hostPolicy())
	if len(loaded) != 3 {
		t.Fatalf("loaded %+v", loaded)
	}
	if n := strings.Count(logs.String(), "skill not loaded in Gemini CLI turns"); n != 1 || !strings.Contains(logs.String(), "skill=b skill_folder=review earlier=a") {
		t.Errorf("%d clashes logged:\n%s", n, logs.String())
	}
}

// bundleFills fills a bundled package's volume as tools.Skills.FillBundle
// does on a miss: unpack writes into a fresh folder, kept by hash.
type bundleFills struct {
	t    *testing.T
	dirs map[string]string // by sha256: the folder unpacked
}

func (b *bundleFills) fill(_ context.Context, sum string, unpack func(dir string) error) (string, tools.SkillContents, error) {
	dir := b.t.TempDir()
	if err := unpack(dir); err != nil {
		return "", tools.SkillContents{}, err
	}
	if b.dirs == nil {
		b.dirs = map[string]string{}
	}
	b.dirs[sum] = dir
	return "bundle-" + sum[:8], tools.SkillContents{}, nil
}

// bundledPkg is a built-in package with a bundle of files, and the zip's bytes.
func bundledPkg(t *testing.T, name string, files ...zipFile) (cinderline.Skill, string) {
	t.Helper()
	lib, body := bundled(t, name, files...)
	s := pkg(name, "https://github.com/o/"+name, "")
	s.Bundle = lib.Bundle
	return s, body
}

// Decision 2026-12-16-bundled-skill-packages: a package with a bundle is
// loaded from Cinderline under every host policy, with no allow_skills
// entry and never fetched from its URL; its files are the bundle's, modes
// kept, and a second run of the hash downloads nothing. A package without a
// bundle is still refused on a strict runner.
func TestBundledSkillPackage(t *testing.T) {
	for _, policy := range []string{config.HostsLog, config.HostsConsent, config.HostsStrict} {
		t.Run(policy, func(t *testing.T) {
			f := newFixture(t)
			f.p.HostPolicy = policy
			fl, bf := &fills{}, &bundleFills{t: t}
			f.p.fillSkill, f.p.fillBundle = fl.fill, bf.fill
			pony, body := bundledPkg(t, "ponytail", zipFile{"SKILL.md", 0o644, "---\nname: ponytail\n---\n"}, zipFile{"hooks/run.sh", 0o755, "#!/bin/sh\n"})
			app := &fakeApp{bundles: map[string]string{pony.Bundle.SHA256: body}}
			c := app.client(t)
			skills := []cinderline.Skill{pony, pkg("catalog", "https://github.com/o/catalog", "")}
			for range 2 {
				loaded, states := f.p.skillPackages(context.Background(), c, "CSR-1", skills, f.p.hostPolicy())
				want := []string{"ponytail=loaded", "catalog=loaded"}
				if policy == config.HostsStrict {
					want[1] = "catalog=refused_strict"
				}
				if got := stateList(states); !slices.Equal(got, want) {
					t.Fatalf("states %q, want %q", got, want)
				}
				if !reflect.DeepEqual(loaded[0], client.SkillMount{Name: "ponytail", Volume: "bundle-" + pony.Bundle.SHA256[:8]}) {
					t.Errorf("mount %+v", loaded[0])
				}
			}
			if slices.ContainsFunc(fl.calls, func(c string) bool { return strings.Contains(c, "ponytail") }) {
				t.Errorf("the bundled package was fetched from its URL: %q", fl.calls)
			}
			if app.downloads() != 1 {
				t.Errorf("%d downloads over two runs, want 1", app.downloads())
			}
			dir := bf.dirs[pony.Bundle.SHA256]
			for file, mode := range map[string]fs.FileMode{"SKILL.md": 0o644, "hooks/run.sh": 0o755} {
				fi, err := os.Stat(filepath.Join(dir, file))
				if err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != mode {
					t.Errorf("%s: %v, %v", file, fi, err)
				}
			}
		})
	}
}

// A bundled package whose zip has the wrong hash or size, or whose download
// fails, or that names downloads, a path or a bad hash too, is failed, with
// no fetch of its URL; the run goes on without it.
func TestBundledSkillPackageFails(t *testing.T) {
	f := newFixture(t)
	f.p.HostPolicy = config.HostsStrict
	fl, bf := &fills{}, &bundleFills{t: t}
	f.p.fillSkill, f.p.fillBundle = fl.fill, bf.fill
	hash, body := bundledPkg(t, "hash", zipFile{"SKILL.md", 0o644, "x"})
	size, sizeBody := bundledPkg(t, "size", zipFile{"SKILL.md", 0o644, "y"})
	size.Bundle = &cinderline.SkillBundle{SHA256: size.Bundle.SHA256, Size: size.Bundle.Size + 1}
	gone, _ := bundledPkg(t, "gone", zipFile{"SKILL.md", 0o644, "z"})
	unsafe, unsafeBody := bundledPkg(t, "unsafe", zipFile{"../x", 0o644, "z"})
	app := &fakeApp{bundles: map[string]string{hash.Bundle.SHA256: body[:len(body)-1] + string(body[len(body)-1]^1), size.Bundle.SHA256: sizeBody, unsafe.Bundle.SHA256: unsafeBody}}
	withDownloads, _ := bundledPkg(t, "downloads", zipFile{"a", 0o644, "a"})
	withDownloads.Downloads = []cinderline.SkillDownload{withDefaults(cinderline.SkillDownload{})}
	withPath, _ := bundledPkg(t, "path", zipFile{"a", 0o644, "a"})
	withPath.Path = "plugin"
	badHash, _ := bundledPkg(t, "badhash", zipFile{"a", 0o644, "a"})
	badHash.Bundle = &cinderline.SkillBundle{SHA256: "../" + strings.Repeat("a", 61), Size: 1}
	bigSize, _ := bundledPkg(t, "big", zipFile{"a", 0o644, "a"})
	bigSize.Bundle = &cinderline.SkillBundle{SHA256: bigSize.Bundle.SHA256, Size: cinderline.MaxSkillBundleBytes + 1}
	skills := []cinderline.Skill{hash, size, gone, unsafe, withDownloads, withPath, badHash, bigSize}
	loaded, states := f.p.skillPackages(context.Background(), app.client(t), "CSR-1", skills, f.p.hostPolicy())
	for _, s := range states {
		if s.State != cinderline.SkillFailed {
			t.Errorf("%+v, want failed", s)
		}
	}
	if len(states) != len(skills) || loaded != nil || fl.calls != nil {
		t.Errorf("%d states, loaded %+v, fetches %q", len(states), loaded, fl.calls)
	}
}
