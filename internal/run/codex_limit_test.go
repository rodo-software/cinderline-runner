package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// codexOn is a project whose Codex runs on account ("": an API key), its
// windows kept in state, where a read of the windows gives w and err; *reads
// counts the reads.
func codexOn(t *testing.T, state, account string, w *client.Windows, err error) (f *fixture, reads *int) {
	f, reads = newFixture(t), new(int)
	place := cinderline.CredentialRunnerSignin
	if account == "" {
		place = cinderline.CredentialRunnerKey
	}
	f.p.Clients = map[string]client.Client{"codex": f.cl}
	f.p.clients = []cinderline.ReportClient{{Name: "codex", State: "ready"}}
	f.p.accounts, f.p.credKinds = map[string]string{"codex": account}, map[string]string{"codex": place}
	f.p.Subscriptions = map[string]*Subscription{"codex": NewSubscription(state, "codex", discard())}
	f.p.codexWindows = func(_ context.Context, cl client.Client) (*client.Windows, error) {
		*reads++
		if cl != f.cl {
			t.Error("the windows of another client than the turn's")
		}
		return w, err
	}
	return f, reads
}

// codexStep runs step with a Codex agent and gives its facts.
func (f *fixture) codexStep(t *testing.T, step string) cinderline.LastStep {
	t.Helper()
	j := soloJob()
	j.Team.Agents[0].Client = "codex"
	app := &fakeApp{onNext: stepsOf(step, `{"kind":"done","session":"paused"}`)}
	if _, err := f.p.run(t.Context(), app.client(t), proj, j, 0); err != nil {
		t.Fatal(err)
	}
	return app.lasts()[0]
}

func failedTurn() client.RunReply {
	return client.RunReply{Result: client.Result{SessionID: "s1", Tail: "output"}, Err: errors.New("exit 1")}
}

// Decision 2026-12-24-codex-limit-hold: a failed Codex turn with a full
// window is a usage_limit, held in every project on that sign-in and in no
// other; of two full windows the one that resets last counts. A later turn
// that finishes ends the hold.
func TestAFailedCodexTurnAtTheLimit(t *testing.T) {
	soon, late := time.Now().Add(time.Hour).Truncate(time.Second), time.Now().Add(72*time.Hour).Truncate(time.Second)
	win := func(u float64, reset time.Time) *client.Window {
		return &client.Window{Utilization: u, ResetsAt: reset}
	}
	for _, tc := range []struct {
		name          string
		w             client.Windows
		limit, window string
		reset         time.Time
	}{
		{"5 hours", client.Windows{FiveHour: win(1, soon), SevenDay: win(0.4, late)}, "session", "five_hour", soon},
		{"week", client.Windows{FiveHour: win(0.4, soon), SevenDay: win(1, late)}, "week", "seven_day", late},
		{"both, the week last", client.Windows{FiveHour: win(1, soon), SevenDay: win(1, late)}, "week", "seven_day", late},
		{"both, the 5 hours last", client.Windows{FiveHour: win(1, late), SevenDay: win(1, soon)}, "session", "five_hour", late},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			f, reads := codexOn(t, state, "runner", &tc.w, nil)
			f.cl.Runs = []client.RunReply{failedTurn(), ok("s2", "Done.")}
			last := f.codexStep(t, runNew)
			if last.Outcome != "usage_limit" || deref(last.Limit) != tc.limit || deref(last.ResetsAt) != tc.reset.UTC().Format(time.RFC3339) || !last.Held ||
				deref(last.Error) != "exit 1" || deref(last.Tail) != "output" || *reads != 1 {
				t.Errorf("last %+v after %d reads", last, *reads)
			}
			other, _ := codexOn(t, state, "runner", nil, nil)
			for _, p := range []*fixture{f, other} {
				if c := p.reported(); c.State != "usage_held" || c.Held == nil || c.Held.Window != tc.window || c.Held.Utilization != 100 || c.Held.Limit != 100 {
					t.Errorf("not held: %+v, %+v", c, c.Held)
				}
			}
			own, _ := codexOn(t, state, "project WEB", nil, nil)
			if c := own.reported(); c.State != "ready" {
				t.Errorf("another sign-in held: %+v", c)
			}
			if _, _, seen := f.p.Subscriptions["codex"].Status(); len(seen) != 1 || seen[0].FiveHour == nil || seen[0].SevenDay == nil {
				t.Errorf("windows not kept: %+v", seen)
			}
			if last := f.codexStep(t, runNew); last.Outcome != "finished" || *reads != 1 {
				t.Errorf("the next turn: %+v after %d reads", last, *reads)
			}
			if c := f.reported(); c.State != "ready" {
				t.Errorf("held after a finished turn: %+v", c)
			}
		})
	}
}

