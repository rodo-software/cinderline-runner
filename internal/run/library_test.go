package run

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

func libSkill(name string) cinderline.LibrarySkill {
	return cinderline.LibrarySkill{Name: name, Text: "---\nname: " + name + "\ndescription: \"SECRET-" + name + "\"\n---\n\nBody of " + name + ".\n"}
}

// CLR-347: a library skill's name is checked as a package's, and its text
// is at most the contract's length in characters, not bytes.
func TestLibrarySkillCheck(t *testing.T) {
	for _, s := range []cinderline.LibrarySkill{
		{Name: "Review"}, {Name: "a--b"}, {Name: "../x"}, {Name: "a/b"}, {Name: ""}, {Name: "a,dst=/etc"},
		{Name: strings.Repeat("a", 65)},
		{Name: "big", Text: strings.Repeat("a", maxLibrarySkillText+1)},
		{Name: "path", Bundle: &cinderline.SkillBundle{SHA256: "../../x", Size: 1}},
		{Name: "upper", Bundle: &cinderline.SkillBundle{SHA256: strings.Repeat("AB", 32), Size: 1}},
		{Name: "empty", Bundle: &cinderline.SkillBundle{SHA256: strings.Repeat("ab", 32)}},
		{Name: "huge", Bundle: &cinderline.SkillBundle{SHA256: strings.Repeat("ab", 32), Size: cinderline.MaxSkillBundleBytes + 1}},
	} {
		if checkLibrarySkill(s) == nil {
			t.Errorf("%.80q passed the check", s.Name)
		}
	}
	for _, s := range []cinderline.LibrarySkill{
		{Name: "review"}, {Name: "a-b-2"}, {Name: strings.Repeat("a", 64)},
		{Name: "max", Text: strings.Repeat("é", maxLibrarySkillText)},
		{Name: "files", Bundle: &cinderline.SkillBundle{SHA256: strings.Repeat("ab", 32), Size: cinderline.MaxSkillBundleBytes}},
	} {
		if err := checkLibrarySkill(s); err != nil {
			t.Errorf("%q: %v", s.Name, err)
		}
	}
}

// Each skill that passes is written unchanged as skills/<name>/SKILL.md in
// the run's folder; a bad name, a text over the limit, a repeated name and
// an 11th entry are failed and the others still load. No text reaches the
// log, and a name a package's skill has in Gemini CLI is logged.
func TestWriteLibrarySkills(t *testing.T) {
	f := newFixture(t)
	var logs strings.Builder
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	c := (&fakeApp{}).client(t)
	big := libSkill("big")
	big.Text = strings.Repeat("a", maxLibrarySkillText+1)
	skills := []cinderline.LibrarySkill{libSkill("review"), libSkill("Bad"), big, libSkill("review")}
	for i := range 6 {
		skills = append(skills, libSkill("s"+string(rune('a'+i))))
	}
	skills = append(skills, libSkill("eleventh"))
	packages := []client.SkillMount{{Name: "p", SkillContents: tools.SkillContents{Skills: []string{"sa"}}}}

	dir, names, states := f.p.writeLibrarySkills(context.Background(), c, "CSR-1", skills, packages)
	if want := filepath.Join(f.p.State, "library-skills", cfg.ID(), "CSR-1"); dir != want {
		t.Errorf("dir %q, want %q", dir, want)
	}
	if want := []string{"review", "sa", "sb", "sc", "sd", "se", "sf"}; !slices.Equal(names, want) {
		t.Errorf("names %q, want %q", names, want)
	}
	var got []string
	for _, s := range states {
		got = append(got, s.Name+"="+s.State)
	}
	want := []string{"review=loaded", "Bad=failed", "big=failed", "review=failed", "sa=loaded", "sb=loaded", "sc=loaded", "sd=loaded", "se=loaded", "sf=loaded", "eleventh=failed"}
	if !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, "skills", n, "SKILL.md"))
		if err != nil || string(b) != libSkill(n).Text {
			t.Errorf("%s: %q, %v", n, b, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "skills"))
	if len(entries) != len(names) {
		t.Errorf("%d folders written, want %d", len(entries), len(names))
	}
	if strings.Contains(logs.String(), "SECRET") || strings.Contains(logs.String(), "aaaa") {
		t.Errorf("a skill's text was logged:\n%s", logs.String())
	}
	if n := strings.Count(logs.String(), "library skill not loaded in Gemini CLI turns"); n != 1 || !strings.Contains(logs.String(), "skill=sa package=p") {
		t.Errorf("%d clashes logged:\n%s", n, logs.String())
	}

	// A job without library skills writes nothing and mounts nothing.
	if dir, names, states := f.p.writeLibrarySkills(context.Background(), c, "CSR-2", nil, nil); dir != "" || names != nil || states != nil {
		t.Errorf("none: %q %q %v", dir, names, states)
	}
}

