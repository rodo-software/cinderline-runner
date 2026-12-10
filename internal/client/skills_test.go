package client

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
)

// Two skill packages as the run hands them over: ponytail at its
// repository's root, with skills, a Gemini manifest and an OpenCode plugin,
// and impeccable at plugin/ in its repository, with skills only.
var (
	ponytail = SkillMount{Name: "ponytail", Volume: "vol-p", SkillContents: tools.SkillContents{
		Skills: []string{"ponytail", "ponytail-help"}, Extension: true, Plugins: []string{".opencode/plugins/index.js"},
	}}
	impeccable = SkillMount{Name: "impeccable", Volume: "vol-i", Path: "plugin", SkillContents: tools.SkillContents{
		Skills: []string{"impeccable"},
	}}
)

// skillSpec runs one resumed turn of client with skills and token and
// returns what it asked the Environment for.
func skillSpec(t *testing.T, client string, skills []SkillMount, token string) environment.Spec {
	t.Helper()
	return skillTurnSpec(t, client, Turn{Skills: skills, Token: token})
}

// skillTurnSpec runs one resumed turn of client as turn, with the fields
// skillSpec sets as well, and returns what it asked the Environment for.
func skillTurnSpec(t *testing.T, client string, turn Turn) environment.Spec {
	t.Helper()
	env := &environment.Fake{Runs: []environment.RunReply{{}}}
	c := &CLI{
		Name: client, Project: "CSR", Env: env, Credential: "key", MCPURL: "https://cs.example/mcp",
		Tools: tools.Mount{Args: []string{"-v", "tools:/opt/cinderline:ro"}},
		Exec:  func(context.Context, []string, ...string) (string, error) { return "", nil },
	}
	turn.Dir, turn.SessionID, turn.MaxTurns, turn.Model = "/runs/CSR-7", "s1", 5, "openrouter/m"
	_, _ = c.Run(context.Background(), turn)
	calls := env.Calls()
	if len(calls) != 1 {
		t.Fatalf("%s: %d turns", client, len(calls))
	}
	return calls[0].Args[0].(environment.Spec)
}

