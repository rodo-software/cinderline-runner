package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// App decision 2026-12-02-diverged-branch-choices, CLR-349.

var (
	localHead = strings.Repeat("a", 40)
	forgeHead = strings.Repeat("f", 40)
	movedHead = strings.Repeat("e", 40)
	clone1    = workspace.Clone{Dir: "/runs/CSR-1", Branch: "cinderline/CSR-1"}
)

// divergedAt is CSR-1's fact against the forge at forge.
func divergedAt(forge string, markers ...string) *workspace.DivergedError {
	return &workspace.DivergedError{Branch: "cinderline/CSR-1", Local: localHead, Forge: forge, Markers: markers,
		LocalOnly: []workspace.Commit{{SHA: "aaaaaaa", Subject: "local"}}, ForgeOnly: []workspace.Commit{{SHA: "fffffff", Subject: "rebased", Same: true}}}
}

// calls are the workspace's calls of the methods named, with their args.
func calls(ws *workspace.Fake, names ...string) []workspace.Call {
	return slices.DeleteFunc(ws.Calls(), func(c workspace.Call) bool { return !slices.Contains(names, c.Method) })
}

func factsHeld(p *Project) []string {
	var refs []string
	for _, d := range p.divergedFacts() {
		refs = append(refs, d.Issue+"@"+d.Forge[:1])
	}
	return refs
}

// A push the forge refuses as non-fast-forward goes on the next poll as
// the fact, and on every poll after while it holds; the first poll lists
// none, as [].
func TestADivergedBranchIsReportedOnThePoll(t *testing.T) {
	f := newFixture(t)
	f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{clone1}}}
	f.ws.Clones = []string{clone1.Dir}
	f.ws.Pushes = []error{divergedAt(forgeHead, "x.go")}
	f.fg.MergeStates = []forge.MergeStateReply{{}} // the stranded clone's branch has no pull request
	polls := runLoop(t, f, &fakeApp{}, nil, nil, stopAt(2, answer(t, proj, `"held":[{"ref":"CSR-1","session":"keep"}]`)))
	if polls[0].Diverged == nil || len(polls[0].Diverged) != 0 {
		t.Errorf("first poll diverged %v, want []", polls[0].Diverged)
	}
	want := []cinderline.BranchDiverged{{Issue: "CSR-1", Branch: "cinderline/CSR-1", Local: localHead, Forge: forgeHead,
		LocalOnly: []cinderline.DivergedCommit{{SHA: "aaaaaaa", Subject: "local"}}, ForgeOnly: []cinderline.DivergedCommit{{SHA: "fffffff", Subject: "rebased", Same: true}},
		ConflictMarkers: []string{"x.go"}}}
	for _, p := range polls[1:] {
		if !reflect.DeepEqual(p.Diverged, want) {
			t.Errorf("diverged %+v, want %+v", p.Diverged, want)
		}
	}
}

// No blind retries: while the fact holds, tidying asks the forge for its
// head and pushes only once it moved; a push that goes clears the fact.
func TestADivergedBranchIsPushedAgainOnlyOnceTheForgeMoved(t *testing.T) {
	f := newFixture(t)
	f.ws.Pushes = []error{divergedAt(forgeHead), nil}
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}, {Commit: movedHead}}
	f.fg.MergeStates = fill(3, forge.MergeStateReply{}) // the guard of each of the three tidys
	tidy := func() { f.p.tidy(context.Background(), proj, nil, nil, []workspace.Clone{clone1}) }
	tidy()
	tidy()
	if got := factsHeld(f.p); !slices.Equal(got, []string{"CSR-1@f"}) {
		t.Errorf("held %v after the forge did not move", got)
	}
	tidy()
	if got := factsHeld(f.p); got != nil {
		t.Errorf("held %v after the push went", got)
	}
	var got []string
	for _, c := range calls(f.ws, "Push", "ForgeHead") {
		got = append(got, c.Method)
	}
	if !slices.Equal(got, []string{"Push", "ForgeHead", "ForgeHead", "Push"}) {
		t.Errorf("calls %v", got)
	}
}