// A run on a strict runner loads its library skills, a bundle's files too
// (CLR-420: the runner downloads it, no container), while a package
// without an allowance stays refused; every turn gets them and the
// first request reports them. The check gets none, and nothing is left
// once the run ends.
func TestRunLoadsLibrarySkills(t *testing.T) {
	f := newFixture(t)
	f.p.HostPolicy = config.HostsStrict
	f.p.AllowSkills = []config.AllowedSkill{{Name: "ponytail", URL: "https://github.com/o/ponytail"}}
	f.p.fillSkill = (&fills{}).fill
	f.cl.Runs = []client.RunReply{ok("s1", "Planned."), ok("w1", "Part done.")}
	f.env.Runs = []environment.RunReply{{}}
	dir := libraryDir(f.p.State, cfg, "CSR-1")
	var during, scripts []string // the files the run's folder held while it ran
	steps := stepsOf(runNew, `{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`,
		`{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, `{"kind":"done","session":"kept"}`)
	review, body := bundled(t, "review", zipFile{"scripts/check.py", 0o755, "print()\n"})
	app := &fakeApp{bundles: map[string]string{review.Bundle.SHA256: body}, onNext: func(n int, ref string, r cinderline.NextRequest) reply {
		if n == 1 {
			during, _ = filepath.Glob(filepath.Join(dir, "skills", "*", "SKILL.md"))
			scripts, _ = filepath.Glob(filepath.Join(dir, "skills", "review", "scripts", "*"))
		}
		return steps(n, ref, r)
	}}
	jb := soloJob()
	jb.Skills = []cinderline.Skill{pkg("impeccable", "https://github.com/o/impeccable", "")}
	jb.LibrarySkills = []cinderline.LibrarySkill{libSkill("impeccable"), review}
	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	reqs := app.requests()
	if want := []cinderline.SkillState{{Name: "impeccable", State: "loaded"}, {Name: "review", State: "loaded"}}; !slices.Equal(reqs[0].Workspace.LibrarySkills, want) {
		t.Errorf("workspace.library_skills %+v, want %+v", reqs[0].Workspace.LibrarySkills, want)
	}
	if s := reqs[0].Workspace.Skills; len(s) != 1 || s[0].State != cinderline.SkillRefusedStrict {
		t.Errorf("workspace.skills %+v, want impeccable refused", s)
	}
	ts := turns(f.cl)
	if len(ts) != 2 {
		t.Fatalf("%d turns", len(ts))
	}
	for _, turn := range ts {
		if turn.Library != dir || !slices.Equal(turn.LibrarySkills, []string{"impeccable", "review"}) || turn.Skills != nil {
			t.Errorf("turn has library %q %q and packages %+v", turn.Library, turn.LibrarySkills, turn.Skills)
		}
	}
	if len(scripts) != 1 || app.downloads() != 1 {
		t.Errorf("during the run the bundle's folder held %q, after %d downloads", scripts, app.downloads())
	}
	if len(during) != 2 {
		t.Errorf("during the run the folder held %q", during)
	}
	calls := f.env.Calls()
	if len(calls) != 1 || slices.ContainsFunc(calls[0].Args[0].(environment.Spec).Mounts, func(m string) bool { return strings.Contains(m, "library") }) {
		t.Errorf("check runs %+v, want one without library skills", calls)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the run's library skills are left: %v", err)
	}

	g := newFixture(t)
	app = &fakeApp{onNext: stepsOf(`{"kind":"done","session":"kept"}`)}
	if _, err := g.run(t, app); err != nil {
		t.Fatal(err)
	}
	if s := app.requests()[0].Workspace.LibrarySkills; s != nil {
		t.Errorf("workspace.library_skills %+v, want none", s)
	}
}

// zipFile is one file of a test bundle.
type zipFile struct {
	name string
	mode fs.FileMode
	data string
}

// bundled is library skill name with a bundle of files, and the zip's bytes.
func bundled(t *testing.T, name string, files ...zipFile) (cinderline.LibrarySkill, string) {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		h.SetMode(f.mode)
		fw, err := w.CreateHeader(h)
		if err == nil {
			_, err = io.WriteString(fw, f.data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b.Bytes())
	s := libSkill(name)
	s.Bundle = &cinderline.SkillBundle{SHA256: hex.EncodeToString(sum[:]), Size: int64(b.Len())}
	return s, b.String()
}

// states are the skill states as name=state.
func stateList(states []cinderline.SkillState) []string {
	var out []string
	for _, s := range states {
		out = append(out, s.Name+"="+s.State)
	}
	return out
}

// CLR-420: a skill with a bundle loads its files, with their modes, and
// then SKILL.md from the job's text; one whose bundle the app answers 404
// for fails, leaving no folder, and the others still load. The bundle is
// cached by its hash for every run of the machine: a second run downloads
// nothing, and a cached file with a flipped byte is downloaded again.
func TestWriteLibrarySkillsWithBundles(t *testing.T) {
	f := newFixture(t)
	var logs strings.Builder
	f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	tools, body := bundled(t, "tools", zipFile{"scripts/run.sh", 0o755, "#!/bin/sh\n"}, zipFile{"ref.md", 0o644, "Ref."})
	gone, _ := bundled(t, "gone", zipFile{"x.md", 0o644, "X"})
	app := &fakeApp{bundles: map[string]string{tools.Bundle.SHA256: body}}
	c := app.client(t)
	skills := []cinderline.LibrarySkill{libSkill("plain"), tools, gone}

	dir, names, states := f.p.writeLibrarySkills(context.Background(), c, "CSR-1", skills, nil)
	if got, want := stateList(states), []string{"plain=loaded", "tools=loaded", "gone=failed"}; !slices.Equal(got, want) {
		t.Fatalf("states %q, want %q", got, want)
	}
	if !slices.Equal(names, []string{"plain", "tools"}) {
		t.Errorf("names %q", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "gone")); !os.IsNotExist(err) {
		t.Errorf("the failed skill's folder: %v", err)
	}
	folder := filepath.Join(dir, "skills", "tools")
	for file, mode := range map[string]fs.FileMode{"scripts/run.sh": 0o755, "ref.md": 0o644, "SKILL.md": 0o644} {
		if fi, err := os.Stat(filepath.Join(folder, file)); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != mode) {
			t.Errorf("%s: %v, %v; want mode %v", file, fi, err, mode)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "SKILL.md")); string(b) != tools.Text {
		t.Errorf("SKILL.md %q", b)
	}
	if !strings.Contains(logs.String(), "library skill not loaded: its files could not be loaded") || strings.Contains(logs.String(), "SECRET") {
		t.Errorf("log:\n%s", logs.String())
	}
	if app.downloads() != 2 {
		t.Errorf("%d downloads, want 2", app.downloads())
	}

	// Another project's run with the same hash downloads nothing.
	g := newFixture(t)
	g.p.State = f.p.State
	g.p.Config.Key = "OTH"
	if _, _, states := g.p.writeLibrarySkills(context.Background(), c, "OTH-1", []cinderline.LibrarySkill{tools}, nil); stateList(states)[0] != "tools=loaded" || app.downloads() != 2 {
		t.Errorf("from the cache: %q after %d downloads", stateList(states), app.downloads())
	}

	// A cached file with a flipped byte is thrown away and downloaded again.
	cached := filepath.Join(bundleDir(f.p.State), tools.Bundle.SHA256+".zip")
	b, _ := os.ReadFile(cached)
	b[10] ^= 1
	if err := os.WriteFile(cached, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, states := f.p.writeLibrarySkills(context.Background(), c, "CSR-2", []cinderline.LibrarySkill{tools}, nil); stateList(states)[0] != "tools=loaded" || app.downloads() != 3 {
		t.Errorf("after a flipped byte: %q after %d downloads", stateList(states), app.downloads())
	}
	if b, _ := os.ReadFile(cached); string(b) != body {
		t.Error("the cached file was not replaced")
	}
}

// A download whose hash is not the job's, a body longer than its size and
// a bundle the extractor refuses (a symlink) each fail the skill, leave no
// folder and leave nothing in the cache; a bad hash or size fails it before
// any request or file.
func TestWriteLibrarySkillsRefusesBundles(t *testing.T) {
	f := newFixture(t)
	other, otherBody := bundled(t, "other", zipFile{"a.md", 0o644, "A"})
	wrong, _ := bundled(t, "wrong", zipFile{"a.md", 0o644, "B"})
	long := other
	long.Name, long.Bundle = "long", &cinderline.SkillBundle{SHA256: other.Bundle.SHA256, Size: other.Bundle.Size - 1}
	link, linkBody := bundled(t, "link", zipFile{"link", fs.ModeSymlink | 0o777, "/etc/passwd"})
	app := &fakeApp{bundles: map[string]string{wrong.Bundle.SHA256: otherBody, other.Bundle.SHA256: otherBody, link.Bundle.SHA256: linkBody}}
	c := app.client(t)

	_, names, states := f.p.writeLibrarySkills(context.Background(), c, "CSR-1", []cinderline.LibrarySkill{wrong, long, link}, nil)
	if got, want := stateList(states), []string{"wrong=failed", "long=failed", "link=failed"}; names != nil || !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
	if entries, _ := os.ReadDir(filepath.Join(libraryDir(f.p.State, cfg, "CSR-1"), "skills")); len(entries) != 0 {
		t.Errorf("folders left: %v", entries)
	}
	if entries, _ := os.ReadDir(bundleDir(f.p.State)); len(entries) != 1 || entries[0].Name() != link.Bundle.SHA256+".zip" {
		t.Errorf("cache holds %v, want only the symlink's bundle, which matched its hash", entries)
	}
	if app.downloads() != 3 {
		t.Errorf("%d downloads, want 3", app.downloads())
	}

	g := newFixture(t)
	bad := []cinderline.LibrarySkill{libSkill("path"), libSkill("upper"), libSkill("empty"), libSkill("huge")}
	bad[0].Bundle = &cinderline.SkillBundle{SHA256: "../../x", Size: 1}
	bad[1].Bundle = &cinderline.SkillBundle{SHA256: strings.ToUpper(other.Bundle.SHA256), Size: 1}
	bad[2].Bundle = &cinderline.SkillBundle{SHA256: other.Bundle.SHA256}
	bad[3].Bundle = &cinderline.SkillBundle{SHA256: other.Bundle.SHA256, Size: cinderline.MaxSkillBundleBytes + 1}
	if dir, _, states := g.p.writeLibrarySkills(context.Background(), c, "CSR-1", bad, nil); dir != "" || slices.ContainsFunc(states, func(s cinderline.SkillState) bool { return s.State != cinderline.SkillFailed }) {
		t.Errorf("bad bundles: %q %q", dir, stateList(states))
	}
	if entries, _ := os.ReadDir(g.p.State); len(entries) != 0 || app.downloads() != 3 {
		t.Errorf("bad bundles left %v after %d downloads", entries, app.downloads())
	}
}
