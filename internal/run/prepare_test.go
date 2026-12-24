package run

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Every workspace note goes with its code and values (CL-521), its text
// unchanged as their fallback.
func TestEveryWorkspaceNoteHasItsCode(t *testing.T) {
	linked := config.Project{URL: cfg.URL, Workspace: cfg.Workspace, Key: "CL", Repository: "https://git.example/cl/app"}
	tests := []struct {
		code   string
		setup  func(f *fixture, pr *cinderline.Project)
		values map[string]any
		text   string
	}{
		{"extra_repository_not_fetched", func(f *fixture, _ *cinderline.Project) {
			f.p.Config.ExtraRepositories = []config.ExtraRepository{{URL: "https://git.example/o/docs"}} // no token
		}, map[string]any{"url": "https://git.example/o/docs"},
			"Extra repository https://git.example/o/docs not fetched; the run goes on without it"},
		{"linked_project_not_added", func(_ *fixture, pr *cinderline.Project) {
			pr.LinkedProjects = []cinderline.LinkedProject{{Key: "CL"}}
		}, map[string]any{"project": "CL", "command": name.Name},
			"Linked project CL is not added on this runner, so the run goes on without its code; `" + name.Name + " add` it to give runs its code"},
		{"linked_repository_same_name", func(f *fixture, pr *cinderline.Project) {
			l := linked
			l.ExtraRepositories = []config.ExtraRepository{{URL: "https://git.example/other/app"}}
			f.p.Others, pr.LinkedProjects = []config.Project{l}, []cinderline.LinkedProject{{Key: "CL"}}
		}, map[string]any{"url": "https://git.example/other/app", "project": "CL"},
			"Repository https://git.example/other/app of linked project CL not fetched: another of its repositories has the same name"},
		{"linked_repository_not_fetched", func(f *fixture, pr *cinderline.Project) {
			f.p.Others, pr.LinkedProjects = []config.Project{linked}, []cinderline.LinkedProject{{Key: "CL"}} // no token
		}, map[string]any{"url": "https://git.example/cl/app", "project": "CL"},
			"Repository https://git.example/cl/app of linked project CL not fetched; the run goes on without it"},
		{"session_pruned_unused", func(f *fixture, _ *cinderline.Project) {
			f.p.saveNote("CSR-1", Note{Pruned: prunedAge})
		}, map[string]any{"ref": "CSR-1"},
			"The agent's earlier session on CSR-1 was deleted because " + prunedAge + ", so this run starts a fresh session"},
		{"session_pruned_disk", func(f *fixture, _ *cinderline.Project) {
			f.p.saveNote("CSR-1", Note{Pruned: prunedDisk})
		}, map[string]any{"ref": "CSR-1"},
			"The agent's earlier session on CSR-1 was deleted because " + prunedDisk + ", so this run starts a fresh session"},
		{"session_not_continued", func(f *fixture, _ *cinderline.Project) {
			f.p.saveNote("CSR-1", Note{Dir: t.TempDir(), Session: "old", Client: "claude", Origin: "kept"})
			f.ws.FastForwards = []error{errors.New("diverged")}
		}, map[string]any{"ref": "CSR-1", "branch": name.Name + "/CSR-1"},
			"The agent's earlier session on CSR-1 could not be continued: its clone could not be brought up to date with the remote branch " + name.Name + "/CSR-1; this run starts a fresh session"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			f := newFixture(t)
			f.p.fetchExtras = func(context.Context, string, string, []workspace.Extra) map[string]error { return nil }
			pr := proj
			tt.setup(f, &pr)
			app := &fakeApp{onNext: stepsOf()}
			if _, err := f.p.run(context.Background(), app.client(t), pr, soloJob(), 0); err != nil {
				t.Fatal(err)
			}
			ws := app.requests()[0].Workspace
			if len(ws.NoteCodes) != len(ws.Notes) {
				t.Fatalf("notes %q, codes %+v: not one code per note", ws.Notes, ws.NoteCodes)
			}
			i := slices.IndexFunc(ws.NoteCodes, func(c *cinderline.NoteCode) bool { return c != nil && c.Code == tt.code })
			if i < 0 || ws.Notes[i] != tt.text || !maps.Equal(ws.NoteCodes[i].Values, tt.values) {
				t.Errorf("notes %q, codes %+v; want %s with %v and the text %q", ws.Notes, ws.NoteCodes, tt.code, tt.values, tt.text)
			}
		})
	}
}

// CLR-478: a linked project without a repository gives its extra
// repositories only, each with its own token, and no note.
func TestLinkedProjectWithoutRepository(t *testing.T) {
	f := newFixture(t)
	docs := "https://git.example/cl/docs"
	l := config.Project{URL: cfg.URL, Workspace: cfg.Workspace, Key: "CL", NoRepository: true, ExtraRepositories: []config.ExtraRepository{{URL: docs}}}
	if _, err := f.p.Secrets.Set(l, secrets.ExtraGitToken(docs), "docs-token"); err != nil {
		t.Fatal(err)
	}
	f.p.Others = []config.Project{l}
	var fetched []workspace.Extra
	f.p.fetchExtras = func(_ context.Context, _, _ string, repos []workspace.Extra) map[string]error {
		fetched = repos
		return nil
	}
	links, notes := f.p.linkedProjects(context.Background(), "CSR-1", []cinderline.LinkedProject{{Key: "CL", BaseBranch: "main"}})
	if len(notes) != 0 || len(links) != 1 || !slices.Equal(links[0].Paths, []string{"CL/docs"}) ||
		!slices.Equal(fetched, []workspace.Extra{{Name: "CL/docs", URL: docs, Token: "docs-token"}}) {
		t.Errorf("links %+v, notes %+v, fetched %+v", links, notes, fetched)
	}
}
