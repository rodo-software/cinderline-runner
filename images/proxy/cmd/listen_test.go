package main

// Acceptance test for CLR-558: both ports are served on the address of the
// run's internal network only, never on the bridge that is the way out.

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// The test runs itself again as the proxy, whose name "proxy" resolves to
// 127.0.0.77 there: the internal network's address. 127.0.0.78 is the bridge's.
func TestBothPortsListenOnTheRunsNetworkOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux, which the container runs, has all of 127.0.0.0/8 on loopback")
	}
	if os.Getenv("PROXY_LISTEN_TEST") == "1" {
		net.DefaultResolver = loopbackResolver(t, 127, 0, 0, 77)
		os.Args = []string{"proxy", "example.com:443"}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "PROXY_LISTEN_TEST=1",
		`PROXY_GATEWAY={"connections":[{"name":"cms","url":"https://cms.example/mcp"}]}`)
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	for _, port := range []string{"3128", "3129"} {
		c, err := net.Dial("tcp", "127.0.0.77:"+port)
		for deadline := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
			c, err = net.Dial("tcp", "127.0.0.77:"+port)
		}
		if err != nil {
			t.Fatalf("port %s on the run's network: %v\n%s", port, err, out)
		}
		c.Close()
		if c, err := net.Dial("tcp", "127.0.0.78:"+port); !errors.Is(err, syscall.ECONNREFUSED) {
			if err == nil {
				c.Close()
			}
			t.Errorf("port %s on another interface: %v, want connection refused", port, err)
		}
	}
}
