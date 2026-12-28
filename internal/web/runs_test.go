package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
)

type stepOut struct {
	N                                          int
	Kind, Agent, Client, Model, Outcome, Error string
	ServedModel                                string `json:"served_model"`
	Start                                      time.Time
	End                                        *time.Time
}

type runOut struct {
	Project, Label, Issue, Run string
	Start                      time.Time
	Live, Manager              bool
	Outcome                    string
	IssueURL                   string `json:"issue_url"`
}

var (
	t1 = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	t2 = t1.Add(time.Hour)
	t3 = t2.Add(time.Hour)
)

// runsHandler serves a store of three runs, CLR-12 (oldest, ended),
// CLR-12.1 (a manager's, live) and WEB-3 (newest, ended, of a project the
// config no longer has), with the config's CLR on https://cl.example.com/.
func runsHandler(t *testing.T) (dir, tok string, h http.Handler) {
	t.Helper()
	s := transcript.Store{Dir: t.TempDir()}
	r := s.Begin("CLR", "CLR-12", t1)
	a := r.Step("run", transcript.Start{Agent: "coder", Client: "claude", Model: "opus"})
	a.End("ok", "", "served_model", "claude-opus-4-1-20250805")
	r.Step("check", transcript.Start{}).End("failed", "go vet failed")
	s.Begin("CLR", "CLR-12.1", t2).Step("run", transcript.Start{Agent: "pm", Manager: true})
	s.Begin("WEB", "WEB-3", t3).Step("run", transcript.Start{}).End("ok", "")
	cfg := &config.Config{Projects: []config.Project{{Key: "CLR", Workspace: config.DefaultWorkspace, URL: "https://cl.example.com/"}}}
	dir = t.TempDir()
	return dir, token(t, dir), Handler(dir, port, Handlers{Transcripts: s, Config: func() *config.Config { return cfg }})
}

func getJSON(t *testing.T, h http.Handler, tok, path string, v any) {
	t.Helper()
	w := doTo(t, h, "GET", path, tok, nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s = %d, %q: %s", path, w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatal(err)
	}
}

func issues(runs []runOut) []string {
	var out []string
	for _, r := range runs {
		out = append(out, r.Issue)
	}
	return out
}

func TestRunsNewestFirst(t *testing.T) {
	_, tok, h := runsHandler(t)
	var got []struct {
		runOut
		Steps int
		End   *time.Time
	}
	getJSON(t, h, tok, "/api/runs", &got)
	if len(got) != 3 {
		t.Fatalf("got %d runs: %+v", len(got), got)
	}
	want := []runOut{
		{Project: "WEB", Label: "WEB", Issue: "WEB-3", Run: "20261128T110000Z", Start: t3, Outcome: "ok"},
		{Project: "CLR", Label: "CLR", Issue: "CLR-12.1", Run: "20261128T100000Z", Start: t2, Live: true, Manager: true, IssueURL: "https://cl.example.com/projects/CLR/issues/12.1"},
		{Project: "CLR", Label: "CLR", Issue: "CLR-12", Run: "20261128T090000Z", Start: t1, Outcome: "failed", IssueURL: "https://cl.example.com/projects/CLR/issues/12"},
	}
	for i, n := range []int{1, 1, 2} {
		if got[i].runOut != want[i] || got[i].Steps != n {
			t.Errorf("run %d = %+v, want %+v with %d steps", i, got[i], want[i], n)
		}
		if (got[i].End == nil) != want[i].Live { // the end of its last step, left out while live
			t.Errorf("run %d: end %v, live %v", i, got[i].End, want[i].Live)
		}
	}
}

func TestRunsFilterAndLimit(t *testing.T) {
	_, tok, h := runsHandler(t)
	var got []runOut
	getJSON(t, h, tok, "/api/runs?project=CLR", &got)
	if is := issues(got); len(is) != 2 || is[0] != "CLR-12.1" || is[1] != "CLR-12" {
		t.Errorf("project=CLR: %v, want CLR-12.1 then CLR-12", is)
	}
	got = nil
	getJSON(t, h, tok, "/api/runs?project=CLR&limit=1", &got)
	if is := issues(got); len(is) != 1 || is[0] != "CLR-12.1" {
		t.Errorf("project=CLR&limit=1: %v, want CLR-12.1", is)
	}
	got = nil
	getJSON(t, h, tok, "/api/runs?project=NONE", &got)
	if len(got) != 0 {
		t.Errorf("project=NONE: %v, want none", got)
	}
}

