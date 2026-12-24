//go:build integration

package run

// The M8 check of plan section 3 (CSR-63): an agent reaches what its run
// needs and nothing else. Real Docker, the real proxy image built from
// images/proxy and the default image as the agent. It needs outbound HTTPS
// to example.com and example.net, and a Docker daemon with its default
// seccomp profile (a daemon set to seccomp unconfined lets unshare through).
// The integration CI job (.forgejo/workflows/integration.yml) runs it with
// the M4 test: -run Integration ./internal/run/.

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// allowlistScript prints "<check>: reached" or "<check>: refused" per line.
// The default environment starts no service beside the proxy, so mysql has
// no name; the proxy lets example.com through and nothing else; a process that ignores the proxy
// variables has no route and no DNS; host.docker.internal is gone (Willem's
// decision on CSR-63, option C); unshare -Urm is refused by the default
// seccomp profile without capabilities (the Cohere case in CSR-63); the host
// has no address on the network, where it would be the .1 next to the
// agent's own, and the network has no IPv6 (CLR-600). $1 is the port of a
// listener on all the host's addresses.
const allowlistScript = `r() { if "$@" >/dev/null 2>&1; then echo reached; else echo refused; fi; }
echo "mysql: $(r getent hosts mysql)"
echo "allowed: $(r curl -sS --fail --max-time 30 https://example.com/)"
echo "blocked: $(r curl -sS --fail --max-time 30 https://example.net/)"
echo "direct: $(r curl -sS --fail --max-time 10 --noproxy '*' https://example.com/)"
echo "host direct: $(r curl -sS --max-time 10 --noproxy '*' http://host.docker.internal/)"
echo "host via proxy: $(r curl -sS --fail --max-time 10 http://host.docker.internal/)"
echo "unshare: $(r unshare -Urm true)"
ip=$(hostname -i)
echo "own address: $(r test -n "$ip")"
echo "host on the network: $(r curl -sS --max-time 10 --noproxy '*' "http://${ip%.*}.1:$1/")"
echo "ipv6: $(r grep -qv ' lo$' /proc/net/if_inet6)"
`

// lockedBuffer is a log written from the stream goroutine and the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestIntegrationAllowlist(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	var logs lockedBuffer
	project := "ITA" + strconv.Itoa(os.Getpid())
	// What a developer's machine may run: a server on all its addresses.
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })}
	go srv.Serve(ln)
	defer srv.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	var (
		mu      sync.Mutex
		refused []string
	)
	env := &environment.Docker{
		Project: project,
		Exec:    workspace.RunCommand,
		Log:     slog.New(slog.NewTextHandler(&logs, nil)),
		Allow:   []string{"example.com:443"},
		Memory:  4 << 30,
		OnRefused: func(_ string, r environment.Refusal) {
			mu.Lock()
			defer mu.Unlock()
			refused = append(refused, r.Host+" "+r.Reason)
		},
	}
	t.Cleanup(func() {
		if err := env.Cleanup(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		t.Log(logs.String())
	})

	// On a network that is only --internal the listener is reachable, else the
	// refusal below proves nothing (CLR-600). Cleanup removes it by its label.
	open := name.Name + "-" + project + "-open"
	docker(t, ctx, "network", "create", "--internal", "--label", workspace.ProjectLabel(project), open)
	if got := docker(t, ctx, "run", "--rm", "--network", open, "busybox:1.37", "sh", "-c",
		`ip=$(hostname -i); wget -q -T 10 -O - "http://${ip%.*}.1:$1/"`, "sh", port); got != "ok" {
		t.Fatalf("the host's listener answered %q on a plain internal network, want ok", got)
	}

	out, err := env.Run(ctx, environment.Spec{
		Issue:   project + "-1",
		Dir:     "/tmp",
		Cmd:     []string{"sh", "-c", allowlistScript, "sh", port},
		Timeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Run = %v\n%s", err, out)
	}
	for _, want := range []string{
		"mysql: refused",
		"allowed: reached",
		"blocked: refused",
		"direct: refused",
		"host direct: refused",
		"host via proxy: refused",
		"unshare: refused",
		"own address: reached",
		"host on the network: refused",
		"ipv6: refused",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("agent output lacks %q:\n%s", want, out)
		}
	}
	mu.Lock()
	got := slices.Clone(refused)
	mu.Unlock()
	// CLR-248: each with the rule that refused it.
	for _, host := range []string{"example.net:443 not_allowed", "host.docker.internal:80 runner_machine"} {
		if !slices.Contains(got, host) {
			t.Errorf("refused hosts = %q, want %s among them", got, host)
		}
		if hp, _, _ := strings.Cut(host, " "); !strings.Contains(logs.String(), "host="+hp) {
			t.Errorf("run log lacks the refused %s", host)
		}
	}
	if slices.ContainsFunc(got, func(h string) bool { return strings.HasPrefix(h, "example.com:443 ") }) {
		t.Errorf("the allowed host was refused: %q", got)
	}
}
