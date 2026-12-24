package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// writeNote writes a note as of when, which saveNote does not allow.
func writeNote(t *testing.T, p *Project, ref string, n Note, when time.Time) {
	t.Helper()
	p.saveNote(ref, n)
	n.Time = when
	b, _ := json.Marshal(n)
	if err := os.WriteFile(p.noteFile(ref), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// drop deletes now, expire applies the age limit and then the disk limit,
// oldest first, and deletes a clone without a note at once, keep leaves it;
// a clone's work is committed and pushed before it is deleted, one that
// could not be pushed is never deleted, and a ref the runner did not ask
// about is never touched.
func TestTidy(t *testing.T) {
	f := newFixture(t)
	p := f.p
	p.KeepFor, p.MinFree = time.Hour, 100
	var forgotten []string
	p.deleteSession = func(_ context.Context, ref, _ string) error { forgotten = append(forgotten, ref); return nil }
	writeNote(t, p, "CSR-9", Note{Dir: "/runs/CSR-9", Session: "s9", Client: "claude", Origin: "kept"}, time.Now().Add(-2*time.Hour))
	writeNote(t, p, "CSR-10", Note{Dir: "/runs/CSR-10", Session: "s10", Client: "claude", Origin: "kept"}, time.Now())
	writeNote(t, p, "CSR-11", Note{Dir: "/runs/CSR-11", Session: "s11", Client: "claude", Origin: "paused"}, time.Now())
	writeNote(t, p, "CSR-13", Note{Dir: "/runs/CSR-13", Session: "s13", Client: "claude", Origin: "kept"}, time.Now().Add(-48*time.Hour))
	stranded12 := workspace.Clone{Dir: "/runs/CSR-12", Branch: "cinderline/CSR-12"}
	f.ws.Clones = []string{"/runs/CSR-12", "/runs/CSR-14", "/runs/CSR-15"} // no notes
	f.ws.Strandeds = []workspace.StrandedReply{
		{Clones: []workspace.Clone{stranded12}}, {Clones: []workspace.Clone{stranded12}}, {Clones: []workspace.Clone{stranded12}},
		{Clones: []workspace.Clone{stranded12, {Dir: "/runs/CSR-15", Branch: "cinderline/CSR-15"}}},
	}
	f.ws.Pushes = []error{errors.New("offline"), errors.New("offline"), nil}
	f.ws.Removes = fill(5, error(nil))
	f.ws.Frees = []workspace.FreeReply{{Bytes: 50}, {Bytes: 200}}
	f.fg.MergeStates = []forge.MergeStateReply{{}} // the stranded clone's branch has no pull request

	asked, stranded, ok := p.held(context.Background())
	if !ok || !slices.Equal(asked, []string{"CSR-12", "CSR-14", "CSR-15", "CSR-13", "CSR-9", "CSR-10", "CSR-11"}) {
		t.Fatalf("held = %v, %v", asked, ok)
	}
	asked = slices.DeleteFunc(asked, func(r string) bool { return r == "CSR-13" })
	p.tidy(context.Background(), proj, asked, []cinderline.HeldItem{
		{Ref: "CSR-9", Session: "expire"}, {Ref: "CSR-10", Session: "expire"}, {Ref: "CSR-11", Session: "drop"},
		{Ref: "CSR-12", Session: "drop"}, {Ref: "CSR-13", Session: "drop"}, {Ref: "../x", Session: "drop"},
		{Ref: "CSR-14", Session: "expire"}, {Ref: "CSR-15", Session: "drop"},
	}, stranded)

	var removed []string
	for _, c := range f.ws.Calls() {
		if c.Method == "Remove" {
			removed = append(removed, c.Args[0].(string))
		}
	}
	if !slices.Equal(removed, []string{"/runs/CSR-9", "/runs/CSR-11", "/runs/CSR-14", "/runs/CSR-15", "/runs/CSR-10"}) {
		t.Errorf("removed %v", removed)
	}
	// Also the clones without a note: their issue may have client state of its own (CLR-516).
	if !slices.Equal(forgotten, []string{"CSR-9", "CSR-11", "CSR-14", "CSR-15", "CSR-10"}) {
		t.Errorf("sessions deleted %v", forgotten)
	}
	var pushed []string
	for _, c := range f.ws.Calls() {
		if c.Method == "Push" {
			pushed = append(pushed, c.Args[0].(string))
		}
	}
	if !slices.Equal(pushed, []string{"/runs/CSR-12", "/runs/CSR-12", "/runs/CSR-15"}) {
		t.Errorf("pushed %v; want the stranded clone twice and the work left in CSR-15", pushed)
	}
	if n, _ := p.readNote("CSR-9"); n.Pruned != prunedAge {
		t.Errorf("CSR-9 note = %+v; want why it was pruned", n)
	}
	if n, _ := p.readNote("CSR-10"); n.Pruned != prunedDisk {
		t.Errorf("CSR-10 note = %+v; want why it was pruned", n)
	}
	if _, ok := p.readNote("CSR-11"); ok {
		t.Error("the dropped issue kept its note")
	}
	if n, ok := p.readNote("CSR-13"); !ok || n.Session != "s13" {
		t.Error("an issue the runner did not ask about was touched")
	}
}

// tidyRemoves is what a tidy removes of two kept sessions, CSR-10's the older.
func tidyRemoves(t *testing.T, keep time.Duration, free []workspace.FreeReply) []string {
	t.Helper()
	f := newFixture(t)
	p := f.p
	p.KeepFor, p.MinFree = keep, 100
	p.deleteSession = func(context.Context, string, string) error { return nil }
	writeNote(t, p, "CSR-9", Note{Dir: "/runs/CSR-9", Session: "s9", Client: "claude", Origin: "kept"}, time.Now().Add(-1*time.Hour))
	writeNote(t, p, "CSR-10", Note{Dir: "/runs/CSR-10", Session: "s10", Client: "claude", Origin: "kept"}, time.Now().Add(-2*time.Hour))
	f.ws.Removes = fill(5, error(nil))
	f.ws.Frees = free
	p.tidy(context.Background(), proj, []string{"CSR-9", "CSR-10"}, []cinderline.HeldItem{{Ref: "CSR-9", Session: "expire"}, {Ref: "CSR-10", Session: "expire"}}, nil)
	var got []string
	for _, c := range calls(f.ws, "Remove") {
		got = append(got, c.Args[0].(string))
	}
	return got
}

// With keep_sessions_for off, no session goes because of its age.
func TestTidyKeepOff(t *testing.T) {
	if got := tidyRemoves(t, 0, []workspace.FreeReply{{Bytes: 200}}); len(got) != 0 {
		t.Errorf("keep_sessions_for off removed %v", got)
	}
}

// On a full disk the oldest session goes first, whatever the answer's order.
func TestTidyDiskOldestFirst(t *testing.T) {
	if got := tidyRemoves(t, 0, []workspace.FreeReply{{Bytes: 50}, {Bytes: 200}}); !slices.Equal(got, []string{"/runs/CSR-10"}) {
		t.Errorf("removed %v", got)
	}
}

// An issue's compose volumes go with its clone (decision
// 2026-12-09-compose-volumes-per-issue). While they cannot be removed, the
// clone and the note stay for the next tidy, so no volume is left behind
// once recovery no longer removes them.
func TestTidyDropsComposeVolumes(t *testing.T) {
	f := newFixture(t)
	p := f.p
	p.deleteSession = func(context.Context, string, string) error { return nil }
	writeNote(t, p, "CSR-9", Note{Dir: "/runs/CSR-9", Session: "s9", Client: "claude", Origin: "kept"}, time.Now())
	writeNote(t, p, "CSR-10", Note{Dir: "/runs/CSR-10", Session: "s10", Client: "claude", Origin: "kept"}, time.Now())
	f.ws.Removes = fill(2, error(nil))
	f.env.Drops = []error{nil, errors.New("volume is in use")}

	p.tidy(context.Background(), proj, []string{"CSR-9", "CSR-10"}, []cinderline.HeldItem{{Ref: "CSR-9", Session: "drop"}, {Ref: "CSR-10", Session: "drop"}}, nil)

	if got := drops(f.env); !slices.Equal(got, []string{"CSR-9", "CSR-10"}) {
		t.Errorf("dropped %v", got)
	}
	if got := callsOn(f.ws, "/runs/CSR-10"); slices.Contains(got, "Remove") {
		t.Errorf("CSR-10's clone removed though its volumes stayed: %v", got)
	}
	if _, ok := p.readNote("CSR-10"); !ok {
		t.Error("CSR-10 lost its note though its volumes stayed")
	}
	if _, ok := p.readNote("CSR-9"); ok {
		t.Error("CSR-9 kept its note")
	}
}

// CLR-502: tidying saves a clone's side branches before it deletes the
// clone, and keeps the clone and its note when they cannot be saved.
func TestTidySavesSideBranches(t *testing.T) {
	for _, saveErr := range []error{nil, errors.New("disk full")} {
		f := newFixture(t)
		f.p.deleteSession = func(context.Context, string, string) error { return nil }
		f.ws.Clones = []string{"/runs/CSR-9"}
		f.ws.Removes = []error{nil}
		f.ws.Saves = []workspace.SaveReply{{Err: saveErr}}
		writeNote(t, f.p, "CSR-9", Note{Dir: "/runs/CSR-9", Session: "s9", Client: "claude", Origin: "kept"}, time.Now())
		f.p.tidy(context.Background(), proj, []string{"CSR-9"}, []cinderline.HeldItem{{Ref: "CSR-9", Session: "drop"}}, nil)
		want := []string{"SaveBranches", "Remove"}
		if saveErr != nil {
			want = want[:1]
		}
		var got []string
		for _, c := range calls(f.ws, "SaveBranches", "Remove") {
			got = append(got, c.Method)
		}
		if _, noted := f.p.readNote("CSR-9"); !slices.Equal(got, want) || noted != (saveErr != nil) {
			t.Errorf("save error %v: calls %v, want %v; note kept %v", saveErr, got, want, noted)
		}
	}
}

// One upkeep pass: a stranded clone is pushed and gets its pull request, a
// branch behind the base is updated and its merge asked for again, a
// conflict is recorded without a push, and every item's pull request state
// is a fact, with its page when the forge names it (CLR-421).
func TestUpkeep(t *testing.T) {
	f := newFixture(t)
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-7", Branch: "cinderline/CSR-7"}}}}
	f.ws.Behinds = []workspace.BehindReply{{Branches: []string{"cinderline/CSR-7", "cinderline/CSR-9"}}}
	f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-7"}, {Dir: "/runs/CSR-9"}}
	f.ws.Ancestors = fill(4, workspace.IsAncestorReply{})
	f.ws.MergeBases = []workspace.MergeBaseReply{{}, {Conflicts: []string{"x.go"}}}
	f.ws.Logs = []workspace.LogReply{{}}
	f.fg.MergeStates = []forge.MergeStateReply{{State: ""}, {State: forge.MergeMerged, URL: "u8"}, {State: forge.MergePending}}
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u7"}}}
	f.fg.Finds = []forge.FindReply{{PullRequest: forge.PullRequest{URL: "u7"}, Found: true}}
	f.fg.Merges = []error{nil}

	facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{
		{Ref: "CSR-7", Title: "Seven", Merge: true}, {Ref: "CSR-8", Title: "Eight"}, {Ref: "CSR-9", Title: "Nine", Merge: true}, {Ref: "../x"},
	})
	want := []cinderline.ReviewFact{
		{Ref: "CSR-7", PullRequest: "open", Conflicts: []string{}, PullRequestURL: "u7"},
		{Ref: "CSR-8", PullRequest: "merged", Conflicts: []string{}, PullRequestURL: "u8"},
		{Ref: "CSR-9", PullRequest: "open", Conflicts: []string{"x.go"}, ReasonCode: "base_conflicts"},
	}
	if len(facts) != len(want) {
		t.Fatalf("facts = %+v", facts)
	}
	for i := range want {
		if facts[i].Ref != want[i].Ref || facts[i].PullRequest != want[i].PullRequest || !slices.Equal(facts[i].Conflicts, want[i].Conflicts) || facts[i].ReasonCode != want[i].ReasonCode || facts[i].PullRequestURL != want[i].PullRequestURL {
			t.Errorf("fact %d = %+v, want %+v", i, facts[i], want[i])
		}
	}
	var forgeCalls []string
	for _, c := range f.fg.Calls() {
		forgeCalls = append(forgeCalls, c.Method)
		if c.Method == "OpenPullRequest" {
			in := c.Args[0].(forge.PullRequestInput)
			if in.Title != "CSR-7: Seven" || in.Body != "Resolves CSR-7 in Cinderline." || in.Base != "main" {
				t.Errorf("pull request = %+v", in)
			}
		}
		// Decision 2026-12-04-github-merge-right-after-push: right after its push, never now.
		if c.Method == "RequestMerge" && c.Args[1].(bool) {
			t.Error("the upkeep asked for the merge now")
		}
	}
	if !slices.Equal(forgeCalls, []string{"MergeState", "OpenPullRequest", "FindPullRequest", "RequestMerge", "MergeState", "MergeState"}) {
		t.Errorf("forge calls %v", forgeCalls)
	}
	var pushes []string
	for _, c := range f.ws.Calls() {
		if c.Method == "Push" {
			pushes = append(pushes, c.Args[0].(string))
		}
	}
	if !slices.Equal(pushes, []string{"/runs/CSR-7", "/runs/CSR-7"}) {
		t.Errorf("pushes %v; want the stranded clone and its update, not the conflict", pushes)
	}
}

// CLR-462: a branch on the forge without a pull request gets one even when
// no clone is stranded: tidying pushes stranded clones before the upkeep
// pass runs and opens no pull request, so the pass sees no stranded clone.
func TestUpkeepOpensThePullRequestOfABranchOnTheForge(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{}}
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: "abc123"}}
	f.fg.MergeStates = []forge.MergeStateReply{{}}
	f.fg.PullRequests = []forge.PullRequestReply{{PullRequest: forge.PullRequest{URL: "u7"}}}
	facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}})
	if len(facts) != 1 || facts[0].PullRequest != "open" || facts[0].PullRequestURL != "u7" {
		t.Fatalf("facts = %+v; want open with u7", facts)
	}
	var opens []string
	for _, c := range f.fg.Calls() {
		if c.Method == "OpenPullRequest" {
			in := c.Args[0].(forge.PullRequestInput)
			opens = append(opens, in.Branch+" "+in.Base)
		}
	}
	if !slices.Equal(opens, []string{"cinderline/CSR-7 main"}) {
		t.Errorf("opens %v; want the branch's own pull request", opens)
	}
	if slices.Contains(methods(f.ws), "Push") {
		t.Error("pushed though no clone was stranded")
	}
}