// CLR-571: a list opens only the runs it shows. Opening one of these runs
// takes over 100 kB, for its long line, so opening all 40 would show in the
// memory allocated. A folder that is not a run ID is left out before the
// limit counts, and of two runs of the same second the first issue's leads.
func TestListsOpenOnlyTheRunsTheyShow(t *testing.T) {
	store, state := t.TempDir(), t.TempDir()
	long := `{"t":"` + at(0) + `","type":"start","kind":"run","agent":"` + strings.Repeat("a", 60<<10) + `"}`
	put := func(project, issue, run string) {
		writeLines(t, filepath.Join(store, project, issue, run, "01-run.ndjson"), long)
	}
	for i := range 40 {
		put("CLR", fmt.Sprintf("CLR-%d", 100+i), t1.Add(time.Duration(i)*time.Minute).Format(transcript.RunID))
	}
	put("CLR", "CLR-7", t2.Format(transcript.RunID))
	put("CLR", "CLR-8", t2.Format(transcript.RunID))
	put("CLR", "CLR-7", "latest")
	put("WEB", "WEB-1", t3.Format(transcript.RunID))
	h := Handler(state, port, Handlers{Transcripts: transcript.Store{Dir: store}, Config: func() *config.Config { return &config.Config{} }})
	tok, debugTok := token(t, state), debugToken(t, state)

	allocated := func(list func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		list()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	var runs []struct {
		runOut
		Steps int
	}
	if n := allocated(func() { getJSON(t, h, tok, "/api/runs?project=CLR&limit=2", &runs) }); n > 2<<20 {
		t.Errorf("/api/runs allocated %d bytes for 2 runs of 42: it opened more than it shows", n)
	}
	if len(runs) != 2 || runs[0].Issue != "CLR-7" || runs[1].Issue != "CLR-8" || runs[0].Steps != 1 || !runs[0].Live {
		t.Errorf("runs = %+v, want CLR-7 then CLR-8, each live with its step", runs)
	}
	var kept struct {
		Issues []struct{ Issue string }
		Kept   int `json:"issues_kept"`
	}
	if n := allocated(func() { tool(t, h, debugTok, "list_issues", `{"project":"CLR","limit":2}`, &kept) }); n > 2<<20 {
		t.Errorf("list_issues allocated %d bytes for 2 issues of 42: it opened more than it shows", n)
	}
	if len(kept.Issues) != 2 || kept.Issues[0].Issue != "CLR-7" || kept.Kept != 42 {
		t.Errorf("list_issues = %+v, want CLR-7 first of 42 kept", kept)
	}
}

func TestRunsRefusesABadQuery(t *testing.T) {
	_, tok, h := runsHandler(t)
	for _, q := range []string{"limit=x", "limit=0", "limit=501", "limit=-1", "project=..", "project=a%2Fb"} {
		if w := doTo(t, h, "GET", "/api/runs?"+q, tok, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, w.Code)
		}
	}
	var got []runOut
	getJSON(t, h, tok, "/api/runs?limit=500", &got)
}

func TestRunWithItsSteps(t *testing.T) {
	_, tok, h := runsHandler(t)
	var got struct {
		runOut
		Steps []stepOut
	}
	getJSON(t, h, tok, "/api/runs/CLR/CLR-12/20261128T090000Z", &got)
	want := runOut{Project: "CLR", Label: "CLR", Issue: "CLR-12", Run: "20261128T090000Z", Start: t1, Outcome: "failed", IssueURL: "https://cl.example.com/projects/CLR/issues/12"}
	if got.runOut != want || len(got.Steps) != 2 {
		t.Fatalf("run = %+v, want %+v with 2 steps", got, want)
	}
	a, b := got.Steps[0], got.Steps[1]
	if a.N != 1 || a.Kind != "run" || a.Agent != "coder" || a.Client != "claude" || a.Model != "opus" || a.ServedModel != "claude-opus-4-1-20250805" || a.Outcome != "ok" || a.Error != "" || a.Start.IsZero() || a.End == nil || a.End.Before(a.Start) {
		t.Errorf("step 1 = %+v", a)
	}
	if b.N != 2 || b.Kind != "check" || b.Agent != "" || b.ServedModel != "" || b.Outcome != "failed" || b.Error != "go vet failed" || b.End == nil {
		t.Errorf("step 2 = %+v", b)
	}

	var live struct {
		runOut
		Steps []stepOut
	}
	getJSON(t, h, tok, "/api/runs/CLR/CLR-12.1/20261128T100000Z", &live)
	if !live.Live || !live.Manager || live.Outcome != "" || len(live.Steps) != 1 || live.Steps[0].End != nil || live.Steps[0].Outcome != "" {
		t.Errorf("live run = %+v", live)
	}
}

