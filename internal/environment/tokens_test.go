package environment

import (
	"context"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Decision 2026-12-22-connection-sign-in: a turn with a sign-in connection
// opens the token channel into its proxy's container, opens it again when it
// breaks, and ends it before that container goes. The configuration names no
// token. The channel gives a token for the turn's own sign-in connections
// only; one that could not be had is no sign-in that is over.
func TestRunServesTokensToTheProxyOnly(t *testing.T) {
	saved := channelRetry
	t.Cleanup(func() { channelRetry = saved })
	channelRetry = time.Millisecond
	answered := make(chan string)
	d, calls, _ := runner(nil, func(context.Context, io.Writer) error {
		got := strings.Split(<-answered, "\n")
		slices.Sort(got)
		if want := []string{"", `{"id":1,"token":"","signed_out":false}`, `{"id":2,"token":"","signed_out":false}`, `{"id":3,"token":"access-crm-old","signed_out":false}`,
			`{"id":4,"token":"","signed_out":true}`, `{"id":5,"token":"","signed_out":false}`}; !slices.Equal(got, want) {
			t.Errorf("answers %q, want %q", got, want)
		}
		return nil
	})
	opened, ended := 0, false
	d.Pipe = func(ctx context.Context, talk func(io.Reader, io.Writer), argv ...string) error {
		if want := []string{"docker", "exec", "--interactive", "cinderline-CSR-CSR-31-proxy", "/proxy", "tokens"}; !slices.Equal(argv, want) {
			t.Errorf("channel %q, want %q", argv, want)
		}
		if opened++; opened == 1 {
			return errors.New("broke")
		}
		var out strings.Builder
		talk(strings.NewReader(`{"id":1,"connection":"cms","refused":""}
{"id":2,"connection":"another-runs","refused":""}
{"id":3,"connection":"crm","refused":"old"}
{"id":4,"connection":"over","refused":""}
{"id":5,"connection":"down","refused":""}
not an ask
{"id":6,"connection":"crm","refused":""}
`), &out)
		answered <- out.String()
		<-ctx.Done()
		if all := calls(); slices.Contains(all[len(all)-1].Argv, "rm") {
			t.Error("the proxy was removed before the channel ended")
		}
		ended = true
		return ctx.Err()
	}
	s := turn
	s.Gateway = &Gateway{Connections: []Connection{{Name: "cms", URL: "https://cms.example", Credential: "c"}, {Name: "crm", URL: "https://crm.example", SignIn: true}, {Name: "over", SignIn: true}, {Name: "down", SignIn: true}},
		Token: func(_ context.Context, c Connection, refused string) (string, error) {
			switch c.Name {
			case "over":
				return "", ErrSignedOut
			case "down":
				return "", errors.New("sign-in server unreachable")
			}
			return "access-" + c.Name + "-" + refused, nil
		}}
	if _, err := d.Run(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if opened != 2 || !ended {
		t.Errorf("opened %d times, ended with the turn: %v", opened, ended)
	}
	want := `{"name":"crm","url":"https://crm.example","header":"","credential":"","sign_in":true}`
	if env := calls()[3].Env; len(env) != 1 || !strings.Contains(env[0], want) {
		t.Errorf("proxy's environment %q, want %s", env, want)
	}
}

func TestPipeCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	var got []byte
	err := pipeCommand(t.Context(), func(in io.Reader, out io.Writer) {
		_, _ = io.WriteString(out, "ask\n")
		got = make([]byte, 7)
		_, _ = io.ReadFull(in, got)
	}, "sh", "-c", `read l; echo "$l$l"; cat; echo why >&2; exit 3`)
	if string(got) != "askask\n" || err == nil || !strings.HasSuffix(err.Error(), ": why") {
		t.Errorf("read %q, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := pipeCommand(ctx, func(in io.Reader, _ io.Writer) { cancel(); _, _ = io.ReadAll(in) }, "cat"); err == nil {
		t.Error("a cancelled command ended without an error")
	}
}