// CLR-462: when OpenPullRequest fails once, the next pass tries again:
// the clone is no longer stranded, but the branch is on the forge.
func TestUpkeepTriesThePullRequestAgainAfterAFailure(t *testing.T) {
	f := newFixture(t)
	f.ws.Strandeds = []workspace.StrandedReply{
		{Clones: []workspace.Clone{{Dir: "/runs/CSR-7", Branch: "cinderline/CSR-7"}}},
		{},
	}
	f.ws.Behinds = fill(2, workspace.BehindReply{})
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: "abc123"}}
	f.fg.MergeStates = fill(2, forge.MergeStateReply{})
	f.fg.PullRequests = []forge.PullRequestReply{
		{Err: errors.New("502 bad gateway")},
		{PullRequest: forge.PullRequest{URL: "u7"}},
	}
	items := []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}}
	f.p.upkeep(context.Background(), proj, items) // pushed, the pull request not opened
	facts := f.p.upkeep(context.Background(), proj, items)
	if len(facts) != 1 || facts[0].PullRequest != "open" || facts[0].PullRequestURL != "u7" {
		t.Errorf("facts = %+v; want the second pass to have opened u7", facts)
	}
}

// CLR-462: a branch neither on the forge nor stranded stays alone: no pull
// request is opened for it.
func TestUpkeepLeavesABranchTheForgeLacksAlone(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = []workspace.BehindReply{{}}
	f.ws.ForgeHeads = []workspace.HeadReply{{}} // the forge has no such branch
	f.fg.MergeStates = []forge.MergeStateReply{{}}
	facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}})
	if len(facts) != 1 || facts[0].PullRequest != "none" {
		t.Fatalf("facts = %+v; want none", facts)
	}
	for _, c := range f.fg.Calls() {
		if c.Method == "OpenPullRequest" {
			t.Error("opened a pull request for a branch the forge does not have")
		}
	}
}