// Every client mounts each package's repository read-only at
// /skills/<name>, then loads it its own way (docs/skills/client-loading.md):
// Claude Code with one --plugin-dir per package, Codex with each package's
// skills/ in $CODEX_HOME/skills, Gemini CLI with a package that has a
// manifest as an extension and any other's skill folders in its skills
// folder, OpenCode with skills.paths and the plugin files in its inline
// config. Nothing else of the turn changes, with a token or without.
func TestSkillPackagesPerClient(t *testing.T) {
	repo := []string{
		"--mount", "type=volume,src=vol-p,dst=/skills/ponytail,readonly,volume-subpath=repo",
		"--mount", "type=volume,src=vol-i,dst=/skills/impeccable,readonly,volume-subpath=repo",
	}
	type want struct {
		mounts []string // after the /skills mounts
		args   []string // after the argv without packages
		config string   // OpenCode: the inline config's skills and plugin members
	}
	cases := map[string][2]want{ // one package (ponytail), two (and impeccable)
		"claude": {
			{args: []string{"--plugin-dir", "/skills/ponytail"}},
			{args: []string{"--plugin-dir", "/skills/ponytail", "--plugin-dir", "/skills/impeccable/plugin"}},
		},
		"codex": {
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/codex/skills",
				"--mount", "type=volume,src=vol-p,dst=/state/codex/skills/ponytail,readonly,volume-subpath=repo/skills",
			}},
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/codex/skills",
				"--mount", "type=volume,src=vol-p,dst=/state/codex/skills/ponytail,readonly,volume-subpath=repo/skills",
				"--mount", "type=volume,src=vol-i,dst=/state/codex/skills/impeccable,readonly,volume-subpath=repo/plugin/skills",
			}},
		},
		"gemini": {
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/gemini/.gemini/extensions",
				"--mount", "type=volume,src=vol-p,dst=/state/gemini/.gemini/extensions/ponytail,readonly,volume-subpath=repo",
			}},
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/gemini/.gemini/extensions",
				"--mount", "type=volume,src=vol-p,dst=/state/gemini/.gemini/extensions/ponytail,readonly,volume-subpath=repo",
				"--mount", "type=tmpfs,dst=/state/gemini/.agents/skills",
				"--mount", "type=volume,src=vol-i,dst=/state/gemini/.agents/skills/impeccable,readonly,volume-subpath=repo/plugin/skills/impeccable",
			}},
		},
		"opencode": {
			{config: `{"plugin":["/skills/ponytail/.opencode/plugins/index.js"],"skills":{"paths":["/skills/ponytail/skills"]}}`},
			{config: `{"plugin":["/skills/ponytail/.opencode/plugins/index.js"],"skills":{"paths":["/skills/ponytail/skills","/skills/impeccable/plugin/skills"]}}`},
		},
	}
	for _, client := range slices.Sorted(maps.Keys(cases)) {
		for _, token := range []string{"tok", ""} {
			none := skillSpec(t, client, nil, token)
			if slices.ContainsFunc(none.Mounts, func(m string) bool { return strings.Contains(m, "skill") }) ||
				slices.ContainsFunc(none.Cmd, func(a string) bool { return strings.Contains(a, "--plugin-dir") }) ||
				slices.ContainsFunc(none.Env, func(e string) bool { return strings.Contains(e, `"skills"`) || strings.Contains(e, `"plugin"`) }) {
				t.Errorf("%s, token %q: a turn without packages loads some: %q %q %q", client, token, none.Mounts, none.Cmd, none.Env)
			}
			for n, w := range cases[client] {
				skills := []SkillMount{ponytail, impeccable}[:n+1]
				s := skillSpec(t, client, skills, token)
				name := client + ", " + strings.Repeat("+package", n+1) + ", token " + token
				if got, want := s.Mounts, slices.Concat(none.Mounts, repo[:2*(n+1)], w.mounts); !slices.Equal(got, want) {
					t.Errorf("%s: mounts\n%q\nwant\n%q", name, got, want)
				}
				if got, want := s.Cmd, slices.Concat(none.Cmd, w.args); !slices.Equal(got, want) {
					t.Errorf("%s: argv\n%q\nwant\n%q", name, got, want)
				}
				if client != "opencode" {
					if !slices.Equal(s.Env, none.Env) {
						t.Errorf("%s: env\n%q\nwant\n%q", name, s.Env, none.Env)
					}
					continue
				}
				// OpenCode: only the inline config changes, by its skills and plugin members.
				i := slices.IndexFunc(s.Env, func(e string) bool { return strings.HasPrefix(e, "OPENCODE_CONFIG_CONTENT=") })
				if i < 0 || !slices.Equal(slices.Delete(slices.Clone(s.Env), i, i+1), slices.Delete(slices.Clone(none.Env), i, i+1)) {
					t.Fatalf("%s: env\n%q\nwant only the config to differ from\n%q", name, s.Env, none.Env)
				}
				var got, base map[string]any
				_ = json.Unmarshal([]byte(strings.TrimPrefix(s.Env[i], "OPENCODE_CONFIG_CONTENT=")), &got)
				_ = json.Unmarshal([]byte(strings.TrimPrefix(none.Env[i], "OPENCODE_CONFIG_CONTENT=")), &base)
				var members map[string]any
				_ = json.Unmarshal([]byte(w.config), &members)
				for k, v := range members {
					base[k] = v
				}
				if !reflect.DeepEqual(got, base) {
					t.Errorf("%s: config\n%v\nwant\n%v", name, got, base)
				}
			}
		}
	}
}

