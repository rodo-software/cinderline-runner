package run

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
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
	} {
		if checkLibrarySkill(s) == nil {
			t.Errorf("%.80q passed the check", s.Name)
		}
	}
	for _, s := range []cinderline.LibrarySkill{
		{Name: "review"}, {Name: "a-b-2"}, {Name: strings.Repeat("a", 64)},
		{Name: "max", Text: strings.Repeat("é", maxLibrarySkillText)},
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
	big := libSkill("big")
	big.Text = strings.Repeat("a", maxLibrarySkillText+1)
	skills := []cinderline.LibrarySkill{libSkill("review"), libSkill("Bad"), big, libSkill("review")}
	for i := range 6 {
		skills = append(skills, libSkill("s"+string(rune('a'+i))))
	}
	skills = append(skills, libSkill("eleventh"))
	packages := []client.SkillMount{{Name: "p", SkillContents: tools.SkillContents{Skills: []string{"sa"}}}}

	dir, names, states := f.p.writeLibrarySkills("CSR-1", skills, packages)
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
	if dir, names, states := f.p.writeLibrarySkills("CSR-2", nil, nil); dir != "" || names != nil || states != nil {
		t.Errorf("none: %q %q %v", dir, names, states)
	}
}

// A run on a strict runner loads its library skills, while a package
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
	var during []string // the files the run's folder held while it ran
	steps := stepsOf(runNew, `{"kind":"run","issue":{"ref":"CSR-1.2","title":"Part"},"agent":"Coder","session":"new","token":null,"prompt":"Part."}`,
		`{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`, `{"kind":"done","session":"kept"}`)
	app := &fakeApp{onNext: func(n int, ref string, r cinderline.NextRequest) reply {
		if n == 1 {
			during, _ = filepath.Glob(filepath.Join(dir, "skills", "*", "SKILL.md"))
		}
		return steps(n, ref, r)
	}}
	jb := soloJob()
	jb.Skills = []cinderline.Skill{pkg("impeccable", "https://github.com/o/impeccable", "")}
	jb.LibrarySkills = []cinderline.LibrarySkill{libSkill("impeccable"), libSkill("review")}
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