// CLR-204: an agent controls its clone's branch, so matching the branch
// alone does not establish that the stranded work belongs to this issue.
func TestUpkeepPushesOnlyTheIssuesOwnClone(t *testing.T) {
	branch := name.Name + "/CSR-7"
	foreign := workspace.Clone{Dir: workspace.RunsPath + "/CSR-8", Branch: branch}
	own := workspace.Clone{Dir: workspace.RunsPath + "/CSR-7", Branch: branch}
	for _, tc := range []struct {
		name   string
		clones []workspace.Clone
		want   []string
	}{
		{name: "foreign clone", clones: []workspace.Clone{foreign}},
		{name: "own clone", clones: []workspace.Clone{own}, want: []string{own.Dir}},
		{name: "foreign clone before own", clones: []workspace.Clone{foreign, own}, want: []string{own.Dir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Strandeds = []workspace.StrandedReply{{Clones: tc.clones}}
			f.ws.Behinds = []workspace.BehindReply{{}}
			f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending}}
			facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven", CIFilesAllowed: "abc1234"}})
			if len(facts) != 1 || facts[0].Ref != "CSR-7" || facts[0].PullRequest != "open" {
				t.Fatalf("facts = %+v; want CSR-7 with an open pull request", facts)
			}
			var pushes []string
			for _, c := range f.ws.Calls() {
				if c.Method == "Push" {
					pushes = append(pushes, c.Args[0].(string))
					// The Review entry's allowed commit (app decision 2026-11-29-ci-files-push-guard).
					if !slices.Equal(c.Args[1:], []any{branch, "main", "abc1234"}) {
						t.Errorf("push %v; want %s against main with the entry's allowed commit", c.Args, branch)
					}
				}
			}
			if !slices.Equal(pushes, tc.want) {
				t.Errorf("pushes %v; want %v", pushes, tc.want)
			}
		})
	}
}

