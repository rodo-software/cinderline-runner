// Package scripts tests the one-line installers install.sh and install.ps1
// against a local release served by httptest (CSR-42).
package scripts

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// binary is a fake cinderline: it appends its arguments to $FAKE_CALLS and its
// TMPDIR to $FAKE_CALLS.tmpdir, when FAKE_CALLS is set, and exits with $FAKE_SERVICE_EXIT on service and $FAKE_STATUS_EXIT on
// status, 0 by default.
var binary = []byte(`#!/bin/sh
[ -z "${FAKE_CALLS:-}" ] || { echo "$*" >>"$FAKE_CALLS"; echo "${TMPDIR:-}" >>"$FAKE_CALLS.tmpdir"; }
case "$1" in
service) exit "${FAKE_SERVICE_EXIT:-0}" ;;
status) exit "${FAKE_STATUS_EXIT:-0}" ;;
esac
echo fake cinderline
`)

// release serves an archive for this machine's arch plus checksums.txt: for
// Windows on Windows, else for Linux and macOS, which the tests pretend to be
// with system. With tamper, checksums.txt lists a hash that does not match.
func release(t *testing.T, tamper bool) *httptest.Server {
	t.Helper()
	archive, files := tarGz(t), []string{}
	for _, goos := range []string{"linux", "darwin"} {
		files = append(files, fmt.Sprintf("%s_%s_%s.tar.gz", name.Name, goos, runtime.GOARCH))
	}
	if runtime.GOOS == "windows" {
		archive, files = zipped(t), []string{fmt.Sprintf("%s_%s_%s.zip", name.Name, runtime.GOOS, runtime.GOARCH)}
	}
	sum := sha256.Sum256(archive)
	if tamper {
		sum[0] ^= 0xff
	}
	other := sha256.Sum256([]byte("other"))
	checksums := fmt.Sprintf("%x  %s_plan9_amd64.tar.gz\n", other, name.Name)
	mux := http.NewServeMux()
	for _, file := range files {
		checksums += fmt.Sprintf("%x  %s\n", sum, file)
		mux.HandleFunc("/"+file, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) })
	}
	mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(checksums)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func tarGz(t *testing.T) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []string{"LICENSE", "README.md", name.Name} {
		body := []byte("text\n")
		if f == name.Name {
			body = binary
		}
		if err := tw.WriteHeader(&tar.Header{Name: f, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipped(t *testing.T) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []string{"LICENSE", "README.md", name.Name + ".exe"} {
		w, err := zw.Create(f)
		if err != nil {
			t.Fatal(err)
		}
		body := []byte("text\n")
		if f == name.Name+".exe" {
			body = binary
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var urlEnv = strings.ToUpper(name.Name) + "_DOWNLOAD_URL"

// runSh runs install.sh with HOME in a temporary directory, a PATH without
// ~/.local/bin and SHELL set to zsh; env overrides any of these. It returns
// HOME, output and error.
func runSh(t *testing.T, srv *httptest.Server, env ...string) (string, string, error) {
	t.Helper()
	home := t.TempDir()
	out, err := runShIn(t, home, srv, env...)
	return home, out, err
}

// runShIn is runSh with a given HOME.
func runShIn(t *testing.T, home string, srv *httptest.Server, env ...string) (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	cmd := exec.Command("sh", "install.sh")
	cmd.Env = append(append(os.Environ(), "HOME="+home, urlEnv+"="+srv.URL, "SHELL=/bin/zsh", noModifyEnv+"="), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func installed(home string) string { return filepath.Join(home, ".local", "bin", name.Name) }

func TestInstallShGoodChecksumInstallsIntoLocalBin(t *testing.T) {
	home, out, err := runSh(t, release(t, false))
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(installed(home))
	if err != nil {
		t.Fatalf("binary not installed: %v\n%s", err, out)
	}
	if !bytes.Equal(got, binary) {
		t.Fatalf("installed %q, want %q", got, binary)
	}
	if info, _ := os.Stat(installed(home)); info.Mode()&0o111 == 0 {
		t.Fatalf("installed binary is not executable: %v", info.Mode())
	}
}

// CLR-562: a download that stalls fails instead of hanging, both before the
// answer and halfway through the file. The script's own 60 seconds are cut to 1.
func TestInstallShStalledDownloadFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	script := strings.Replace(string(InstallSh), "--speed-time 60", "--speed-time 1", 1)
	if script == string(InstallSh) {
		t.Fatal("install.sh has no --speed-time 60")
	}
	for desc, body := range map[string]string{"no answer": "", "half the file": "half"} {
		t.Run(desc, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if body != "" {
					w.Header().Set("Content-Length", "1000000")
					_, _ = w.Write([]byte(body))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done() // until curl gives up
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(srv.CloseClientConnections) // first, or Close waits for a curl that hangs
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", script)
			cmd.WaitDelay = time.Second
			cmd.Env = append(os.Environ(), "HOME="+home, urlEnv+"="+srv.URL)
			out, err := cmd.CombinedOutput()
			if err == nil || ctx.Err() != nil {
				t.Fatalf("install.sh = %v, want curl to give up on the stalled download\n%s", err, out)
			}
			if _, err := os.Stat(installed(home)); err == nil {
				t.Error("binary installed from a stalled download")
			}
		})
	}
}

const pathLine = `export PATH="$HOME/.local/bin:$PATH"`

var noModifyEnv = strings.ToUpper(name.Name) + "_NO_MODIFY_PATH"

// files lists every file under home except the installed binary.
func files(t *testing.T, home string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && p != installed(home) {
			got = append(got, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestInstallShAddsPathLineToTheShellsProfile(t *testing.T) {
	bash := ".bashrc"
	if runtime.GOOS == "darwin" {
		bash = ".bash_profile"
	}
	for shell, profile := range map[string]string{"/bin/zsh": ".zshrc", "/usr/local/bin/bash": bash, "/bin/dash": ".profile"} {
		home, out, err := runSh(t, release(t, false), "SHELL="+shell)
		if err != nil {
			t.Fatalf("%s: install.sh failed: %v\n%s", shell, err, out)
		}
		got, err := os.ReadFile(filepath.Join(home, profile))
		if err != nil {
			t.Fatalf("%s: %s not written: %v\n%s", shell, profile, err, out)
		}
		if !strings.Contains(string(got), pathLine+"\n") {
			t.Errorf("%s: %s lacks the PATH line:\n%s", shell, profile, got)
		}
		if !strings.Contains(out, filepath.Join(home, profile)) || !strings.Contains(out, "new terminal") {
			t.Errorf("%s: output does not name %s and a new terminal:\n%s", shell, profile, out)
		}
		if f := files(t, home); len(f) != 1 {
			t.Errorf("%s: files changed %v, want only %s", shell, f, profile)
		}
	}
}

func TestInstallShTwiceAddsPathLineOnce(t *testing.T) {
	srv := release(t, false)
	home, out, err := runSh(t, srv)
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	before, _ := os.ReadFile(filepath.Join(home, ".zshrc"))
	if out, err := runShIn(t, home, srv); err != nil {
		t.Fatalf("second install.sh failed: %v\n%s", err, out)
	}
	after, _ := os.ReadFile(filepath.Join(home, ".zshrc"))
	if !bytes.Equal(before, after) || strings.Count(string(after), pathLine) != 1 {
		t.Fatalf(".zshrc changed by the second run:\n%s\nthen\n%s", before, after)
	}
}

func TestInstallShLeavesProfilesAloneWhenLocalBinOnPath(t *testing.T) {
	home := t.TempDir()
	out, err := runShIn(t, home, release(t, false), "PATH="+filepath.Join(home, ".local", "bin")+":"+os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if f := files(t, home); len(f) != 0 {
		t.Fatalf("files changed %v, want none\n%s", f, out)
	}
	if strings.Contains(out, "Warning") {
		t.Fatalf("warned although ~/.local/bin is on the PATH:\n%s", out)
	}
}

// The opt-out, a shell with a different syntax and a profile that cannot be
// written all leave the profiles alone, print today's warning and exit 0.
func TestInstallShPrintsPathLineWhenItDoesNotEditTheProfile(t *testing.T) {
	for _, tc := range []struct {
		desc string
		env  []string
	}{
		{"opt-out", []string{noModifyEnv + "=1"}},
		{"fish", []string{"SHELL=/usr/bin/fish"}},
		{"tcsh", []string{"SHELL=/bin/tcsh"}},
	} {
		home, out, err := runSh(t, release(t, false), tc.env...)
		if err != nil {
			t.Fatalf("%s: install.sh failed: %v\n%s", tc.desc, err, out)
		}
		if f := files(t, home); len(f) != 0 {
			t.Errorf("%s: files changed %v, want none", tc.desc, f)
		}
		if !strings.Contains(out, "Warning") || !strings.Contains(out, pathLine) {
			t.Errorf("%s: no warning with the PATH line:\n%s", tc.desc, out)
		}
	}
}

func TestInstallShUnwritableProfileWarnsAndSucceeds(t *testing.T) {
	home := t.TempDir()
	// A directory cannot be appended to, even by root.
	if err := os.Mkdir(filepath.Join(home, ".zshrc"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runShIn(t, home, release(t, false))
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Warning") || !strings.Contains(out, pathLine) {
		t.Fatalf("no warning with the PATH line:\n%s", out)
	}
}

func TestInstallShTamperedChecksumRefuses(t *testing.T) {
	home, out, err := runSh(t, release(t, true))
	if err == nil {
		t.Fatalf("install.sh succeeded with a tampered checksum:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "checksum") {
		t.Fatalf("refusal does not mention the checksum:\n%s", out)
	}
	if _, err := os.Stat(installed(home)); err == nil {
		t.Fatal("binary installed despite checksum mismatch")
	}
}

// runPs runs install.ps1 with LOCALAPPDATA in a temporary directory. It
// returns the install path, output and error.
func runPs(t *testing.T, srv *httptest.Server, extra ...string) (string, string, error) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("install.ps1 runs on Windows with PowerShell") // macOS runners have powershell too, but the script reads Windows-only variables
	}
	ps, err := exec.LookPath("powershell")
	if err != nil {
		if ps, err = exec.LookPath("pwsh"); err != nil {
			t.Skip("install.ps1 runs on Windows with PowerShell")
		}
	}
	local := t.TempDir()
	// pwsh's PSModulePath stops Windows PowerShell 5.1 from finding Get-FileHash.
	env := make([]string, 0, len(os.Environ()))
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		if strings.EqualFold(key, "PSModulePath") {
			continue
		}
		env = append(env, e)
	}
	// The opt-out keeps the test from adding a temporary folder to the
	// machine's real user PATH.
	env = append(env, "LOCALAPPDATA="+local, urlEnv+"="+srv.URL, noModifyEnv+"=1")
	cmd := exec.Command(ps, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "install.ps1")
	cmd.Env = append(env, extra...)
	out, err := cmd.CombinedOutput()
	return filepath.Join(local, "Programs", name.Name, name.Name+".exe"), string(out), err
}

func TestInstallPs1GoodChecksumInstallsIntoLocalAppData(t *testing.T) {
	path, out, err := runPs(t, release(t, false))
	if err != nil {
		t.Fatalf("install.ps1 failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("binary not installed: %v\n%s", err, out)
	}
	if !bytes.Equal(got, binary) {
		t.Fatalf("installed %q, want %q", got, binary)
	}
}

func TestInstallPs1TamperedChecksumRefuses(t *testing.T) {
	path, out, err := runPs(t, release(t, true))
	if err == nil {
		t.Fatalf("install.ps1 succeeded with a tampered checksum:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "checksum") {
		t.Fatalf("refusal does not mention the checksum:\n%s", out)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("binary installed despite checksum mismatch")
	}
}

var installDirEnv = strings.ToUpper(name.Name) + "_INSTALL_DIR"

// `update` runs the installer with the folder of the binary it replaces:
// the binary goes there and the PATH is left alone.
func TestInstallShInstallDirReplacesThereAndLeavesThePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name.Name), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	home, out, err := runSh(t, release(t, false), installDirEnv+"="+dir)
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, name.Name)); !bytes.Equal(got, binary) {
		t.Fatalf("installed %q, want %q", got, binary)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("wrote in the home folder: %v\n%s", entries, out)
	}
	if strings.Contains(out, "PATH") {
		t.Errorf("output speaks of the PATH:\n%s", out)
	}
}

// TestHelperSleep is not a test: TestInstallPs1ReplacesRunningExecutable
// starts a copy of the test binary with this env var set, to have a running
// executable.
func TestHelperSleep(t *testing.T) {
	if os.Getenv("INSTALL_HELPER_SLEEP") == "" {
		t.Skip("helper process only")
	}
	time.Sleep(30 * time.Second)
}

// CSR-44: Windows cannot overwrite a running .exe, and `update` runs the
// installer from the one it replaces.
func TestInstallPs1ReplacesRunningExecutable(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("install.ps1 runs on Windows with PowerShell")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, name.Name+".exe")
	if err := os.WriteFile(exe, bin, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperSleep$")
	cmd.Env = append(os.Environ(), "INSTALL_HELPER_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	time.Sleep(200 * time.Millisecond) // let the OS map it

	if _, out, err := runPs(t, release(t, false), installDirEnv+"="+dir); err != nil {
		t.Fatalf("install.ps1 failed: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, binary) {
		t.Fatalf("installed %q, want %q", got, binary)
	}
}

// The installers download <name>_<os>_<arch>.<ext> from the latest release,
// so the release must name its archives and binary that way.
func TestGoReleaserNamesArchivesForTheInstallers(t *testing.T) {
	cfg, err := os.ReadFile(filepath.Join("..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"project_name: " + name.Name,
		`name_template: "{{ .ProjectName }}_{{ .Os }}_{{ .Arch }}"`,
	} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf(".goreleaser.yaml lacks %q", want)
		}
	}
}

// system returns env for install.sh that makes `uname -s` print sys, here
// Darwin or Linux, and has the fake binary record its calls in the returned
// file; `uname -m` stays this machine's.
func system(t *testing.T, sys string) ([]string, string) {
	t.Helper()
	real, err := exec.LookPath("uname")
	if err != nil {
		t.Skip("no uname")
	}
	dir := t.TempDir()
	fake := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = -s ] && echo %s && exit 0\nexec %q \"$@\"\n", sys, real)
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "FAKE_CALLS=" + calls}, calls
}

func calls(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// CLR-330: on macOS the line installs the service and opens the page, by the
// binary's full path, once the runner answers; a second run ends the same way.
func TestInstallShOnMacInstallsTheServiceAndOpensThePage(t *testing.T) {
	env, file := system(t, "Darwin")
	srv := release(t, false)
	home := t.TempDir()
	for run := 1; run <= 2; run++ {
		out, err := runShIn(t, home, srv, env...)
		if err != nil {
			t.Fatalf("run %d: install.sh failed: %v\n%s", run, err, out)
		}
		if want := strings.Repeat("service install\nstatus\nweb\n", run); calls(t, file) != want {
			t.Fatalf("run %d: calls %q, want %q\n%s", run, calls(t, file), want, out)
		}
		for _, want := range []string{"Installed " + name.Name + " to " + installed(home), "opened in your browser", "new terminal", "gh attestation verify"} {
			if !strings.Contains(out, want) {
				t.Errorf("run %d: output lacks %q:\n%s", run, want, out)
			}
		}
	}
}

// Linux, and `update` on any system, leave the service and the browser alone.
func TestInstallShLeavesTheServiceAloneOnLinuxAndUnderUpdate(t *testing.T) {
	for _, tc := range []struct {
		desc, sys string
		env       []string
	}{
		{"linux", "Linux", nil},
		{"update", "Darwin", []string{installDirEnv + "=" + t.TempDir()}},
	} {
		env, file := system(t, tc.sys)
		_, out, err := runSh(t, release(t, false), append(env, tc.env...)...)
		if err != nil {
			t.Fatalf("%s: install.sh failed: %v\n%s", tc.desc, err, out)
		}
		if got := calls(t, file); got != "" {
			t.Errorf("%s: called the binary with %q", tc.desc, got)
		}
	}
}

// CLR-519: on macOS the binary looks for an older daemon's socket under TMPDIR, so
// the script must hand it the caller's, not a folder of its own.
func TestInstallShOnMacKeepsTheCallersTmpdir(t *testing.T) {
	env, file := system(t, "Darwin")
	tmp := t.TempDir()
	_, out, err := runSh(t, release(t, false), append(env, "TMPDIR="+tmp)...)
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	// One line each for service install, status and web.
	if got, want := calls(t, file+".tmpdir"), strings.Repeat(tmp+"\n", 3); got != want {
		t.Fatalf("the binary ran with TMPDIR %q, want %q\n%s", got, want, out)
	}
}

// A failed service install, or a runner that does not answer in time, leaves
// the binary installed, says what to type and exits 0.
func TestInstallShOnMacSaysWhatToTypeWhenThePageCannotOpen(t *testing.T) {
	for _, tc := range []struct {
		desc, env, calls, say string
	}{
		{"service fails", "FAKE_SERVICE_EXIT=1", "service install\n", name.Name + " service install"},
		{"no answer", "FAKE_STATUS_EXIT=1", "service install\n" + strings.Repeat("status\n", 11), name.Name + " web"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel() // the runner that does not answer takes the script's 10 seconds
			env, file := system(t, "Darwin")
			home, out, err := runSh(t, release(t, false), append(env, tc.env)...)
			if err != nil {
				t.Fatalf("install.sh failed: %v\n%s", err, out)
			}
			if got := calls(t, file); got != tc.calls {
				t.Errorf("calls %q, want %q", got, tc.calls)
			}
			if !strings.Contains(out, tc.say) || strings.Contains(out, "opened in your browser") {
				t.Errorf("output does not say to type %q, or says the page opened:\n%s", tc.say, out)
			}
			if _, err := os.Stat(installed(home)); err != nil {
				t.Errorf("binary not installed: %v", err)
			}
		})
	}
}

// A shell whose profile the script does not edit leaves the PATH warning, and
// the page still opens, with no claim that a new terminal knows the command.
func TestInstallShOnMacWithoutPathLineSaysSo(t *testing.T) {
	env, _ := system(t, "Darwin")
	_, out, err := runSh(t, release(t, false), append(env, "SHELL=/usr/bin/fish")...)
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Warning") || !strings.Contains(out, "opened in your browser") || strings.Contains(out, "new terminal knows") {
		t.Fatalf("want the PATH warning, the page opened, and no new-terminal line:\n%s", out)
	}
}