// CLR-521: between two steps a run's last step has ended while its issue is
// still in flight: the run is live, in the list and on its own, but an
// earlier run of the issue is not.
func TestRunIsLiveBetweenTwoSteps(t *testing.T) {
	s := transcript.Store{Dir: t.TempDir()}
	for _, issue := range []string{"CLR-1", "CLR-2", "CLR-3"} {
		s.Begin("CLR", issue, t1).Step("prepare", transcript.Start{}).End("failed", "")
		s.Begin("CLR", issue, t2).Step("prepare", transcript.Start{}).End("ok", "")
	}
	st := localapi.Status{Projects: []localapi.ProjectStatus{{Project: "acme-CLR", ID: "CLR", Issues: []string{"CLR-1"}, Managers: []string{"CLR-2"}}}}
	dir := t.TempDir()
	tok, h := token(t, dir), Handler(dir, port, Handlers{Transcripts: s, Config: func() *config.Config { return &config.Config{} },
		Status: func() localapi.Status { return st }})
	check := func(inFlight ...string) {
		t.Helper()
		type run struct {
			runOut
			End      *time.Time
			Activity string
		}
		var list []run
		getJSON(t, h, tok, "/api/runs", &list)
		if len(list) != 6 {
			t.Fatalf("got %d runs: %+v", len(list), list)
		}
		for _, r := range list {
			live := r.Start.Equal(t2) && slices.Contains(inFlight, r.Issue)
			if r.Live != live || (r.End == nil) != live || (r.Outcome == "") != live || (r.Activity != "") != live {
				t.Errorf("list: %+v, want live %v", r, live)
			}
			var one run
			getJSON(t, h, tok, "/api/runs/CLR/"+r.Issue+"/"+r.Run, &one)
			if one.Live != live || (one.End == nil) != live || (one.Outcome == "") != live {
				t.Errorf("detail: %+v, want live %v", one, live)
			}
		}
	}
	check("CLR-1", "CLR-2")
	st = localapi.Status{} // both runs ended
	check()
}

// CLR-567: a step the runner died in never gets its end line. Its run is not
// live once the daemon has no run in flight for the issue, nor is it when the
// issue's next run is in its first step.
func TestRunThatDiedIsNotLive(t *testing.T) {
	s := transcript.Store{Dir: t.TempDir()}
	for _, issue := range []string{"CLR-1", "CLR-2"} {
		s.Begin("CLR", issue, t1).Step("run", transcript.Start{})
	}
	s.Begin("CLR", "CLR-1", t2).Step("prepare", transcript.Start{})
	st := localapi.Status{Projects: []localapi.ProjectStatus{{ID: "CLR", Issues: []string{"CLR-1"}}}}
	dir := t.TempDir()
	tok, h := token(t, dir), Handler(dir, port, Handlers{Transcripts: s, Config: func() *config.Config { return &config.Config{} },
		Status: func() localapi.Status { return st }})
	check := func(inFlight string) {
		t.Helper()
		type run struct {
			runOut
			End      *time.Time
			Activity string
		}
		var list []run
		getJSON(t, h, tok, "/api/runs", &list)
		if len(list) != 3 {
			t.Fatalf("got %d runs: %+v", len(list), list)
		}
		for _, r := range list {
			live := r.Start.Equal(t2) && r.Issue == inFlight
			if r.Live != live || r.End != nil || r.Outcome != "" || (r.Activity != "") != live {
				t.Errorf("list: %+v, want live %v, no end and no outcome", r, live)
			}
			var one run
			getJSON(t, h, tok, "/api/runs/CLR/"+r.Issue+"/"+r.Run, &one)
			if one.Live != live || one.End != nil || one.Outcome != "" {
				t.Errorf("detail: %+v, want live %v, no end and no outcome", one, live)
			}
		}
	}
	check("CLR-1")
	st = localapi.Status{} // the runner started again, with nothing in flight
	check("")
}