// CLR-224: tidy pushes a stranded clone only to the branch of the issue whose
// folder it is, so one issue's work never lands on another's pull request.
func TestTidyPushesOnlyTheIssuesOwnClone(t *testing.T) {
	branch := name.Name + "/CSR-7"
	foreign := workspace.Clone{Dir: workspace.RunsPath + "/CSR-8", Branch: branch}
	own := workspace.Clone{Dir: workspace.RunsPath + "/CSR-7", Branch: branch}
	for _, tc := range []struct {
		name   string
		clones []workspace.Clone
		want   []string
	}{
		{name: "foreign clone", clones: []workspace.Clone{foreign}},
		{name: "own clone", clones: []workspace.Clone{own}, want: []string{own.Dir}},
		{name: "foreign clone before own", clones: []workspace.Clone{foreign, own}, want: []string{own.Dir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Pushes = []error{nil}
			f.fg.MergeStates = []forge.MergeStateReply{{}}
			f.p.tidy(context.Background(), proj, nil, nil, tc.clones)
			var pushes []string
			for _, c := range f.ws.Calls() {
				if c.Method == "Push" {
					pushes = append(pushes, c.Args[0].(string))
					// No job, so no allowed commit (app decision 2026-11-29-ci-files-push-guard).
					if !slices.Equal(c.Args[1:], []any{branch, "main", ""}) {
						t.Errorf("push %v; want %s against main, nothing allowed", c.Args, branch)
					}
				}
			}
			if !slices.Equal(pushes, tc.want) {
				t.Errorf("pushes %v; want %v", pushes, tc.want)
			}
		})
	}
}