// A job whose branch the forge refuses is given back without a hold
// (CL-805): the app offers the issue no job once the poll reported it, and
// the queue goes on. While the fact holds, the next offer does not push again.
func TestAJobOfADivergedBranchIsDropped(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{clone1.Dir}
	f.ws.Strandeds = fill(2, workspace.StrandedReply{Clones: []workspace.Clone{clone1}})
	f.ws.Pushes = []error{divergedAt(forgeHead)}
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
	app := &fakeApp{onNext: stepsOf()}
	for range 2 {
		if started, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); started || err != nil {
			t.Fatalf("run = %v, %v; want dropped", started, err)
		}
	}
	l := app.lasts()
	if len(l) != 2 || l[0].Outcome != "diverged" || l[1].Outcome != "diverged" || len(calls(f.ws, "Push")) != 1 || slices.Contains(methods(f.ws), "Prepare") {
		t.Errorf("lasts %+v, calls %v", l, methods(f.ws))
	}
	if got := factsHeld(f.p); !slices.Equal(got, []string{"CSR-1@f"}) {
		t.Errorf("held %v", got)
	}
}

// A job carries a person's choice: the run carries it out first, only for
// the forge commit the person saw. keep_runner forces the head with a lease
// on it; keep_forge pushes the head to a rescue branch, and only once that
// went deletes the clone, so the run starts from the forge's head; combine
// merges the forge's branch in and pushes. A forge that moved, or a lease it
// refused, reports the fact again and gives the job back; a refusal on the
// same forge commit, such as conflict markers, fails the run's prepare.
func TestAJobCarriesOutTheChoice(t *testing.T) {
	branch, rescue := "cinderline/CSR-1", "cinderline/rescue/CSR-1-aaaaaaa"
	for _, tc := range []struct {
		name    string
		choice  string
		setup   func(*workspace.Fake)
		started bool
		failed  bool     // the prepare failed
		held    []string // the facts after
		want    []workspace.Call
	}{
		{"keep_runner", "keep_runner", func(ws *workspace.Fake) {}, true, false, nil, []workspace.Call{
			{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", branch, forgeHead}},
			{Method: "Prepare", Args: []any{branch, "main"}},
			{Method: "MergeBase", Args: []any{clone1.Dir, "main", "Dev / Coder"}},
		}},
		{"keep_runner, the forge moved", "keep_runner", func(ws *workspace.Fake) {
			ws.Pushes = []error{divergedAt(movedHead)}
		}, false, false, []string{"CSR-1@e"},
			[]workspace.Call{{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", branch, forgeHead}}}},
		{"keep_runner, conflict markers", "keep_runner", func(ws *workspace.Fake) {
			ws.Pushes = []error{divergedAt(forgeHead, "x.go")}
		}, false, true, []string{"CSR-1@f"},
			[]workspace.Call{{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", branch, forgeHead}}}},
		{"keep_forge", "keep_forge", func(ws *workspace.Fake) {
			ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
			ws.Removes = []error{nil}
		}, true, false, nil, []workspace.Call{
			{Method: "ForgeHead", Args: []any{branch}},
			{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", rescue, ""}},
			{Method: "Remove", Args: []any{clone1.Dir}},
			{Method: "Prepare", Args: []any{branch, "main"}},
			{Method: "MergeBase", Args: []any{clone1.Dir, "main", "Dev / Coder"}},
		}},
		{"keep_forge, the rescue push refused", "keep_forge", func(ws *workspace.Fake) {
			ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
			ws.Pushes = []error{&workspace.CIFilesError{Branch: branch, Commit: localHead, Paths: []string{".github/x.yml"}}}
		}, false, true, []string{"CSR-1@f"}, []workspace.Call{
			{Method: "ForgeHead", Args: []any{branch}},
			{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", rescue, ""}},
		}},
		{"keep_forge, the forge moved", "keep_forge", func(ws *workspace.Fake) {
			ws.ForgeHeads = []workspace.HeadReply{{Commit: movedHead}}
			ws.Pushes = []error{divergedAt(movedHead)}
		}, false, false, []string{"CSR-1@e"}, []workspace.Call{
			{Method: "ForgeHead", Args: []any{branch}},
			{Method: "Push", Args: []any{clone1.Dir, branch, "main", ""}},
		}},
		{"combine", "combine", func(ws *workspace.Fake) {
			ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
		}, true, false, nil, []workspace.Call{
			{Method: "ForgeHead", Args: []any{branch}},
			{Method: "MergeBase", Args: []any{clone1.Dir, branch, "Dev / Coder"}},
			{Method: "PushTo", Args: []any{clone1.Dir, branch, "main", "", branch, ""}},
			{Method: "Prepare", Args: []any{branch, "main"}},
			{Method: "MergeBase", Args: []any{clone1.Dir, "main", "Dev / Coder"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Clones = []string{clone1.Dir}
			tc.setup(f.ws)
			f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
			jb := soloJob()
			jb.DivergedChoice = &cinderline.DivergedChoice{Choice: tc.choice, Forge: forgeHead}
			app := &fakeApp{onNext: stepsOf()}
			started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0)
			if started != (tc.started || tc.failed) || err != nil {
				t.Errorf("run = %v, %v", started, err)
			}
			if l := app.lasts(); tc.failed != (len(l) == 1 && l[0].Outcome == "failed") {
				t.Errorf("lasts %+v, want the prepare failed %v", l, tc.failed)
			}
			if got := factsHeld(f.p); !slices.Equal(got, tc.held) {
				t.Errorf("held %v, want %v", got, tc.held)
			}
			if got := calls(f.ws, "Push", "PushTo", "ForgeHead", "Remove", "Prepare", "MergeBase"); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("calls\n%v\nwant\n%v", got, tc.want)
			}
		})
	}
}

// CLR-502: keep_forge deletes the clone too, so it saves the side branches
// first, and keeps the clone and the fact when they cannot be saved.
func TestKeepForgeSavesSideBranches(t *testing.T) {
	for _, saveErr := range []error{nil, errors.New("disk full")} {
		f := newFixture(t)
		f.ws.Clones = []string{clone1.Dir}
		f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
		f.ws.Removes = []error{nil}
		f.ws.Saves = []workspace.SaveReply{{Err: saveErr}}
		f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
		_, err := f.p.choose(context.Background(), "CSR-1", "", "main", "", false, cinderline.DivergedChoice{Choice: "keep_forge", Forge: forgeHead})
		want := []string{"PushTo", "SaveBranches", "Remove"}
		if saveErr != nil {
			want = want[:2]
		}
		var got []string
		for _, c := range calls(f.ws, "PushTo", "SaveBranches", "Remove") {
			got = append(got, c.Method)
		}
		if !errors.Is(err, saveErr) || !slices.Equal(got, want) || (len(factsHeld(f.p)) == 0) != (saveErr == nil) {
			t.Errorf("save error %v: choose = %v, calls %v, want %v, held %v", saveErr, err, got, want, factsHeld(f.p))
		}
	}
}

// combine whose merge conflicts: the conflict is the run's first report,
// in the clone as it is, for the merge and resolve steps, and names the
// merged branch; the resolve is verified against the forge's branch, not
// the base.
func TestACombineConflictGoesToTheResolveStep(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{clone1.Dir}
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
	f.ws.MergeBases = []workspace.MergeBaseReply{{Conflicts: []string{"a.go"}}}
	f.ws.Logs = []workspace.LogReply{{Log: "aaaaaaa local"}}
	f.ws.Cleans = []workspace.BoolReply{{Yes: true}}
	f.ws.Ancestors = fill(2, workspace.IsAncestorReply{Yes: true})
	f.ws.Markers = []workspace.BoolReply{{}}
	f.cl.Runs = []client.RunReply{ok("s1", "merged")}
	f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
	jb := soloJob()
	jb.DivergedChoice = &cinderline.DivergedChoice{Choice: "combine", Forge: forgeHead}
	app := &fakeApp{onNext: stepsOf(`{"kind":"resolve","agent":"Coder","session":"new","prompt":"Merge."}`)}
	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	lasts := app.lasts()
	if len(lasts) < 2 || lasts[0].Step != "merge" || !slices.Equal(lasts[0].Conflicts, []string{"a.go"}) || lasts[1].Step != "resolve" || lasts[1].Outcome != "finished" {
		t.Fatalf("lasts %+v", lasts)
	}
	if deref(lasts[0].Merged) != "cinderline/CSR-1" {
		t.Errorf("merged %v, want the forge's branch, for the resolve prompt", lasts[0].Merged)
	}
	if o := turns(f.cl)[0].Outbox; o != "" {
		t.Errorf("resolve turn mounts outbox %q; only run steps get one (CL-648)", o)
	}
	if slices.Contains(methods(f.ws), "Prepare") || slices.Contains(methods(f.ws), "PushTo") {
		t.Errorf("calls %v; want the clone kept and nothing pushed before the resolve", methods(f.ws))
	}
	if a := calls(f.ws, "IsAncestor"); a[0].Args[1] != "cinderline/CSR-1" {
		t.Errorf("verified against %v, want the forge's branch", a[0].Args)
	}
	if got := factsHeld(f.p); got != nil {
		t.Errorf("held %v; the run resolves it", got)
	}
}

// A kept session on a diverged branch whose combine conflicts: the session
// is continued and resolves the conflict in its own clone. The branch is
// still diverged, so the kept clone's fast-forward cannot go and would drop
// the session for nothing (CLR-463).
func TestACombineConflictKeepsTheKeptSession(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{clone1.Dir}
	f.p.saveNote("CSR-1", Note{Dir: clone1.Dir, Session: "old", Client: "claude", Origin: "kept"})
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
	f.ws.MergeBases = []workspace.MergeBaseReply{{Conflicts: []string{"a.go"}}}
	f.ws.Logs = []workspace.LogReply{{Log: "aaaaaaa local"}}
	f.ws.Cleans = []workspace.BoolReply{{Yes: true}}
	f.ws.Ancestors = fill(2, workspace.IsAncestorReply{Yes: true})
	f.ws.Markers = []workspace.BoolReply{{}}
	f.cl.Runs = []client.RunReply{ok("old", "merged")}
	f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
	jb := soloJob()
	jb.DivergedChoice = &cinderline.DivergedChoice{Choice: "combine", Forge: forgeHead}
	app := &fakeApp{onNext: stepsOf(`{"kind":"resolve","agent":"Coder","session":"new","prompt":"Merge."}`)}
	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if slices.Contains(methods(f.ws), "FastForward") {
		t.Error("the kept clone was fast-forwarded; the branch is still diverged, the run resolves in the clone")
	}
	if s := app.requests()[0].Sessions; len(s) != 1 || s[0] != (cinderline.Session{Issue: "CSR-1", Agent: "Coder", Origin: "kept"}) {
		t.Errorf("sessions = %+v; want the kept session", s)
	}
	for _, c := range app.requests()[0].Workspace.NoteCodes {
		if c != nil && c.Code == "session_not_continued" {
			t.Errorf("notes %q; the kept session was dropped", app.requests()[0].Workspace.Notes)
		}
	}
	if l := app.lasts(); len(l) < 2 || l[0].Step != "merge" || l[1].Step != "resolve" {
		t.Errorf("lasts %+v; want the merge conflict reported, then the resolve", l)
	}
}

// A combine that conflicts, then a clone that could not be checked: the
// prepare fails and the fact holds, so the person's choice is still carried
// out by the next run (CLR-607).
func TestAnUncheckedCloneKeepsTheDivergedFact(t *testing.T) {
	f := newFixture(t)
	f.ws.Clones = []string{clone1.Dir}
	f.p.saveNote("CSR-1", Note{Dir: clone1.Dir, Session: "old", Client: "claude", Origin: "kept"})
	f.ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
	f.ws.MergeBases = []workspace.MergeBaseReply{{Conflicts: []string{"a.go"}}}
	f.ws.Logs = []workspace.LogReply{{Log: "aaaaaaa local"}}
	f.ws.ExistsErrs = []error{nil, errors.New("docker is away")} // the choice's, then the resume's
	f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
	jb := soloJob()
	jb.DivergedChoice = &cinderline.DivergedChoice{Choice: "combine", Forge: forgeHead}
	app := &fakeApp{onNext: stepsOf()}
	if started, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if l := app.lasts(); len(l) != 1 || l[0].Step != "prepare" || l[0].Outcome != "failed" {
		t.Errorf("lasts %+v, want the prepare failed", l)
	}
	if got := factsHeld(f.p); !slices.Equal(got, []string{"CSR-1@f"}) {
		t.Errorf("held %v, want the fact kept", got)
	}
}

// A publish the forge refuses as diverged is not tried again: it fails at
// once, and the fact holds.
func TestAPublishOfADivergedBranchIsNotRetried(t *testing.T) {
	f := newFixture(t)
	f.ws.Pushes = []error{divergedAt(forgeHead)}
	app := &fakeApp{onNext: stepsOf(`{"kind":"publish"}`)}
	if started, err := f.p.run(context.Background(), app.client(t), proj, soloJob(), 0); !started || err != nil {
		t.Fatalf("run = %v, %v", started, err)
	}
	if l := app.lasts(); len(l) != 1 || l[0].Outcome != "failed" || l[0].Error == nil {
		t.Errorf("lasts %+v", l)
	}
	if n := len(calls(f.ws, "Push")); n != 1 {
		t.Errorf("%d pushes, want 1", n)
	}
	if got := factsHeld(f.p); !slices.Equal(got, []string{"CSR-1@f"}) {
		t.Errorf("held %v", got)
	}
}

// A Review entry carries the choice too: upkeep carries it out instead of
// pushing the stranded clone; a combine that conflicts is the fact's
// conflicts with their reason, so the app sends the issue back to To do
// (CLR-351). A choice without a
// fact the project holds changes nothing.
func TestUpkeepCarriesOutTheChoice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		choice    string
		fact      bool
		setup     func(*workspace.Fake)
		conflicts []string
		want      []string
	}{
		{"keep_runner", "keep_runner", true, func(*workspace.Fake) {}, []string{}, []string{"PushTo"}},
		{"combine conflicts", "combine", true, func(ws *workspace.Fake) {
			ws.ForgeHeads = []workspace.HeadReply{{Commit: forgeHead}}
			ws.MergeBases = []workspace.MergeBaseReply{{Conflicts: []string{"a.go"}}}
			ws.Logs = []workspace.LogReply{{}}
		}, []string{"a.go"}, []string{"ForgeHead", "MergeBase"}},
		{"no fact", "keep_runner", false, func(*workspace.Fake) {}, []string{}, []string{"Push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.ws.Clones = []string{clone1.Dir}
			f.ws.Strandeds = []workspace.StrandedReply{{Clones: []workspace.Clone{clone1}}}
			f.ws.Behinds = []workspace.BehindReply{{}}
			f.fg.MergeStates = []forge.MergeStateReply{{State: forge.MergePending}}
			tc.setup(f.ws)
			if tc.fact {
				f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
			}
			facts := f.p.upkeep(context.Background(), proj, []cinderline.ReviewItem{
				{Ref: "CSR-1", Title: "One", DivergedChoice: &cinderline.DivergedChoice{Choice: tc.choice, Forge: forgeHead}},
			})
			if len(facts) != 1 || facts[0].PullRequest != "open" || !slices.Equal(facts[0].Conflicts, tc.conflicts) {
				t.Errorf("facts %+v", facts)
			}
			// The merged branch is the forge's own, so the reason names it.
			if want := map[bool]any{true: "cinderline/CSR-1"}[len(tc.conflicts) > 0]; facts[0].ReasonValues["base"] != want || (facts[0].Reason != nil) != (want != nil) {
				t.Errorf("reason %v %q %v; want base %v", facts[0].Reason, facts[0].ReasonCode, facts[0].ReasonValues, want)
			}
			var got []string
			for _, c := range calls(f.ws, "Push", "PushTo", "ForgeHead", "MergeBase") {
				got = append(got, c.Method)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("calls %v, want %v", got, tc.want)
			}
		})
	}
}

// A choice the runner does not know is never guessed at.
func TestAnUnknownChoiceIsRefused(t *testing.T) {
	f := newFixture(t)
	f.p.keepDiverged("CSR-1", divergedAt(forgeHead))
	_, err := f.p.choose(context.Background(), "CSR-1", "", "main", "", false, cinderline.DivergedChoice{Choice: "rebase", Forge: forgeHead})
	if err == nil || len(f.ws.Calls()) != 0 {
		t.Errorf("choose = %v, calls %v", err, f.ws.Calls())
	}
	if errors.Is(err, workspace.ErrNotScripted) {
		t.Error(err)
	}
}