// Gemini CLI does not namespace plain skills: a later package's skill folder
// of a name an earlier package's took is left out, rather than mounted twice
// at one place, which docker refuses. A package without skills, manifest or
// plugin is only mounted at /skills for every client but Claude Code.
func TestSkillPackagesGeminiClashAndEmptyPackage(t *testing.T) {
	a := SkillMount{Name: "a", Volume: "vol-a", SkillContents: tools.SkillContents{Skills: []string{"review", "lint"}}}
	b := SkillMount{Name: "b", Volume: "vol-b", SkillContents: tools.SkillContents{Skills: []string{"review", "docs"}}}
	got := geminiSkillMounts(Turn{Skills: []SkillMount{a, b}})
	want := []string{
		"--mount", "type=tmpfs,dst=/state/gemini/.agents/skills",
		"--mount", "type=volume,src=vol-a,dst=/state/gemini/.agents/skills/review,readonly,volume-subpath=repo/skills/review",
		"--mount", "type=volume,src=vol-a,dst=/state/gemini/.agents/skills/lint,readonly,volume-subpath=repo/skills/lint",
		"--mount", "type=volume,src=vol-b,dst=/state/gemini/.agents/skills/docs,readonly,volume-subpath=repo/skills/docs",
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts\n%q\nwant\n%q", got, want)
	}

	empty := []SkillMount{{Name: "hooks-only", Volume: "vol-h"}}
	if m := codexSkillMounts(Turn{Skills: empty}); m != nil {
		t.Errorf("codex mounts %q", m)
	}
	if m := geminiSkillMounts(Turn{Skills: empty}); m != nil {
		t.Errorf("gemini mounts %q", m)
	}
	if cfg := opencodeConfig(Turn{Skills: empty}, "u", nil); strings.Contains(cfg, `"skills"`) || strings.Contains(cfg, `"plugin"`) {
		t.Errorf("opencode config %s", cfg)
	}
}

// CLR-347: every client mounts the run's library skills read-only at
// /library_skills and loads them as plain skills beside the packages, in a
// place no package's name can take: Claude Code as the plugin
// library_skills, Codex at $CODEX_HOME/skills/library_skills, Gemini CLI
// one folder per skill, OpenCode by skills.paths, first. A library skill
// named as a package (impeccable) loads with it; in Gemini CLI, where
// skills are not namespaced, a package's skill of the name wins.
func TestLibrarySkillsPerClient(t *testing.T) {
	lib := Turn{Library: "/state/library-skills/p/CSR-7", LibrarySkills: []string{"impeccable", "review"}}
	type want struct {
		mounts []string // after the /library_skills mount
		args   []string // after the argv without skills
		paths  []string // OpenCode: skills.paths
	}
	cases := map[string][2]want{ // library skills alone, and with both packages
		"claude": {
			{args: []string{"--plugin-dir", "/library_skills"}},
			{args: []string{"--plugin-dir", "/skills/ponytail", "--plugin-dir", "/skills/impeccable/plugin", "--plugin-dir", "/library_skills"}},
		},
		"codex": {
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/codex/skills",
				"-v", "/state/library-skills/p/CSR-7/skills:/state/codex/skills/library_skills:ro",
			}},
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/codex/skills",
				"--mount", "type=volume,src=vol-p,dst=/state/codex/skills/ponytail,readonly,volume-subpath=repo/skills",
				"--mount", "type=volume,src=vol-i,dst=/state/codex/skills/impeccable,readonly,volume-subpath=repo/plugin/skills",
				"-v", "/state/library-skills/p/CSR-7/skills:/state/codex/skills/library_skills:ro",
			}},
		},
		"gemini": {
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/gemini/.agents/skills",
				"-v", "/state/library-skills/p/CSR-7/skills/impeccable:/state/gemini/.agents/skills/impeccable:ro",
				"-v", "/state/library-skills/p/CSR-7/skills/review:/state/gemini/.agents/skills/review:ro",
			}},
			{mounts: []string{
				"--mount", "type=tmpfs,dst=/state/gemini/.gemini/extensions",
				"--mount", "type=volume,src=vol-p,dst=/state/gemini/.gemini/extensions/ponytail,readonly,volume-subpath=repo",
				"--mount", "type=tmpfs,dst=/state/gemini/.agents/skills",
				"--mount", "type=volume,src=vol-i,dst=/state/gemini/.agents/skills/impeccable,readonly,volume-subpath=repo/plugin/skills/impeccable",
				"-v", "/state/library-skills/p/CSR-7/skills/review:/state/gemini/.agents/skills/review:ro",
			}},
		},
		"opencode": {
			{paths: []string{"/library_skills/skills"}},
			{paths: []string{"/library_skills/skills", "/skills/ponytail/skills", "/skills/impeccable/plugin/skills"}},
		},
	}
	libMount := []string{"-v", lib.Library + ":/library_skills:ro"}
	for _, client := range slices.Sorted(maps.Keys(cases)) {
		bare := skillTurnSpec(t, client, Turn{Token: "tok"})
		for n, w := range cases[client] {
			turn := lib
			turn.Skills, turn.Token = []SkillMount{ponytail, impeccable}[:2*n], "tok"
			s := skillTurnSpec(t, client, turn)
			var pkgMounts []string
			for _, p := range turn.Skills {
				pkgMounts = append(pkgMounts, p.mount("repo", "/skills/"+p.Name)...)
			}
			if got, want := s.Mounts, slices.Concat(bare.Mounts, pkgMounts, libMount, w.mounts); !slices.Equal(got, want) {
				t.Errorf("%s, %d packages: mounts\n%q\nwant\n%q", client, 2*n, got, want)
			}
			if got, want := s.Cmd, slices.Concat(bare.Cmd, w.args); !slices.Equal(got, want) {
				t.Errorf("%s, %d packages: argv\n%q\nwant\n%q", client, 2*n, got, want)
			}
			if client != "opencode" {
				continue
			}
			i := slices.IndexFunc(s.Env, func(e string) bool { return strings.HasPrefix(e, "OPENCODE_CONFIG_CONTENT=") })
			var cfg struct {
				Skills struct{ Paths []string } `json:"skills"`
			}
			if i < 0 || json.Unmarshal([]byte(strings.TrimPrefix(s.Env[i], "OPENCODE_CONFIG_CONTENT=")), &cfg) != nil || !slices.Equal(cfg.Skills.Paths, w.paths) {
				t.Errorf("opencode, %d packages: skills.paths %q, want %q", 2*n, cfg.Skills.Paths, w.paths)
			}
		}
	}
}