// A stranded clone is pushed only against a known base: when the forge
// cannot name it, the push gets none, which Workspace.Push refuses, and
// the forge is asked only when there is a stranded clone or one to remove.
func TestTidyWithoutABase(t *testing.T) {
	noBase := proj
	noBase.BaseBranch = ""
	f := newFixture(t)
	f.fg.DefaultBranches = []forge.DefaultBranchReply{{Err: errors.New("offline")}}
	f.p.tidy(context.Background(), noBase, nil, nil, nil)
	if len(f.fg.DefaultBranches) != 1 {
		t.Error("the forge was asked for the base with no stranded clone")
	}
	f.ws.Pushes = []error{errors.New("no base")}
	f.fg.MergeStates = []forge.MergeStateReply{{}}
	f.p.tidy(context.Background(), noBase, nil, nil, []workspace.Clone{{Dir: workspace.RunsPath + "/CSR-7", Branch: name.Name + "/CSR-7"}})
	if got := f.ws.Calls(); got[len(got)-1].Method != "Push" || got[len(got)-1].Args[2] != "" {
		t.Errorf("workspace calls %v; want a push with no base last", got)
	}
}

// CLR-472: a base merge after a squash merge strands the clone even when
// the publish went back to the head from before it and the forge deleted
// the branch: no remote branch holds that head either. Tidying leaves such
// a clone alone when its pull request is merged or closed, as the review
// upkeep holds it and the archived 2026-11-07-publish-resilience point 3
// says, so a merged branch is never pushed again; one whose state cannot be
// read stays for the next tidy. A branch with an open pull request or none
// is pushed.
//
// CLR-491: the same pass then drops the closed issue's clone, which pushes
// what is still stranded in it, except work the base has when the forge has
// deleted the branch. When either cannot be told, the clone stays.
func TestTidyLeavesAMergedPullRequestsBranchAlone(t *testing.T) {
	own := workspace.Clone{Dir: workspace.RunsPath + "/CSR-7", Branch: name.Name + "/CSR-7"}
	for _, tc := range []struct {
		name   string
		state  forge.MergeStateReply
		inBase workspace.BoolReply
		head   workspace.HeadReply // the branch on the forge
		push   bool                // before the drop
		drop   bool                // the drop pushes
		kept   bool                // the drop leaves the clone
	}{
		{name: "merged", state: forge.MergeStateReply{State: forge.MergeMerged}, inBase: workspace.BoolReply{Yes: true}},
		{name: "merged, with new work", state: forge.MergeStateReply{State: forge.MergeMerged}, drop: true},
		{name: "merged, the base not compared", state: forge.MergeStateReply{State: forge.MergeMerged}, inBase: workspace.BoolReply{Err: errors.New("offline")}, kept: true},
		{name: "merged, the branch not read", state: forge.MergeStateReply{State: forge.MergeMerged}, inBase: workspace.BoolReply{Yes: true}, head: workspace.HeadReply{Err: errors.New("offline")}, kept: true},
		{name: "closed", state: forge.MergeStateReply{State: forge.MergeClosed}, inBase: workspace.BoolReply{Yes: true}},
		{name: "unreadable", state: forge.MergeStateReply{Err: errors.New("offline")}, inBase: workspace.BoolReply{Yes: true}},
		{name: "unreadable, the branch takes back what the forge's has", state: forge.MergeStateReply{Err: errors.New("offline")}, inBase: workspace.BoolReply{Yes: true}, head: workspace.HeadReply{Commit: "abc123"}, drop: true},
		{name: "open", state: forge.MergeStateReply{State: forge.MergePending}, push: true},
		{name: "without a pull request", push: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.fg.MergeStates = []forge.MergeStateReply{tc.state}
			f.ws.Clones = []string{own.Dir}
			f.ws.InBases = []workspace.BoolReply{tc.inBase}
			f.ws.ForgeHeads = []workspace.HeadReply{tc.head}
			f.ws.Removes = []error{nil}
			check := func(when string, want bool) {
				t.Helper()
				var got, wanted []string
				for _, c := range f.ws.Calls() {
					if c.Method == "Push" {
						got = append(got, c.Args[0].(string))
					}
				}
				if want {
					wanted = []string{own.Dir}
				}
				if !slices.Equal(got, wanted) {
					t.Errorf("pushes %v %s the drop; want %v", got, when, wanted)
				}
			}
			f.p.tidy(context.Background(), proj, nil, nil, []workspace.Clone{own})
			check("before", tc.push)
			if tc.push { // no longer stranded
				return
			}
			f.fg.MergeStates = []forge.MergeStateReply{tc.state}
			f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{own}}}
			f.p.tidy(context.Background(), proj, []string{"CSR-7"}, []cinderline.HeldItem{{Ref: "CSR-7", Session: "drop"}}, []workspace.Clone{own})
			check("after", tc.drop)
			if got := !slices.Contains(methods(f.ws), "Remove"); got != tc.kept {
				t.Errorf("the drop kept the clone %v; want %v", got, tc.kept)
			}
		})
	}
}

