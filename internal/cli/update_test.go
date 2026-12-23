package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// releaseArchive is this OS's release archive (as GoReleaser names it) holding
// the binary with content bin.
func releaseArchive(t *testing.T, bin []byte) (file string, data []byte) {
	t.Helper()
	exe := name.Name
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	var buf bytes.Buffer
	file = name.Name + "_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		file += ".zip"
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(exe)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(bin)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return file, buf.Bytes()
	}
	file += ".tar.gz"
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: exe, Mode: 0o755, Size: int64(len(bin))})
	tw.Write(bin)
	tw.Close()
	gz.Close()
	return file, buf.Bytes()
}

// releaseServer serves a release with bin as its binary and sets the download
// URL to it, as the install scripts' override does. A non-empty sum replaces
// the archive's real checksum.
func releaseServer(t *testing.T, bin []byte, sum string) {
	t.Helper()
	file, data := releaseArchive(t, bin)
	if sum == "" {
		h := sha256.Sum256(data)
		sum = hex.EncodeToString(h[:])
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + file:
			w.Write(data)
		case "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), "other_file.tar.gz")
			fmt.Fprintf(w, "%s  %s\n", sum, file)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv(strings.ToUpper(name.Name)+"_DOWNLOAD_URL", srv.URL)
}

// updateCLI is a CLI whose binary is a file with content "old". The install
// script runs for real against releaseServer's release; the commands for the
// binary it installs go to a fake that answers version with newVersion and
// update --refresh with refreshErr.
func updateCLI(t *testing.T, newVersion string, refreshErr error) (c *CLI, exe string, calls func() [][]string) {
	t.Helper()
	c, _, _ = daemonCLI(t, "")
	exe = filepath.Join(t.TempDir(), name.Name)
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.exe = exe
	c.startService = func(string) (bool, error) { return false, nil } // no service: never touch the real one
	var mu sync.Mutex
	var got [][]string
	c.exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if argv[0] != exe {
			return workspace.RunCommand(ctx, env, argv...) // the install script
		}
		mu.Lock()
		got = append(got, argv)
		mu.Unlock()
		if content(t, exe) == "old" {
			return "", fmt.Errorf("ran the old binary: %q", argv)
		}
		switch strings.Join(argv[1:], " ") {
		case "version":
			return name.Name + " " + newVersion + "\n", nil
		case "update --refresh":
			return "", refreshErr
		}
		return "", fmt.Errorf("unexpected command %q", argv)
	}
	return c, exe, func() [][]string { mu.Lock(); defer mu.Unlock(); return got }
}

func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// CSR-44: a download whose SHA-256 does not match checksums.txt is refused,
// nothing of it runs, and the old binary stays.
func TestUpdateChecksumMismatchKeepsOldBinary(t *testing.T) {
	releaseServer(t, []byte("new"), strings.Repeat("ab", 32))
	c, exe, calls := updateCLI(t, "9.9.9", nil)
	errb := c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 1 {
		t.Fatalf("code %d, want 1; stderr %q", code, errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "checksum") {
		t.Errorf("stderr %q, want it to say the checksum failed", errb.String())
	}
	if got := content(t, exe); got != "old" {
		t.Errorf("binary = %q, want the old one kept", got)
	}
	if n := len(calls()); n != 0 {
		t.Errorf("ran %q from an unverified download", calls())
	}
}

// A failed refresh of the tools volume and image fails the update and says
// why, before the running runner is drained.
func TestUpdateRefreshFailure(t *testing.T) {
	releaseServer(t, []byte("new"), "")
	c, _, _ := updateCLI(t, "9.9.9", errors.New("docker build failed"))
	c.startService = func(string) (bool, error) { t.Error("started the service"); return true, nil }
	errb := c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 1 {
		t.Fatalf("code %d, want 1; stderr %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "docker build failed") {
		t.Errorf("stderr %q, want it to say what failed", errb.String())
	}
}

// CSR-44: the install script replaces the binary where it is, leaving the
// PATH alone, and the new binary itself (its pins and image) refreshes the
// tools and image; no daemon runs, so nothing is drained.
func TestUpdateReplacesBinary(t *testing.T) {
	releaseServer(t, []byte("new"), "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	c, exe, calls := updateCLI(t, "9.9.9", nil)
	out, errb := c.Stdout.(*bytes.Buffer), c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("code %d; stderr %q", code, errb.String())
	}
	if got := content(t, exe); got != "new" {
		t.Errorf("binary = %q, want the new one", got)
	}
	refreshed := false
	for _, argv := range calls() {
		refreshed = refreshed || strings.Join(argv[1:], " ") == "update --refresh"
	}
	if !refreshed {
		t.Errorf("the new binary did not refresh the tools and image: %q", calls())
	}
	if !strings.Contains(out.String(), "9.9.9") {
		t.Errorf("stdout %q, want it to name the new version", out.String())
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) > 2 { // the binary and, on Windows, the renamed old one
		t.Errorf("left behind in the binary's folder: %v", entries)
	}
	if entries, _ := os.ReadDir(home); len(entries) > 0 {
		t.Errorf("the update wrote in the home folder: %v", entries)
	}
}

// CSR-44: when the latest release is the running version, nothing changes,
// whether a daemon runs that version or none runs.
func TestUpdateAlreadyCurrent(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			releaseServer(t, []byte("new"), "")
			c, _, calls := updateCLI(t, "1.2.3", nil) // newCLI's version, and startDaemon's
			c.startService = func(string) (bool, error) { t.Error("started the service"); return true, nil }
			if running {
				saveConfig(t, c)
				startDaemon(t, c)
			}
			out, errb := c.Stdout.(*bytes.Buffer), c.Stderr.(*bytes.Buffer)
			if code := c.Run([]string{"update"}); code != 0 {
				t.Fatalf("code %d; stderr %q", code, errb.String())
			}
			if got, want := out.String(), "Already at 1.2.3\n"; got != want {
				t.Errorf("stdout %q, want %q", got, want)
			}
			for _, argv := range calls() {
				if strings.Join(argv[1:], " ") == "update --refresh" {
					t.Errorf("refreshed although already current: %q", calls())
				}
			}
			if _, err := c.daemon().Status(context.Background()); running && err != nil {
				t.Errorf("the daemon no longer answers: %v", err)
			}
		})
	}
}

