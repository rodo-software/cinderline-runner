package run

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
)

// runSub is a run step on a sub-issue, as a worker's.
const runSub = `{"kind":"run","issue":{"ref":"CSR-1.1","title":"Part"},"agent":"Coder","session":"new","prompt":"Do part."}`

// leave makes the fake agent's turn write files into its outbox: name to
// content; a name ending in "/" is a folder.
func leave(t *testing.T, f *fixture, files map[string]string) {
	t.Helper()
	f.cl.OnRun = func(turn client.Turn) {
		for name, body := range files {
			path := filepath.Join(turn.Outbox, name)
			var err error
			if strings.HasSuffix(name, "/") {
				err = os.MkdirAll(filepath.Join(path, "inner"), 0o755)
				if err == nil {
					err = os.WriteFile(filepath.Join(path, "inner", "deep.png"), []byte(body), 0o644)
				}
			} else {
				err = os.WriteFile(path, []byte(body), 0o644)
			}
			if err != nil {
				t.Errorf("agent could not leave %q: %v", name, err)
			}
		}
	}
}

// outboxEntries are the names in ref's outbox folder; it must exist.
func outboxEntries(t *testing.T, f *fixture, ref string) []string {
	t.Helper()
	entries, err := os.ReadDir(outboxDir(f.p.State, cfg, ref))
	if err != nil {
		t.Fatalf("outbox folder: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// CL-648: a run step's turn mounts an empty outbox, writable by the
// container's agent user; the regular files the agent left directly in it
// are attached to the step's issue in one request before the next next
// request, each under its safe base name with a type by extension, and the
// folder is emptied. Folders and symlinks are left out.
func TestARunStepsOutboxIsAttachedToItsIssue(t *testing.T) {
	for _, step := range []string{runNew, runSub} {
		issue := "CSR-1"
		if step == runSub {
			issue = "CSR-1.1"
		}
		f := newFixture(t)
		f.cl.Runs = []client.RunReply{ok("s", "")}
		dir := outboxDir(f.p.State, cfg, "CSR-1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "old.png"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		leave(t, f, map[string]string{"shot.png": "PNG", "log": "lines", "line\nbreak.png": "P2", "sub/": "deep"})
		agent := f.cl.OnRun
		f.cl.OnRun = func(turn client.Turn) {
			if turn.Outbox != dir {
				t.Errorf("turn outbox %q, want %q", turn.Outbox, dir)
			}
			fi, err := os.Stat(turn.Outbox)
			if err != nil || fi.Mode().Perm() != 0o777 {
				t.Errorf("outbox at the turn's start: %v, %v; want a folder the agent user can write", fi, err)
			}
			if names := outboxEntries(t, f, "CSR-1"); len(names) != 0 {
				t.Errorf("outbox at the turn's start holds %v; want it empty", names)
			}
			agent(turn)
			if err := os.Symlink(outside, filepath.Join(turn.Outbox, "link.txt")); err != nil {
				t.Fatal(err)
			}
		}
		app := &fakeApp{onNext: stepsOf(step)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		ups := app.uploadsSoFar()
		if len(ups) != 1 {
			t.Fatalf("%s: %d uploads, want 1", issue, len(ups))
		}
		if ups[0].ref != issue || ups[0].afterNexts != 1 {
			t.Errorf("upload to %s after %d next requests; want %s, before the request that reports the step", ups[0].ref, ups[0].afterNexts, issue)
		}
		got := ups[0].parts
		slices.SortFunc(got, func(a, b uploadPart) int { return strings.Compare(a.name, b.name) })
		want := []uploadPart{
			{"files[]", "line_break.png", "image/png", "P2"},
			{"files[]", "log", "application/octet-stream", "lines"},
			{"files[]", "shot.png", "image/png", "PNG"},
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: parts %q, want %q", issue, got, want)
		}
		if names := outboxEntries(t, f, "CSR-1"); len(names) != 0 {
			t.Errorf("outbox after the upload holds %v; want it empty", names)
		}
		if out := app.lasts()[0].Outcome; out != "finished" {
			t.Errorf("outcome %s", out)
		}
	}
}

// A turn that leaves no regular file sends nothing.
func TestAnEmptyOutboxSendsNothing(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "")}
	leave(t, f, map[string]string{"sub/": "deep"})
	app := &fakeApp{onNext: stepsOf(runNew)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if ups := app.uploadsSoFar(); len(ups) != 0 {
		t.Errorf("uploads %+v; want none", ups)
	}
}

// Over the app's limits for one issue (5 files, 10 MB) the runner does not
// read the files: no upload, and the folder is emptied. At the limits the
// files go.
func TestAnOutboxOverTheLimitsIsNotSent(t *testing.T) {
	big := strings.Repeat("x", 10<<20)
	for _, tc := range []struct {
		name  string
		files map[string]string
		sent  bool
	}{
		{"six files", map[string]string{"1": "a", "2": "a", "3": "a", "4": "a", "5": "a", "6": "a"}, false},
		{"over 10 MB", map[string]string{"big": big, "one": "x"}, false},
		{"five files, 10 MB", map[string]string{"big": big[4:], "1": "a", "2": "a", "3": "a", "4": "a"}, true},
	} {
		f := newFixture(t)
		f.cl.Runs = []client.RunReply{ok("s", "")}
		leave(t, f, tc.files)
		app := &fakeApp{onNext: stepsOf(runNew)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		if ups := app.uploadsSoFar(); (len(ups) == 1) != tc.sent || len(ups) > 1 {
			t.Errorf("%s: %d uploads, want sent %v", tc.name, len(ups), tc.sent)
		}
		if names := outboxEntries(t, f, "CSR-1"); len(names) != 0 {
			t.Errorf("%s: outbox holds %v; want it emptied", tc.name, names)
		}
		if out := app.lasts()[0].Outcome; out != "finished" {
			t.Errorf("%s: outcome %s", tc.name, out)
		}
	}
}

// A refused upload (422, 403) is not tried again, nor one whose answer may
// have arrived after the app stored the files (502, 504: decision
// 2026-12-16-outbox-upload-retry); one the app could not answer at all
// (503) is, as a next request is. None fails the run, and the folder is
// emptied either way.
func TestAFailedUploadNeverFailsTheRun(t *testing.T) {
	for _, tc := range []struct {
		status, tries int
	}{
		{422, 1},
		{403, 1},
		{502, 1},
		{504, 1},
		{408, 1},
		{503, len(nextWaits) + 1},
	} {
		f := newFixture(t)
		f.cl.Runs = []client.RunReply{ok("s", "")}
		leave(t, f, map[string]string{"shot.png": "PNG"})
		app := &fakeApp{onNext: stepsOf(runNew), onUpload: func(int) reply {
			return reply{tc.status, `{"message":"At most 5 files per issue."}`}
		}}
		started, err := f.run(t, app)
		if !started || err != nil {
			t.Fatalf("%d: run = %v, %v", tc.status, started, err)
		}
		if n := len(app.uploadsSoFar()); n != tc.tries {
			t.Errorf("%d: %d tries, want %d", tc.status, n, tc.tries)
		}
		if out := app.lasts()[0].Outcome; out != "finished" {
			t.Errorf("%d: outcome %s", tc.status, out)
		}
		if names := outboxEntries(t, f, "CSR-1"); len(names) != 0 {
			t.Errorf("%d: outbox holds %v; want it emptied", tc.status, names)
		}
	}
}

// Decision 2026-12-16-outbox-upload-retry: an upload whose answer times out
// is posted once: the app may have stored the files, so a repeat would
// attach them twice. The run does not fail, and the folder is emptied.
func TestAnUploadThatTimesOutIsPostedOnce(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "")}
	leave(t, f, map[string]string{"shot.png": "PNG"})
	app := &fakeApp{onNext: stepsOf(runNew), onUpload: func(int) reply {
		time.Sleep(200 * time.Millisecond) // the app stores the files, then answers, after the client gave up
		return reply{201, ""}
	}}
	c := app.client(t)
	c.HTTP.Timeout = 100 * time.Millisecond
	if _, err := f.p.run(context.Background(), c, proj, soloJob(), 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && len(app.uploadsSoFar()) == 0; i++ {
		time.Sleep(10 * time.Millisecond) // let the app's handler record the request
	}
	time.Sleep(100 * time.Millisecond) // a forbidden repeat would arrive at once: the tests' waits are fake
	if ups := app.uploadsSoFar(); len(ups) != 1 || len(ups[0].parts) != 1 {
		t.Errorf("%d uploads, want 1 with one part", len(ups))
	}
	if out := app.lasts()[0].Outcome; out != "finished" {
		t.Errorf("outcome %s", out)
	}
	if names := outboxEntries(t, f, "CSR-1"); len(names) != 0 {
		t.Errorf("outbox holds %v; want it emptied", names)
	}
}

// A turn that did not start sends nothing.
func TestATurnThatDidNotStartSendsNoOutbox(t *testing.T) {
	f := newFixture(t)
	dir := outboxDir(f.p.State, cfg, "CSR-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.png"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"Coder"`, `"Ghost"`, 1))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if out := app.lasts()[0].Outcome; out != "not_started" {
		t.Errorf("outcome %s", out)
	}
	if ups := app.uploadsSoFar(); len(ups) != 0 {
		t.Errorf("uploads %+v; want none", ups)
	}
}

// Tidying an issue drops its outbox folder with its clone.
func TestTidyDeletesAnIssuesOutbox(t *testing.T) {
	f := newFixture(t)
	f.ws.Removes = []error{nil}
	dir := outboxDir(f.p.State, cfg, "CSR-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.p.tidy(context.Background(), proj, []string{"CSR-1"}, []cinderline.HeldItem{{Ref: "CSR-1", Session: "drop"}}, nil)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("outbox folder kept: %v", err)
	}
}