// verifyMerge holds only for a clean clone that contains the base and the
// branch's own head, without conflict markers.
func TestVerifyMerge(t *testing.T) {
	for _, tc := range []struct {
		clean, base, head, markers, want bool
	}{
		{true, true, true, false, true},
		{false, true, true, false, false},
		{true, false, true, false, false},
		{true, true, false, false, false},
		{true, true, true, true, false},
	} {
		ws := &workspace.Fake{
			Cleans:    []workspace.BoolReply{{Yes: tc.clean}},
			Ancestors: []workspace.IsAncestorReply{{Yes: tc.base}, {Yes: tc.head}},
			Markers:   []workspace.BoolReply{{Yes: tc.markers}},
		}
		if got, _ := verifyMerge(context.Background(), ws, "/runs/CSR-1", "main", "abc", []string{"a"}); got != tc.want {
			t.Errorf("%+v: verifyMerge = %v", tc, got)
		}
	}
}

// The upkeep's fresh clone never replaces a clone whose work could not be pushed.
func TestUpkeepKeepsUnpushedWork(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{"/runs/CSR-7"}
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: "/runs/CSR-7", Branch: "cinderline/CSR-7"}}}}
	f.ws.Pushes = []error{errors.New("denied")}
	if _, _, err := f.p.updateReviewBranch(context.Background(), cinderline.ReviewItem{Ref: "CSR-7", Title: "T"}, "cinderline/CSR-7", "main"); err == nil {
		t.Error("the branch was updated")
	}
	if slices.Contains(methods(f.ws), "Prepare") {
		t.Errorf("workspace calls %v; want no fresh clone", methods(f.ws))
	}
}

