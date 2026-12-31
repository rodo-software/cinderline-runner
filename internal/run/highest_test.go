package run

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

const askHighest = `"highest_ticket_number":{"id":"7-1242","keys":["CSR","OLD"]}`

// slowSearch is a workspace whose search waits for release.
type slowSearch struct {
	*workspace.Fake
	release chan struct{}
}

func (s slowSearch) HighestTicket(ctx context.Context, base string, keys []string) (int64, error) {
	n, err := s.Fake.HighestTicket(ctx, base, keys)
	<-s.release
	return n, err
}

// searches are the arguments of the workspace's searches.
func searches(ws *workspace.Fake) (out [][]any) {
	for _, c := range ws.Calls() {
		if c.Method == "HighestTicket" {
			out = append(out, c.Args)
		}
	}
	return out
}

// CLR-619: the polls go on while the search runs, and a run in flight with
// it; every answer asks, but one search runs. Its number goes with one poll.
func TestTheHighestTicketNumberIsSearchedBesideTheLoop(t *testing.T) {
	f := newFixture(t)
	f.ws.Highests = fill(5, workspace.HighestReply{Number: 1250})
	ws := slowSearch{f.ws, make(chan struct{})}
	f.p.Workspace = ws
	f.p.Clients["claude"] = &blocking{started: make(chan struct{})}
	app := &fakeApp{onNext: stepsOf(runNew, `{"kind":"stop"}`, `{"kind":"done","session":"paused"}`)}
	var sent []*cinderline.HighestTicketNumber
	started, during, sentAt := false, 0, 0
	runLoop(t, f, app, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		if req.HighestTicketNumber != nil {
			sent, sentAt = append(sent, req.HighestTicketNumber), n
		}
		running := slices.Contains(req.Running, "CSR-1")
		if started && !running {
			t.Errorf("poll %d: the run ended; the search must leave it alone", n)
		}
		switch {
		case !started && req.Idle:
			started = true
			return answer(t, proj, askHighest+","+jobJSON)
		case started && sentAt == 0:
			if during++; during == 3 {
				close(ws.release)
			}
		case sentAt > 0 && n == sentAt+3:
			stop()
		}
		return answer(t, proj, askHighest)
	})
	if want := []*cinderline.HighestTicketNumber{{ID: "7-1242", Number: new(int64(1250))}}; !reflect.DeepEqual(sent, want) || during < 3 {
		t.Errorf("sent %+v after %d polls during the search; want the number once", sent, during)
	}
	if got, want := searches(f.ws), [][]any{{"main", []string{"CSR", "OLD"}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("searches %v, want %v", got, want)
	}
}

// searchLoop is a loop for single polls, with room for a search's answer.
func searchLoop(t *testing.T, f *fixture, app *fakeApp) *loop {
	l := factLoop(t, f, app)
	l.lastUpkeep, l.lastTidy = time.Now(), time.Now()
	l.searchDone = make(chan *cinderline.HighestTicketNumber, 1)
	return l
}

// A failed search is logged, sends nothing and is tried again later, not at
// the next poll. No number is sent as none. A number whose poll failed is
// sent again, unless the app refused that poll.
func TestTheHighestTicketNumberIsTriedAgain(t *testing.T) {
	f := newFixture(t)
	var log strings.Builder
	f.p.Log = slog.New(slog.NewTextHandler(&log, nil))
	f.ws.Highests = []workspace.HighestReply{{Err: errors.New("forge down")}, {}}
	status := 200
	app := &fakeApp{onPoll: func(int, cinderline.PollRequest) reply {
		if status != 200 {
			return reply{status, `{"message":"no"}`}
		}
		return answer(t, proj, askHighest)
	}}
	l := searchLoop(t, f, app)
	l.poll()
	l.highest = <-l.searchDone
	l.searching, l.searched = false, time.Now()
	if l.highest != nil || !strings.Contains(log.String(), "highest ticket number not found") || !strings.Contains(log.String(), "forge down") {
		t.Errorf("found %+v, log %s; want the failure logged", l.highest, log.String())
	}
	l.poll()
	if l.searching {
		t.Error("searched again at the next poll, want later")
	}
	l.searched = time.Now().Add(-searchEvery)
	l.poll()
	if !l.searching {
		t.Fatal("not searched again")
	}
	none := &cinderline.HighestTicketNumber{ID: "7-1242"}
	l.highest = <-l.searchDone
	l.searching, l.searched = false, time.Now()
	if !reflect.DeepEqual(l.highest, none) {
		t.Errorf("found %+v, want none", l.highest)
	}
	for _, s := range []struct {
		status int
		kept   bool
	}{{503, true}, {200, false}, {422, false}} {
		l.highest, status = none, s.status
		l.poll()
		if (l.highest != nil) != s.kept {
			t.Errorf("after a %d still held: %v, want %v", s.status, l.highest != nil, s.kept)
		}
		polls := app.pollsSoFar()
		if got := polls[len(polls)-1].HighestTicketNumber; !reflect.DeepEqual(got, none) {
			t.Errorf("sent %+v, want none", got)
		}
	}
}

// Without the question, in a project without a repository, while Docker is
// not fine and while draining, nothing is searched or sent.
func TestTheHighestTicketNumberIsNotSearched(t *testing.T) {
	for name, tt := range map[string]struct {
		ans   string
		setup func(*testing.T, *fixture, *loop)
	}{
		"not asked":     {"", func(*testing.T, *fixture, *loop) {}},
		"no repository": {askHighest, func(t *testing.T, f *fixture, _ *loop) { noRepository(t, f) }},
		"Docker down": {askHighest, func(_ *testing.T, f *fixture, _ *loop) {
			f.p.Docker = func() (bool, error) { return false, errors.New("down") }
		}},
		"draining": {askHighest, func(_ *testing.T, _ *fixture, l *loop) { l.draining = true }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			app := &fakeApp{onPoll: func(int, cinderline.PollRequest) reply { return answer(t, proj, tt.ans) }}
			l := searchLoop(t, f, app)
			tt.setup(t, f, l)
			l.poll()
			l.poll()
			if l.searching || len(searches(f.ws)) > 0 {
				t.Errorf("searching %v, workspace calls %v; want no search", l.searching, methods(f.ws))
			}
			for _, req := range app.pollsSoFar() {
				if req.HighestTicketNumber != nil {
					t.Errorf("sent %+v, want nothing", req.HighestTicketNumber)
				}
			}
		})
	}
}

// A loop that drains or stops ends only once its search has.
func TestTheLoopEndsAfterItsSearch(t *testing.T) {
	for _, how := range []string{"drain", "stop"} {
		f := newFixture(t)
		f.ws.Highests = fill(2, workspace.HighestReply{Number: 3})
		ws := slowSearch{f.ws, make(chan struct{})}
		f.p.Workspace = ws
		drain := make(chan struct{})
		runLoop(t, f, &fakeApp{}, nil, drain, func(n int, _ cinderline.PollRequest, stop func()) reply {
			if n == 1 {
				if how == "drain" {
					close(drain)
				} else {
					stop()
				}
				time.AfterFunc(50*time.Millisecond, func() { close(ws.release) })
			}
			return answer(t, proj, askHighest)
		})
		select {
		case <-ws.release:
		default:
			t.Errorf("%s: the loop ended before its search", how)
		}
	}
}