// CLR-617: two projects with one key: the page and the debug tools keep their
// runs of one ref apart, each with its own label, link and state. An old
// folder named by that key is of neither.
func TestTwoProjectsWithOneKey(t *testing.T) {
	s := transcript.Store{Dir: t.TempDir()}
	for i, id := range []string{"CLR", "acme-CLR", "clr-old"} { // clr-old: beta's ID from an older runner
		s.Begin(id, "CLR-1", t1.Add(time.Duration(i)*time.Hour)).Step("run", transcript.Start{})
	}
	cfg := &config.Config{Projects: []config.Project{{Key: "CLR", Workspace: "acme", URL: "https://a.example.com"},
		{Key: "CLR", Workspace: "beta", LocalID: "clr-old", URL: "https://b.example.com"}}}
	st := localapi.Status{Projects: []localapi.ProjectStatus{{Project: "acme-CLR", ID: "acme-CLR", Issues: []string{"CLR-1"}}, {Project: "beta-CLR", ID: "clr-old"}}}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	writeLines(t, log, `{"time":"`+at(0)+`","msg":"run started","project":"CLR"}`, `{"time":"`+at(1)+`","msg":"transcript not written","project":"acme-CLR"}`,
		`{"time":"`+at(2)+`","msg":"poll failed","project":"WEB"}`)
	tok, h := token(t, dir), Handler(dir, port, Handlers{Transcripts: s, Config: func() *config.Config { return cfg },
		Status: func() localapi.Status { return st }, Paths: config.Paths{Log: log}})
	want := []runOut{ // newest first
		{Project: "clr-old", Label: "beta-CLR", Issue: "CLR-1", Run: "20261128T110000Z", Start: t3, IssueURL: "https://b.example.com/projects/CLR/issues/1"},
		{Project: "acme-CLR", Label: "acme-CLR", Issue: "CLR-1", Run: "20261128T100000Z", Start: t2, Live: true, IssueURL: "https://a.example.com/projects/CLR/issues/1"},
		{Project: "CLR", Label: "CLR", Issue: "CLR-1", Run: "20261128T090000Z", Start: t1},
	}
	var all []runOut
	getJSON(t, h, tok, "/api/runs", &all)
	if !slices.Equal(all, want) {
		t.Errorf("runs = %+v, want %+v", all, want)
	}
	var kept struct {
		Issues []struct {
			runOut
			Runs []debugRunOut
		}
	}
	debugTok := debugToken(t, dir)
	tool(t, h, debugTok, "list_issues", `{}`, &kept)
	if len(kept.Issues) != len(want) {
		t.Fatalf("list_issues = %+v, want an issue per project", kept.Issues)
	}
	for i, w := range want {
		var own []runOut
		getJSON(t, h, tok, "/api/runs?project="+w.Project, &own)
		var one, debug runOut
		getJSON(t, h, tok, "/api/runs/"+w.Project+"/CLR-1/"+w.Run, &one)
		if !slices.Equal(own, []runOut{w}) || one != w {
			t.Errorf("%s: list %+v, run %+v; want %+v", w.Project, own, one, w)
		}
		tool(t, h, debugTok, "get_run", `{"project":"`+w.Project+`","issue":"CLR-1","run":"`+w.Run+`"}`, &debug)
		if debug != w {
			t.Errorf("get_run = %+v, want %+v", debug, w)
		}
		if is := kept.Issues[i]; is.Project != w.Project || is.Label != w.Label || is.IssueURL != w.IssueURL || len(is.Runs) != 1 || is.Runs[0].Live != w.Live {
			t.Errorf("list_issues[%d] = %+v, want %+v with its one run", i, is, w)
		}
	}
	// The log names a project by its key: a project as list_issues gives it finds its lines too.
	for project, n := range map[string]int{"acme-CLR": 2, "clr-old": 1, "CLR": 1, "beta": 0} {
		var out struct{ Lines []json.RawMessage }
		if tool(t, h, debugTok, "get_log", `{"project":"`+project+`"}`, &out); len(out.Lines) != n {
			t.Errorf("get_log of %s = %s, want %d lines", project, out.Lines, n)
		}
	}
}

func TestRunUnknownOrNotPlain(t *testing.T) {
	_, tok, h := runsHandler(t)
	for path, code := range map[string]int{
		"/api/runs/CLR/CLR-12/20261128T080000Z":  http.StatusNotFound, // no such start
		"/api/runs/CLR/CLR-13/20261128T090000Z":  http.StatusNotFound,
		"/api/runs/XYZ/CLR-12/20261128T090000Z":  http.StatusNotFound,
		"/api/runs/CLR/CLR-12/latest":            http.StatusNotFound, // not a run id
		"/api/runs/CLR/%2E%2E/20261128T090000Z":  http.StatusBadRequest,
		"/api/runs/CLR/a%5Cb/20261128T090000Z":   http.StatusBadRequest,
		"/api/runs/a..b/CLR-12/20261128T090000Z": http.StatusBadRequest,
	} {
		if w := doTo(t, h, "GET", path, tok, nil); w.Code != code {
			t.Errorf("GET %s = %d, want %d", path, w.Code, code)
		}
	}
}

func TestIssueURL(t *testing.T) {
	cfg := &config.Config{Projects: []config.Project{{Key: "CLR", Workspace: "acme", URL: "https://cl.example.com"}}}
	for issue, want := range map[string]string{
		"CLR-12":   "https://cl.example.com/projects/CLR/issues/12",
		"CLR-12.1": "https://cl.example.com/projects/CLR/issues/12.1",
	} {
		if got := issueURL(cfg, "acme-CLR", issue); got != want {
			t.Errorf("issueURL(%s) = %q, want %q", issue, got, want)
		}
	}
	if got := issueURL(cfg, "WEB", "WEB-1"); got != "" {
		t.Errorf("issueURL of a project not in the config = %q, want empty", got)
	}
}