// CLR-201: a Review issue whose pull request failed CI carries the failed
// checks with their logs once no check of the head runs; the logs are read
// once per head, and again for a new head. While a check runs or after the
// pass pushed the branch, it is open, and with conflicts failed with their
// reason: never failed without checks or a reason (CLR-351).
func TestUpkeepSendsTheFailedChecks(t *testing.T) {
	f := newFixture(t)
	f.ws.Behinds = fill(4, workspace.BehindReply{})
	test := forge.Check{Name: "test", URL: "t"}
	f.fg.MergeStates = []forge.MergeStateReply{
		{State: forge.MergeFailed, Head: "h1", Running: true, Failed: []forge.Check{test}},
		{State: forge.MergeFailed, Head: "h1", Failed: []forge.Check{test}},
		{State: forge.MergeFailed, Head: "h1", Failed: []forge.Check{test}},
		{State: forge.MergeFailed, Head: "h2", Failed: []forge.Check{test}},
	}
	f.fg.CheckLogs = []forge.CheckLogReply{{Log: "FAIL 1"}, {Log: "FAIL 2"}}
	items := []cinderline.ReviewItem{{Ref: "CSR-7", Title: "Seven"}}
	var got []string
	for i := range 4 {
		facts := f.p.upkeep(context.Background(), proj, items)
		if want := map[bool]string{true: "open", false: "failed"}[i == 0]; len(facts) != 1 || facts[0].PullRequest != want {
			t.Fatalf("pass %d: facts = %+v; want %s", i, facts, want)
		}
		got = append(got, fmt.Sprintf("%+v", facts[0].Checks))
	}
	logged := func(log string) string {
		return fmt.Sprintf("%+v", []cinderline.FailedCheck{{Name: "test", URL: "t", Log: log}})
	}
	want := []string{"[]", logged("FAIL 1"), logged("FAIL 1"), logged("FAIL 2")}
	if !slices.Equal(got, want) {
		t.Errorf("checks by pass = %q\nwant %q", got, want)
	}

	// A branch the pass updates, or one that conflicts with the base.
	for _, tc := range []struct {
		name, want, reason string
		conflicts          []string
	}{{"updated", "open", "", nil}, {"conflicts", "failed", "base_conflicts", []string{"x.go"}}} {
		f := newFixture(t)
		f.ws.Behinds = []workspace.BehindReply{{Branches: []string{"cinderline/CSR-7"}}}
		f.ws.Prepares = []workspace.PrepareReply{{Dir: "/runs/CSR-7"}}
		f.ws.Ancestors = fill(2, workspace.IsAncestorReply{})
		f.ws.MergeBases = []workspace.MergeBaseReply{{Conflicts: tc.conflicts}}
		f.ws.Logs = []workspace.LogReply{{}}
		f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergeFailed, Head: "h1", Failed: []forge.Check{test}}}
		facts := f.p.upkeep(context.Background(), proj, items)
		if len(facts) != 1 || facts[0].PullRequest != tc.want || facts[0].Checks != nil || facts[0].ReasonCode != tc.reason {
			t.Errorf("%s: facts = %+v; want %s without checks, reason %q", tc.name, facts, tc.want, tc.reason)
		}
	}
}