// CLR-563: an update whose refresh failed leaves the new binary beside a
// daemon on the old version; the next update, run by that new binary,
// refreshes, drains and restarts.
func TestUpdateFinishesAnEarlierOne(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	releaseServer(t, []byte("new"), "")
	c, exe, _ := updateCLI(t, "9.9.9", nil)
	x, refreshErr, refreshes := c.exec, errors.New("docker is off"), 0
	c.exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		if argv[0] == exe && strings.Join(argv[1:], " ") == "update --refresh" {
			refreshes++
			return "", refreshErr
		}
		return x(ctx, env, argv...)
	}
	var started []string
	c.startService = func(path string) (bool, error) { started = append(started, path); return true, nil }
	saveConfig(t, c)
	done := startDaemon(t, c) // on 1.2.3
	out, errb := c.Stdout.(*bytes.Buffer), c.Stderr.(*bytes.Buffer)

	if code := c.Run([]string{"update"}); code != 1 || !strings.Contains(errb.String(), "docker is off") {
		t.Fatalf("first update: code %d, want 1; stderr %q", code, errb.String())
	}
	c.Version = "9.9.9" // the binary the first one installed

	// Docker still off: it fails again instead of saying all is well.
	errb.Reset()
	if code := c.Run([]string{"update"}); code != 1 || !strings.Contains(errb.String(), "docker is off") {
		t.Fatalf("update with Docker still off: code %d, want 1; stderr %q", code, errb.String())
	}
	if len(started) != 0 {
		t.Fatalf("a failed refresh started the service: %q", started)
	}

	refreshErr, refreshes = nil, 0
	out.Reset()
	errb.Reset()
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("second update: code %d; stderr %q", code, errb.String())
	}
	if refreshes != 1 {
		t.Errorf("refreshed %d times, want once", refreshes)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("daemon.Run = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Error("the daemon was not drained")
	}
	if len(started) != 1 || started[0] != exe {
		t.Errorf("startService calls %q, want one with %q", started, exe)
	}
	if !strings.Contains(out.String(), "from 1.2.3 to 9.9.9") {
		t.Errorf("stdout %q, want it to name the daemon's version and the new one", out.String())
	}
}