// Every other end stays as it was, sends no held and holds nothing; the
// windows are read only after a failed run turn on a sign-in.
func TestNoCodexLimit(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	full := &client.Windows{FiveHour: &client.Window{Utilization: 1, ResetsAt: soon}}
	end := func(err error) client.RunReply { return client.RunReply{Err: err} }
	for _, tc := range []struct {
		name    string
		account string
		turn    client.RunReply
		w       *client.Windows
		err     error
		outcome string
		reads   int
	}{
		{"below 100%", "runner", failedTurn(), &client.Windows{FiveHour: &client.Window{Utilization: 0.99, ResetsAt: soon}}, nil, "failed", 1},
		{"a reset passed", "runner", failedTurn(), &client.Windows{FiveHour: &client.Window{Utilization: 1, ResetsAt: time.Now().Add(-time.Second)}}, nil, "failed", 1},
		{"unknown windows", "runner", failedTurn(), &client.Windows{}, nil, "failed", 1},
		{"no answer", "runner", failedTurn(), nil, nil, "failed", 1},
		{"a failed read", "runner", failedTurn(), nil, errors.New("no image"), "failed", 1},
		{"an API key", "", failedTurn(), full, nil, "failed", 0},
		{"signed out", "runner", client.RunReply{Result: client.Result{SignedOut: true}, Err: errors.New("401")}, full, nil, "signed_out", 0},
		{"idle", "runner", end(environment.ErrIdle), full, nil, "idle", 0},
		{"time limit", "runner", end(environment.ErrTimeout), full, nil, "time_limit", 0},
		{"finished", "runner", ok("s1", "Done."), full, nil, "finished", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, reads := codexOn(t, t.TempDir(), tc.account, tc.w, tc.err)
			f.cl.Runs = []client.RunReply{tc.turn}
			last := f.codexStep(t, runNew)
			if last.Outcome != tc.outcome || *reads != tc.reads {
				t.Errorf("outcome %s after %d reads, want %s after %d", last.Outcome, *reads, tc.outcome, tc.reads)
			}
			if tc.turn.Err != nil && deref(last.Error) != tc.turn.Err.Error() {
				t.Errorf("error %q, want the turn's own %q", deref(last.Error), tc.turn.Err)
			}
			if b, _ := json.Marshal(last); strings.Contains(string(b), `"held"`) || last.Limit != nil || last.ResetsAt != nil {
				t.Errorf("sent %s", b)
			}
			if c := f.reported(); c.State != "ready" {
				t.Errorf("held: %+v", c)
			}
		})
	}
}

// A read that hangs is given up, and the turn reported as failed.
func TestASlowCodexReadIsGivenUp(t *testing.T) {
	windowsLimit = 10 * time.Millisecond
	t.Cleanup(func() { windowsLimit = time.Minute })
	f, _ := codexOn(t, t.TempDir(), "runner", nil, nil)
	f.p.codexWindows = func(ctx context.Context, _ client.Client) (*client.Windows, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.cl.Runs = []client.RunReply{failedTurn()}
	if last := f.codexStep(t, runNew); last.Outcome != "failed" || deref(last.Error) != "exit 1" {
		t.Errorf("last %+v", last)
	}
}

// A sign-in changed during the turn: the windows read are the new one's and
// say nothing about the turn, which stays failed so that the app's retry
// runs on the new sign-in.
func TestACodexSignInChangedDuringTheTurn(t *testing.T) {
	state := t.TempDir()
	f, _ := codexOn(t, state, "runner", nil, nil)
	f.p.codexWindows = func(context.Context, client.Client) (*client.Windows, error) {
		if err := ForgetWindows(state, "codex", config.Project{}); err != nil {
			t.Error(err)
		}
		return &client.Windows{FiveHour: &client.Window{Utilization: 1, ResetsAt: time.Now().Add(time.Hour)}}, nil
	}
	f.cl.Runs = []client.RunReply{failedTurn()}
	if last := f.codexStep(t, runNew); last.Outcome != "failed" || last.Held {
		t.Errorf("last %+v", last)
	}
	if c := f.reported(); c.State != "ready" {
		t.Errorf("the new sign-in is held: %+v", c)
	}
}

// NewProject's read asks the turn's own sign-in, in one container.
func TestNewProjectReadsCodexWindows(t *testing.T) {
	sec, x, state := credSetup(t, credCase{runnerSignIn: true})
	lists := 0
	exec := func(ctx context.Context, env []string, argv ...string) (string, error) {
		switch line := strings.Join(argv, " "); {
		case strings.Contains(line, ".Server.Arch"):
			return "arm64", nil
		case strings.Contains(line, "ld-musl"):
			return "glibc", nil
		case !slices.Contains(argv, "app-server"):
			return x.exec(ctx, env, argv...)
		}
		lists++
		if !strings.Contains(strings.Join(argv, " "), client.LoginVolume("", "codex")) || !strings.Contains(strings.Join(env, "\n"), "account/rateLimits/read") {
			t.Errorf("argv %q, env %q", argv, env)
		}
		return `{"id":1,"result":{"data":[]}}` + "\n" + `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1765200000}}}}`, nil
	}
	p, err := NewProject(t.Context(), testCfg, nil, sec, state, &environment.Docker{Project: testCfg.ID(), Exec: exec, Log: discard()}, discard())
	if err != nil {
		t.Fatal(err)
	}
	if got := p.accounts["codex"]; got != "runner" {
		t.Fatalf("account %q", got)
	}
	w, err := p.codexWindows(t.Context(), p.Clients["codex"])
	if err != nil || w == nil || w.FiveHour == nil || w.FiveHour.Utilization != 1 || lists != 1 {
		t.Errorf("windows %+v, %v, after %d containers", w, err, lists)
	}
}
