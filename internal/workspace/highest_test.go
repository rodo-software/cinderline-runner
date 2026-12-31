package workspace

import (
	"context"
	"testing"
)

// CLR-619: the highest number of the project's keys counts, in the forge's
// branches and at the start of the base's commit titles, and nothing that
// only looks like one.
func TestDockerHighestTicket(t *testing.T) {
	for _, tt := range []struct {
		name     string
		branches []string // besides main
		titles   []string // of the base's commits, oldest first
		want     int64
	}{
		{"a branch is highest", []string{"cinderline/CL-9", "cinderline/CL-31"}, []string{"CL-30: a"}, 31},
		{"a title is highest", []string{"cinderline/CL-9"}, []string{"CL-112: a (#4)", "CL-30: b"}, 112},
		{"an earlier key in a branch", []string{"cinderline/OLD-40"}, []string{"CL-7: a"}, 40},
		{"an earlier key in a title", []string{"cinderline/CL-7"}, []string{"OLD-41 a"}, 41},
		{"a sub-ticket is its parent", []string{"cinderline/CL-12.99"}, []string{"CL-13.77: a"}, 13},
		{"a title of only the ref", nil, []string{"CL-5"}, 5},
		{"none", []string{"feature"}, []string{"Start"}, 0},
		{"lookalikes", []string{"cinderline/CL-12abc", "cinderline/XCL-13", "cinderline/CL-14-x", "cinderline/rescue/CL-15-abc1234", "CL-16", "other/CL-17", "cinderline/NEW-18"},
			[]string{"CL-20abc", "XCL-21: a", "Fix CL-22", "cl-23: a", "CL-24_a", "CL-25é", "CL 26", "cinderline/CL-27", "CL-: a", "NEW-28: a", "a\n\nCL-29: in the body"}, 0},
		{"digits that do not fit", []string{"cinderline/CL-3"}, []string{"CL-9223372036854775808: a", "CL-99999999999999999999999: b"}, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newGitWorld(t)
			for _, b := range tt.branches {
				repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/"+b)
			}
			for _, m := range tt.titles {
				repoGit(t, w.other, "commit", "--quiet", "--allow-empty", "-m", m)
			}
			repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/main")
			if got, err := w.d.HighestTicket(context.Background(), "main", []string{"CL", "OLD"}); err != nil || got != tt.want {
				t.Errorf("HighestTicket = %d, %v; want %d", got, err, tt.want)
			}
		})
	}
}

// Only the base's titles and the forge's branches as they are now count; a
// repository without branches has no number, and one without its base is an
// error, as its titles are not known.
func TestDockerHighestTicketReadsTheForge(t *testing.T) {
	ctx, keys := context.Background(), []string{"CSR"}
	w := newGitWorld(t)
	repoGit(t, w.other, "commit", "--quiet", "--allow-empty", "-m", "CSR-50: not on the base")
	repoGit(t, w.other, "push", "--quiet", "origin", "HEAD:refs/heads/side", "HEAD:refs/heads/cinderline/CSR-8", "HEAD:refs/heads/cinderline/CSR-9")
	if got, err := w.d.HighestTicket(ctx, "main", keys); err != nil || got != 9 {
		t.Errorf("HighestTicket = %d, %v; want 9", got, err)
	}
	repoGit(t, w.other, "push", "--quiet", "origin", ":cinderline/CSR-9")
	if got, err := w.d.HighestTicket(ctx, "main", keys); err != nil || got != 8 {
		t.Errorf("HighestTicket after a branch went = %d, %v; want 8", got, err)
	}
	if got, err := w.d.HighestTicket(ctx, "gone", keys); err == nil {
		t.Errorf("HighestTicket without the base = %d, want an error", got)
	}
	d, _, _ := emptyForge(t)
	if got, err := d.HighestTicket(ctx, "main", keys); err != nil || got != 0 {
		t.Errorf("HighestTicket of an empty repository = %d, %v; want 0", got, err)
	}
}