// CLR-563: a daemon on the old version that is updating itself (the page's
// button or the automatic update) is left to it: it re-execs with the same
// PID, so waiting for its exit would hang.
func TestUpdateLeavesADaemonThatUpdatesItself(t *testing.T) {
	releaseServer(t, []byte("new"), "")
	c, _, calls := updateCLI(t, "1.2.3", nil) // newCLI's version
	c.startService = func(string) (bool, error) { t.Error("started the service"); return true, nil }
	serve(t, c, localapi.Handlers{Version: "1.2.2", Status: func() []localapi.ProjectStatus { return nil },
		Update: func() string { return "running" }, Drain: func() { t.Error("drained the daemon") }})
	out, errb := c.Stdout.(*bytes.Buffer), c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("code %d; stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "already updating from 1.2.2") {
		t.Errorf("stdout %q, want it to say the runner is updating", out.String())
	}
	for _, argv := range calls() {
		if strings.Join(argv[1:], " ") == "update --refresh" {
			t.Errorf("refreshed beside the daemon's own update: %q", calls())
		}
	}
}

// CSR-44: a running daemon is drained after the binary is replaced, and
// update waits until it has exited.
func TestUpdateDrainsRunningDaemon(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	releaseServer(t, []byte("new"), "")
	c, exe, _ := updateCLI(t, "9.9.9", nil)
	saveConfig(t, c)
	done := startDaemon(t, c)
	errb := c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("code %d; stderr %q", code, errb.String())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon.Run = %v, want nil", err)
		}
	case <-time.After(time.Second): // the socket closes in Run's defers, a moment before Run returns
		t.Fatal("update returned before the daemon exited")
	}
	if got := content(t, exe); got != "new" {
		t.Errorf("binary = %q, want the new one", got)
	}
	// CLR-438: the daemon reports restarting while it drains.
	if b, _ := os.ReadFile(c.Paths.Log); !strings.Contains(string(b), `"msg":"draining","update":true`) {
		t.Errorf("log %s, want a drain for an update", b)
	}
}

// CSR-44: after the drain, update starts the installed service again with the
// new binary (decision 2026-11-07-service-restart: a clean exit is not restarted).
func TestUpdateRestartsServiceAfterDrain(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	releaseServer(t, []byte("new"), "")
	c, exe, _ := updateCLI(t, "9.9.9", nil)
	saveConfig(t, c)
	done := startDaemon(t, c)
	// CSR-109: the socket closes before the daemon's process exits, so update
	// must wait until the daemon's process is gone; here that is "Run returned".
	var asked []int
	exited := false // done is buffered: receive it once and remember
	c.processGone = func(pid int) bool {
		asked = append(asked, pid)
		if !exited {
			select {
			case <-done:
				exited = true
			default:
			}
		}
		return exited
	}
	var started []string
	c.startService = func(path string) (bool, error) {
		if !exited {
			t.Error("service started before the daemon exited")
		}
		started = append(started, path)
		return true, nil
	}
	out, errb := c.Stdout.(*bytes.Buffer), c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("code %d; stderr %q", code, errb.String())
	}
	if len(started) != 1 || started[0] != exe {
		t.Fatalf("startService calls %q, want one with %q", started, exe)
	}
	if len(asked) == 0 || asked[0] != os.Getpid() {
		t.Errorf("processGone asked about %v, want the daemon's pid %d from its status", asked, os.Getpid())
	}
	if !strings.Contains(out.String(), "service") {
		t.Errorf("stdout %q, want it to say the service was started", out.String())
	}
}

// CSR-44: with no daemon running, update leaves the service alone: a runner
// someone stopped stays stopped.
func TestUpdateDoesNotStartServiceWhenNotRunning(t *testing.T) {
	releaseServer(t, []byte("new"), "")
	c, _, _ := updateCLI(t, "9.9.9", nil)
	c.startService = func(string) (bool, error) { t.Error("started the service"); return true, nil }
	if code := c.Run([]string{"update"}); code != 0 {
		t.Fatalf("code %d; stderr %q", code, c.Stderr.(*bytes.Buffer).String())
	}
}

// CSR-44: a failed service start after the update is reported, exit 1; the
// new binary stays.
func TestUpdateServiceStartFailure(t *testing.T) {
	defer func(d time.Duration) { drainPoll = d }(drainPoll)
	drainPoll = 10 * time.Millisecond
	releaseServer(t, []byte("new"), "")
	c, exe, _ := updateCLI(t, "9.9.9", nil)
	saveConfig(t, c)
	startDaemon(t, c)
	c.startService = func(string) (bool, error) { return true, errors.New("launchctl said no") }
	errb := c.Stderr.(*bytes.Buffer)
	if code := c.Run([]string{"update"}); code != 1 {
		t.Fatalf("code %d, want 1; stderr %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "launchctl said no") {
		t.Errorf("stderr %q, want the start error", errb.String())
	}
	if got := content(t, exe); got != "new" {
		t.Errorf("binary = %q, want the new one kept", got)
	}
}