// CLR-420: a library skill's bundle puts files beside its SKILL.md, so every
// client mounts the skill's folder, not its SKILL.md alone, and a file in
// it shows where the client loads the skill from.
func TestLibrarySkillFilesPerClient(t *testing.T) {
	turn := Turn{Library: "/state/library-skills/p/CSR-7", LibrarySkills: []string{"review"}, Token: "tok"}
	file := turn.Library + "/skills/review/scripts/run.py"
	want := map[string]string{
		"claude":   "/library_skills/skills/review/scripts/run.py",
		"codex":    codexSkills + "/library_skills/review/scripts/run.py",
		"gemini":   geminiSkills + "/review/scripts/run.py",
		"opencode": "/library_skills/skills/review/scripts/run.py",
		"vibe":     "/library_skills/skills/review/scripts/run.py",
		"agy":      agySkills + "/review/scripts/run.py",
	}
	if len(want) != len(kinds) {
		t.Fatalf("%d clients checked, %d exist", len(want), len(kinds))
	}
	for client, at := range want {
		var seen []string // where the container sees file, through a read-only bind of a folder above it
		m := skillTurnSpec(t, client, turn).Mounts
		for i := 0; i+1 < len(m); i++ {
			src, rest, _ := strings.Cut(m[i+1], ":")
			dst, ok := strings.CutSuffix(rest, ":ro")
			if m[i] == "-v" && ok && strings.HasPrefix(file, src+"/") {
				seen = append(seen, dst+strings.TrimPrefix(file, src))
			}
		}
		if !slices.Contains(seen, at) {
			t.Errorf("%s: the skill's file is seen at %q, want %s", client, seen, at)
		}
	}
}
