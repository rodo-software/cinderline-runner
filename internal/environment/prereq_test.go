package environment

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/text"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

var (
	versionArgv = "docker version --format {{.Server.Version}}"
	dfArgv      = "docker run --rm --network none --entrypoint df " + workspace.GitImage + " -Pk /"
)

// dfOut is df -Pk output with avail KiB available.
func dfOut(avail int) string {
	return fmt.Sprintf("Filesystem     1024-blocks      Used Available Capacity Mounted on\noverlay          61202244  20414012  %d      36%% /\n", avail)
}

// prereqDocker answers versionArgv with version ("" means 27.3.1) or
// versionErr, and dfArgv with df; it records every call.
type prereqDocker struct {
	calls      []string
	versionErr error
	version    string
	df         string
}

func (s *prereqDocker) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	a := strings.Join(argv, " ")
	s.calls = append(s.calls, a)
	switch a {
	case versionArgv:
		if s.versionErr != nil {
			return "", s.versionErr
		}
		if s.version != "" {
			return s.version + "\n", nil
		}
		return "27.3.1\n", nil
	case dfArgv:
		return s.df, nil
	}
	return "", fmt.Errorf("unexpected docker call: %s", a)
}

// check is CheckDocker's state and sentence.
func check(d *prereqDocker) (string, string) {
	state, why := CheckDocker(context.Background(), d.exec)
	if why == nil {
		return state, ""
	}
	return state, why.Error()
}

func TestCheckDockerFine(t *testing.T) {
	d := &prereqDocker{df: dfOut(6 << 20)}
	if state, sentence := check(d); state != DockerFine || sentence != "" {
		t.Fatalf("= %s, %q; want fine without a sentence", state, sentence)
	}
	if want := []string{versionArgv, dfArgv}; strings.Join(d.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %q, want %q", d.calls, want)
	}
}

// An engine before 26.0 cannot mount only an issue's own clone
// (volume-subpath, CLR-207), and before the fix for CVE-2024-29018 leaks DNS
// from the agents' internal network, so it is refused (decision
// 2026-11-19-docker-26).
func TestCheckDockerRefusesAnEngineBefore26(t *testing.T) {
	for v, ok := range map[string]bool{
		"20.10.24": false, "23.0.11": false, "24.0.9": false, "25.0.5": false, "25.0.99": false,
		"26.0.0": true, "26.1": true, "27.3.1": true, "28.0.0-rc.1": true, "29.0.1+dfsg1": true, "20.10.24+dfsg1": false, "dev": false,
	} {
		d := &prereqDocker{version: v, df: dfOut(40 << 20)}
		state, sentence := check(d)
		if ok && state != DockerFine || !ok && (state != DockerTooOld || !strings.Contains(sentence, "26.0 or later") || len(d.calls) != 1) {
			t.Errorf("engine %s: %s, %q after %q; want ok = %v", v, state, sentence, d.calls, ok)
		}
	}
}

func TestCheckDockerNotOnPath(t *testing.T) {
	d := &prereqDocker{versionErr: fmt.Errorf("docker version: %w", &exec.Error{Name: "docker", Err: exec.ErrNotFound})}
	state, sentence := check(d)
	if state != DockerNotInstalled || !strings.Contains(sentence, "not on PATH") || !strings.Contains(sentence, "https://docs.docker.com/get-docker/") {
		t.Fatalf("= %s, %q; want not installed with the install link", state, sentence)
	}
	if len(d.calls) != 1 {
		t.Fatalf("calls = %q, want only docker version", d.calls)
	}
}

func TestCheckDockerNotRunning(t *testing.T) {
	d := &prereqDocker{versionErr: errors.New("docker version: exit status 1\nCannot connect to the Docker daemon at unix:///var/run/docker.sock")}
	state, sentence := check(d)
	if state != DockerNotRunning || sentence != dockerDown(runtime.GOOS).Error() {
		t.Fatalf("= %s, %q; want not running with %q", state, sentence, dockerDown(runtime.GOOS))
	}
	if len(d.calls) != 1 {
		t.Fatalf("calls = %q, want only docker version", d.calls)
	}
}

func TestDockerDownPerOS(t *testing.T) {
	for goos, want := range map[string]string{
		"darwin":  "Docker Desktop is not running: start it and wait until it says it is running",
		"windows": "Docker Desktop is not running",
		"linux":   "systemctl",
	} {
		if h := dockerDown(goos).Error(); !strings.Contains(h, want) {
			t.Errorf("dockerDown(%q) = %q, want it to hold %q", goos, h, want)
		}
	}
}

func TestCheckDockerLowDisk(t *testing.T) {
	for avail, want := range map[int]string{1 << 20: "1.0 GB", 0: "0.0 GB"} {
		state, sentence := check(&prereqDocker{df: dfOut(avail)})
		if state != DockerLowDisk || !strings.Contains(sentence, want) || !strings.Contains(sentence, "5 GB") {
			t.Errorf("df %d KiB: %s, %q; want low disk, %s free against the 5 GB needed", avail, state, sentence, want)
		}
	}
	if minFree != 5<<30 {
		t.Fatalf("minFree = %d, want 5 GiB", minFree)
	}
}