// CLR-420: the tidy removes a cached skill bundle last used 31 days ago and
// a download left for two days, and keeps a bundle used today, a fresh
// download and any other file.
func TestTidyBundles(t *testing.T) {
	f := newFixture(t)
	dir := bundleDir(f.p.State)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ages := map[string]time.Duration{"old.zip": 31 * 24 * time.Hour, "new.zip": time.Hour, "old.x.tmp": 48 * time.Hour, "new.x.tmp": time.Hour, "other": 365 * 24 * time.Hour}
	for name, age := range ages {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("z"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, time.Now(), time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	f.p.tidyBundles()
	var left []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := []string{"new.x.tmp", "new.zip", "other"}; !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
	(&Project{State: t.TempDir(), Log: discard()}).tidyBundles() // no cache yet: nothing to do
}

// CLR-569: a closed issue's uncommitted work strands its clone only once it
// is committed, so the base is looked up then too, and the work is pushed.
func TestTidyLooksUpTheBaseForWorkLeftInAClone(t *testing.T) {
	noBase := proj
	noBase.BaseBranch = ""
	f := newFixture(t)
	f.fg.DefaultBranches = []forge.DefaultBranchReply{{Branch: "trunk"}}
	f.ws.Clones = []string{workspace.RunsPath + "/CSR-7"}
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{{Dir: workspace.RunsPath + "/CSR-7", Branch: name.Name + "/CSR-7"}}}}
	f.ws.Removes = []error{nil}
	f.p.tidy(context.Background(), noBase, []string{"CSR-7"}, []cinderline.HeldItem{{Ref: "CSR-7", Session: "drop"}}, nil)
	for _, c := range f.ws.Calls() {
		if (c.Method == "InBase" && c.Args[1] != "trunk") || (c.Method == "Push" && c.Args[2] != "trunk") {
			t.Errorf("%s %v; want it against trunk", c.Method, c.Args)
		}
	}
	if got := methods(f.ws); !slices.Contains(got, "Push") || !slices.Contains(got, "Remove") {
		t.Errorf("workspace calls %v; want the work pushed and the clone removed", got)
	}
}
