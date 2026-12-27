package manage

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// A move writes config.json and nothing else, so a crash leaves the old or
// the new address, and everything kept for the project is found under either.
// The other projects at the old address stay. A second move keeps the names.
func TestMoveProject(t *testing.T) {
	keyring.MockInit()
	p := twoWEBs(t)
	p.State = filepath.Join(p.Dir, "state")
	sec := secrets.New(p.State)
	old := load(t, p).Projects[0]
	conn := config.Connection{Name: "cms", URL: "https://cms.example/mcp", SignIn: true}
	for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
		if _, err := sec.Set(old, k, "value of "+string(k)); err != nil {
			t.Fatal(err)
		}
	}
	if err := sec.SetSignIn(old, conn, secrets.SignIn{AccessToken: "access-0123456789"}); err != nil {
		t.Fatal(err)
	}
	files := func() string {
		var out strings.Builder
		_ = filepath.WalkDir(p.Dir, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() && path != p.File && path != p.File+".lock" {
				b, _ := os.ReadFile(path)
				out.WriteString(path + "\n" + string(b) + "\n")
			}
			return nil
		})
		return out.String()
	}
	was := files()
	from, first, second := "https://a.example.com", "https://b2.cinderline.dev", "https://c.cinderline.dev"
	for _, step := range [][2]string{{from, first}, {from, first}, {first, second}} { // the second: again after a failed reload
		if err := MoveProject(p, old.ID(), step[0], step[1]); err != nil {
			t.Fatal(err)
		}
		ps := load(t, p).Projects
		now := ps[0]
		if now.URL != step[1] || now.StoredAt() != from || now.ID() != old.ID() || now.Moved == nil || now.Moved.From != step[0] || now.Moved.To != step[1] || now.Moved.At.IsZero() {
			t.Fatalf("moved to %+v", now)
		}
		if ps[1].URL != "https://b.example.com" || ps[2].URL != from || ps[2].Moved != nil {
			t.Errorf("other projects changed: %+v", ps[1:])
		}
		if files() != was {
			t.Error("the move wrote more than config.json")
		}
		for _, k := range []secrets.Kind{secrets.RunnerToken, secrets.GitToken} {
			if v, _, err := sec.Get(now, k); err != nil || v != "value of "+string(k) {
				t.Errorf("%s after the move: %q, %v", k, v, err)
			}
		}
		if v, _, err := sec.SignIn(now, conn); err != nil || v.AccessToken != "access-0123456789" {
			t.Errorf("sign-in after the move: %+v, %v", v, err)
		}
		if run.OutboxFile(p.State, now) != run.OutboxFile(p.State, old) || run.PausedDir(p.State, now) != run.PausedDir(p.State, old) {
			t.Error("the outbox or the notes have another name")
		}
	}

	refused(t, "a project that is elsewhere by now", MoveProject(p, old.ID(), from, "https://d.cinderline.dev"), "is at "+second)
	refused(t, "a project that is gone", MoveProject(p, "GONE", from, first), "no project GONE")
}