func TestCheckDockerUnreadableDf(t *testing.T) {
	if state, sentence := check(&prereqDocker{df: "garbage\n"}); state != DockerUnchecked || sentence == "" {
		t.Fatalf("= %s, %q; want unchecked with a sentence", state, sentence)
	}
}

// Each sentence goes with its code and values, as the contract lists them
// (decision 2026-12-01-runner-text-codes, CL-590).
func TestCheckDockerCodes(t *testing.T) {
	down := "docker_daemon_not_running"
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		down = "docker_desktop_not_running"
	}
	for _, tc := range []struct {
		d      *prereqDocker
		code   string
		values text.Values
	}{
		{&prereqDocker{versionErr: &exec.Error{Name: "docker", Err: exec.ErrNotFound}}, "docker_not_installed", nil},
		{&prereqDocker{versionErr: errors.New("exit status 1")}, down, nil},
		{&prereqDocker{version: "25.0.5"}, "docker_too_old", text.Values{"engine": "25.0.5"}},
		{&prereqDocker{df: dfOut(3355443)}, "docker_low_disk", text.Values{"free": "3.2"}},
		{&prereqDocker{df: "garbage\n"}, "docker_unchecked", nil},
	} {
		_, why := CheckDocker(context.Background(), tc.d.exec)
		c := text.Of(why)
		if c.Code != tc.code || tc.values != nil && !reflect.DeepEqual(c.Values, tc.values) {
			t.Errorf("%q: code %q %v, want %q %v", why, c.Code, c.Values, tc.code, tc.values)
		}
	}
	if c := text.Of(StartFailed(errors.New("exit status 1\n"))); c.Code != "docker_start_failed" || c.Values["error"] != "exit status 1" {
		t.Errorf("StartFailed: %+v", c)
	}
}

// starter answers StartDocker's commands: ok are those that succeed, context is what docker context show prints.
type starter struct {
	ok      map[string]bool
	context string
	calls   []string
}

func (s *starter) exec(_ context.Context, _ []string, argv ...string) (string, error) {
	a := strings.Join(argv, " ")
	s.calls = append(s.calls, a)
	if a == "docker context show" {
		return s.context + "\n", nil
	}
	if s.ok[a] {
		return "", nil
	}
	return "", errors.New(a + ": exit status 1")
}

// Decision 2026-12-04-docker-watched: Docker Desktop and Linux rootless
// Docker are started; system Docker, which needs sudo, Colima, OrbStack and
// the rest are not.
func TestStartDocker(t *testing.T) {
	const (
		desktop    = "docker desktop start --detach"
		hasDesktop = "systemctl --user cat docker-desktop.service"
		rootless   = "systemctl --user cat docker.service"
		open       = "open -g -a Docker"
	)
	for _, tc := range []struct {
		name, goos, context string
		ok                  []string
		tried               bool
		err                 string // "" none
		last                string // the start command run last
	}{
		{"linux system Docker", "linux", "", nil, false, "", rootless},
		{"linux rootless", "linux", "", []string{rootless, "systemctl --user start docker"}, true, "", "systemctl --user start docker"},
		{"linux rootless that fails", "linux", "", []string{rootless}, true, "systemctl --user start docker", "systemctl --user start docker"},
		{"linux Docker Desktop", "linux", "", []string{hasDesktop, desktop}, true, "", desktop},
		{"mac Docker Desktop", "darwin", "desktop-linux", []string{desktop}, true, "", desktop},
		{"mac Docker Desktop before 4.37", "darwin", "default", []string{open}, true, "", open},
		{"mac without Docker Desktop", "darwin", "default", nil, true, open, open},
		{"mac Colima", "darwin", "colima", []string{desktop, open}, false, "", "docker context show"},
		{"mac OrbStack", "darwin", "orbstack", []string{desktop, open}, false, "", "docker context show"},
		{"windows Docker Desktop", "windows", "desktop-linux", []string{desktop}, true, "", desktop},
		{"windows without docker desktop start", "windows", "desktop-linux", nil, true, desktop, desktop},
		{"freebsd", "freebsd", "", []string{desktop}, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &starter{ok: map[string]bool{}, context: tc.context}
			for _, a := range tc.ok {
				s.ok[a] = true
			}
			tried, err := StartDocker(context.Background(), s.exec, tc.goos)
			last := ""
			if len(s.calls) > 0 {
				last = s.calls[len(s.calls)-1]
			}
			if tried != tc.tried || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) || last != tc.last {
				t.Errorf("= %v, %v after %q; want %v, %q, last %q", tried, err, s.calls, tc.tried, tc.err, tc.last)
			}
		})
	}
}
