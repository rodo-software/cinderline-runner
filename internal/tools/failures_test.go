package tools

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
)

// failuresFixture is an aheadFixture whose stable Claude Code is also the
// latest one, and whose latest 2.1.410, when served, has a new model.
func failuresFixture(t *testing.T) *aheadFixture {
	f := newAheadFixture(t)
	f.v.claudeLatest = f.v.claude
	f.lists["2.1.400"], f.lists["2.1.410"] = []string{"a"}, []string{"a", "b"}
	return f
}

// reload gives f a new Updater that shares only what the daemon keeps.
func (f *aheadFixture) reload() {
	u := *f.u
	u.noNew = ""
	f.u = &u
}

// repeated are the reported failures, by client.
func (f *aheadFixture) repeated() map[string]Failure {
	got := map[string]Failure{}
	for _, c := range Clients {
		if fl, ok := f.u.Failures.Repeated(c); ok {
			got[c] = fl
		}
	}
	return got
}

// A CLI's update that failed is reported from the second in a row, also with
// a reload between them, with its reason and the version it stays at, and no
// longer once one works.
func TestFailuresInARow(t *testing.T) {
	boom := errors.New("boom")
	anyErr := errors.New("any") // the error's words are the vendor's or the OS's
	newest := func(client, version string) Failure {
		return Failure{Version: version, Live: Pinned().Version(client), Err: boom}
	}
	all := map[string]Failure{"agy": newest("agy", "1.5.30"), "claude": newest("claude", "2.1.400"), "codex": newest("codex", "0.172.0"),
		"gemini": newest("gemini", "0.71.1"), "opencode": newest("opencode", "1.19.6"), "vibe": newest("vibe", "3.2.1")}
	unsaved := map[string]Failure{}
	for c, fl := range all {
		fl.Err = anyErr
		unsaved[c] = fl
	}
	jump := func(f *aheadFixture) { f.v.claudeLatest = "2.1.410" }
	for _, tc := range []struct {
		name string
		fail func(f *aheadFixture)
		want map[string]Failure
	}{
		{"release not read", func(f *aheadFixture) { f.v.missing = "/gh/" },
			map[string]Failure{"codex": {Live: CodexVersion, Err: anyErr}}},
		{"check failed", func(f *aheadFixture) { f.failOn, f.failed = []string{"2.1.400"}, []string{"codex", "vibe"} },
			map[string]Failure{"codex": {Version: "0.172.0", Live: CodexVersion}, "vibe": {Version: "3.2.1"}}},
		{"check could not run", func(f *aheadFixture) {
			f.u.Check = func(context.Context, Versions) ([]string, error) { return nil, boom }
		}, all},
		{"not saved", func(f *aheadFixture) {
			if err := os.Mkdir(liveFile(f.u.State)+".tmp", 0o700); err != nil {
				t.Fatal(err)
			}
		}, unsaved},
		{"stable not read", func(f *aheadFixture) { f.v.missing = "/claude/stable" },
			map[string]Failure{"claude": {Live: ClaudeVersion, Err: anyErr}}},
		{"latest not read", func(f *aheadFixture) { f.v.missing = "/claude/latest" },
			map[string]Failure{"claude": {Live: "2.1.400", Err: anyErr}}},
		{"latest not listed", func(f *aheadFixture) {
			jump(f)
			f.u.NewModels = func(context.Context, Versions) ([]string, error) { return nil, boom }
		}, map[string]Failure{"claude": {Version: "2.1.410", Live: "2.1.400", Err: boom}}},
		{"latest not checked", func(f *aheadFixture) {
			jump(f)
			f.u.Check = func(_ context.Context, v Versions) ([]string, error) {
				if v.Claude == "2.1.410" {
					return nil, boom
				}
				return nil, nil
			}
		}, map[string]Failure{"claude": {Version: "2.1.410", Live: "2.1.400", Err: boom}}},
		{"latest failed its check", func(f *aheadFixture) {
			jump(f)
			f.failOn, f.failed = []string{"2.1.410"}, []string{"claude"}
		}, map[string]Failure{"claude": {Version: "2.1.410", Live: "2.1.400"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := failuresFixture(t)
			check, list := f.u.Check, f.u.NewModels
			tc.fail(f)
			f.u.update(t.Context())
			if got := f.repeated(); len(got) != 0 {
				t.Fatalf("after one failed update: %+v, want none", got)
			}
			f.reload()
			for range 2 {
				f.u.update(t.Context())
				got := f.repeated()
				if len(got) != len(tc.want) {
					t.Fatalf("repeated %+v, want %+v", got, tc.want)
				}
				for c, want := range tc.want {
					g := got[c]
					if g.Version != want.Version || g.Live != want.Live || (g.Err == nil) != (want.Err == nil) || want.Err == boom && g.Err != boom {
						t.Errorf("%s: %+v, want %+v", c, g, want)
					}
				}
			}
			f.v.missing, f.failOn, f.u.Check, f.u.NewModels = "", nil, check, list
			_ = os.Remove(liveFile(f.u.State) + ".tmp")
			f.u.update(t.Context())
			if got := f.repeated(); len(got) != 0 {
				t.Errorf("after an update that works: %+v, want none:\n%s", got, f.log.String())
			}
		})
	}
}

// Failures that are not in a row are not reported.
func TestFailuresNotInARow(t *testing.T) {
	f := failuresFixture(t)
	for _, missing := range []string{"/gh/", "", "/gh/"} {
		f.v.missing = missing
		f.u.update(t.Context())
	}
	if got := f.repeated(); len(got) != 0 {
		t.Errorf("repeated %+v, want none", got)
	}
}

// A latest that was not asked, one without a new model and a Claude Code held
// ahead of stable are no failed updates.
func TestNoFailedUpdate(t *testing.T) {
	for name, change := range map[string]func(f *aheadFixture){
		"latest not asked": func(f *aheadFixture) {
			f.u.NewModels = func(context.Context, Versions) ([]string, error) { return nil, ErrNotAsked }
		},
		"latest without a new model": func(f *aheadFixture) { f.lists["2.1.410"] = []string{"a"} },
		"held ahead of stable":       func(*aheadFixture) {},
	} {
		t.Run(name, func(t *testing.T) {
			f := failuresFixture(t)
			f.v.claudeLatest = "2.1.410"
			change(f)
			for range 3 {
				f.u.update(t.Context())
			}
			if got := f.repeated(); len(got) != 0 {
				t.Errorf("repeated %+v, want none:\n%s", got, f.log.String())
			}
			if a := loadLive(f.u.State).Ahead; (a != nil) != (name == "held ahead of stable") {
				t.Errorf("ahead %+v", a)
			}
		})
	}
}

// An update that a reload cuts short, or that a bad pin stops, neither adds
// to a row nor ends it.
func TestCutUpdateDoesNotCount(t *testing.T) {
	f := failuresFixture(t)
	f.v.missing = "/gh/"
	f.u.update(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	check := f.u.Check
	// A killed docker command looks like a CLI that failed its check.
	f.v.gemini = "0.72.0"
	f.u.Check = func(context.Context, Versions) ([]string, error) { cancel(); return slices.Clone(Clients), nil }
	f.u.update(ctx)
	f.u.Check, f.u.Pins = check, map[string]string{"agy": "1.5.30"}
	f.u.update(t.Context())
	if got := f.repeated(); len(got) != 0 {
		t.Fatalf("repeated %+v, want none yet", got)
	}
	f.u.Pins = nil
	f.u.update(t.Context())
	if got := f.repeated(); len(got) != 1 || got["codex"].Live != CodexVersion {
		t.Errorf("repeated %+v, want codex alone", got)
	}
}

// The same refusal has the same words at every update, so its report stays
// the same: here a release with nothing for either arch.
func TestRefusalsAreSteady(t *testing.T) {
	hc := serveVendors(t, &vendors{vibe: "3.2.1"})
	native := fakeWheels["native"]
	t.Cleanup(func() { fakeWheels["native"] = native })
	fakeWheels["native"] = []string{"native-2.0-cp314-cp314-win_amd64.whl"}
	codex := Versions{Codex: "0.172.0"} // no hashes
	seen := map[string]bool{}
	for range 30 {
		_, _, err := resolveVibe(t.Context(), hc, "")
		if err == nil {
			t.Fatal("a release without wheels accepted")
		}
		seen[err.Error()], seen[codex.validClient("codex").Error()] = true, true
	}
	if len(seen) != 2 {
		t.Errorf("refusals %v, want one text for each of the two", seen)
	}
}
