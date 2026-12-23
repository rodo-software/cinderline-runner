package client

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Decision 2026-12-22-own-client-state: a turn with OwnState gets only its
// issue's own folder of the state volume, made before every turn, and the one
// sign-in it runs on, never the project's whole volume. A turn without it,
// also an isolated one of a project without a repository, keeps the volume.
func TestOwnStateMounts(t *testing.T) {
	own := func(client string) []string {
		return []string{"--mount", "type=volume,src=cinderline-CSR-state-" + client + ",dst=/state,volume-subpath=own/CSR-7,volume-nocopy"}
	}
	const claudeFile = ",dst=/state/claude/.credentials.json,volume-subpath=claude/.credentials.json"
	const agyFile = "/agy/.gemini/antigravity-cli/antigravity-oauth-token"
	for _, tt := range []struct {
		name, client, cred string
		runner             bool
		signIn             []string
		links, moves       bool
	}{
		{name: "claude key", client: "claude", cred: "sk-ant-api03-k"},
		{name: "claude sign-in", client: "claude", signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-claude" + claudeFile}},
		{name: "claude runner's sign-in", client: "claude", runner: true, signIn: []string{"--mount", "type=volume,src=cinderline-signin-claude" + claudeFile}},
		{name: "codex key", client: "codex", cred: "sk-oa"},
		{name: "codex sign-in", client: "codex", signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-codex,dst=/signin,volume-subpath=signin"}, links: true, moves: true},
		{name: "codex runner's sign-in", client: "codex", runner: true, signIn: []string{"-v", "cinderline-signin-codex:/signin"}, links: true},
		{name: "agy sign-in", client: "agy", signIn: []string{"--mount", "type=volume,src=cinderline-CSR-state-agy,dst=/state" + agyFile + ",volume-subpath=" + agyFile[1:]}},
		{name: "opencode", client: "opencode", cred: "sk-or"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := &environment.Fake{Runs: make([]environment.RunReply, 3)}
			var made [][]string
			x := func(_ context.Context, _ []string, argv ...string) (string, error) {
				if slices.Contains(argv, "CSR-7") {
					made = append(made, argv)
				}
				return "", nil // so the project has a sign-in, which a key turn hides
			}
			mount := tools.Mount{Args: listMount.Args, Empty: "type=volume,src=tools,volume-subpath=complete,readonly"}
			c := &CLI{Name: tt.client, Project: "CSR", Env: env, Exec: x, Credential: tt.cred, RunnerLogin: tt.runner, Tools: mount}
			for range 2 {
				if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Isolated: true, OwnState: true}); err != nil {
					t.Fatal(err)
				}
			}
			clone := []string{"--mount", "type=volume,src=cinderline-CSR-runs,dst=/runs/CSR-7,volume-subpath=CSR-7,volume-nocopy"}
			s := turnSpec(env.Calls()[0])
			if want := slices.Concat(clone, own(tt.client), tt.signIn, mount.Args); !slices.Equal(s.Mounts, want) {
				t.Errorf("mounts\n got %q\nwant %q", s.Mounts, want)
			}
			if got := slices.ContainsFunc(s.Cmd, func(a string) bool { return strings.Contains(a, "ln -sfn /signin/") }); got != tt.links {
				t.Errorf("links the sign-in: %v, want %v: %q", got, tt.links, s.Cmd)
			}
			if len(made) != 2 {
				t.Fatalf("own folder made %d times for 2 turns: %q", len(made), made)
			}
			if got := strings.Contains(strings.Join(made[0], " "), codexSignInMove); got != tt.moves {
				t.Errorf("moves the project's sign-in: %v, want %v: %q", got, tt.moves, made[0])
			}
			if _, err := c.Run(context.Background(), Turn{Dir: "/runs/CSR-7", Isolated: true}); err != nil {
				t.Fatal(err)
			}
			if m := turnSpec(env.Calls()[2]).Mounts; !slices.Contains(m, StateVolume("CSR", tt.client)+":/state") {
				t.Errorf("a turn without OwnState: mounts %q, want the whole state volume", m)
			}
		})
	}
}

// codexSignInMove in a real shell: a sign-in file moves behind a link that
// reads the same, a second run changes nothing, a new sign-in replaces the
// moved one, and an empty file, a link to the runner's sign-in and no file
// are left as they are. The other Codex shell keeps the link.
func TestCodexSignInMove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs in a Linux container; Windows' sh copies instead of links")
	}
	vol := t.TempDir()
	auth, moved := filepath.Join(vol, "codex/auth.json"), filepath.Join(vol, "signin/codex/auth.json")
	if err := os.Mkdir(filepath.Dir(auth), 0o755); err != nil {
		t.Fatal(err)
	}
	sh := func(script string) {
		t.Helper()
		// chown needs root; the volume is a folder here.
		script = "chown() { :; }; " + strings.ReplaceAll(script, "/s/", vol+"/")
		cmd := exec.Command("sh", "-c", script, "true")
		cmd.Env = append(os.Environ(), "CODEX_HOME="+filepath.Dir(auth))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	write := func(s string) {
		t.Helper()
		_ = os.Remove(auth)
		if err := os.WriteFile(auth, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, want string) {
		t.Helper()
		link, _ := os.Readlink(auth)
		a, _ := os.ReadFile(auth)
		m, _ := os.ReadFile(moved)
		if link != "../signin/codex/auth.json" || string(a) != want || string(m) != want {
			t.Errorf("%s: link %q, reads %q, moved %q; want %q", when, link, a, m, want)
		}
	}

	sh(codexSignInMove)
	if _, err := os.Lstat(auth); !os.IsNotExist(err) {
		t.Errorf("no sign-in: auth.json made (%v)", err)
	}
	write("")
	sh(codexSignInMove)
	if fi, err := os.Lstat(auth); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("empty file: %v, %v; want it left", fi, err)
	}
	_ = os.Remove(auth)
	if err := os.Symlink("/signin/codex/auth.json", auth); err != nil {
		t.Fatal(err)
	}
	sh(codexSignInMove)
	if link, _ := os.Readlink(auth); link != "/signin/codex/auth.json" {
		t.Errorf("link to the runner's sign-in is now %q", link)
	}

	// The link, with no sign-in behind it, is left: ln would fail here.
	old := os.Getenv("PATH")
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/ln", []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+old)
	sh(codexShell(true))
	t.Setenv("PATH", old)

	write("one")
	sh(codexSignInMove)
	check("moved", "one")
	sh(codexSignInMove)
	check("moved twice", "one")
	sh(codexShell(true))
	check("turn on the runner's sign-in", "one")
	write("two")
	sh(codexSignInMove)
	check("signed in again", "two")
}

// The mounts on a real Docker: a turn with its own state sees no other run's
// session and refreshes the project's sign-in through its mount, and a key
// turn's empty file also covers a Codex sign-in that was moved.
func TestDockerOwnState(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	ctx := context.Background()
	project := fmt.Sprintf("CLR516T%d", time.Now().UnixNano())
	docker := func(args ...string) string {
		t.Helper()
		out, err := workspace.RunCommand(ctx, nil, append([]string{"docker"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	for client, shared := range map[string]string{"claude": "claude/projects/-runs-CSR-8/s.jsonl", "codex": "codex/sessions/s.jsonl"} {
		t.Run(client, func(t *testing.T) {
			vol := StateVolume(project, client)
			t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "--force", vol).Run() })
			c := &CLI{Name: client, Project: project, Exec: workspace.RunCommand}
			in := func(mounts []string, script string) string {
				t.Helper()
				return docker(slices.Concat([]string{"run", "--rm", "--network", "none", "--user", workspace.AgentUser}, mounts, []string{"--entrypoint", "sh", workspace.GitImage, "-ec", script})...)
			}
			all := stateMounts(project, client, false)
			if _, err := c.prepareState(ctx); err != nil {
				t.Fatal(err)
			}
			in(all, "mkdir -p /state/"+filepath.Dir(shared)+"; echo secret > /state/"+shared+"; echo one > "+loginFiles[client])
			if err := c.prepareOwnState(ctx, "CSR-7"); err != nil {
				t.Fatal(err)
			}
			own, file := c.ownStateMounts("CSR-7"), loginFiles[client]
			if client == "codex" {
				file = signInPath + "/codex/auth.json"
			}
			if got := in(own, "grep -rl secret /state /signin 2>/dev/null || true; touch /state/mine; cat "+file); got != "one" {
				t.Errorf("own state shows %q, want only the sign-in", got)
			}
			// As each CLI saves a refreshed token (signInMount, codexShell).
			save := "echo two > " + file
			if client == "codex" {
				save = "echo two > /signin/codex/.auth-1; mv /signin/codex/.auth-1 " + file
			}
			in(own, save)
			if got := in(all, "cat "+loginFiles[client]+"; ls /state/own/CSR-7/mine"); got != "two\n/state/own/CSR-7/mine" {
				t.Errorf("the project's volume shows %q, want the refreshed sign-in", got)
			}
			if exists, err := LoginExists(ctx, workspace.RunCommand, project, client); !exists || err != nil {
				t.Errorf("LoginExists = %v, %v", exists, err)
			}
			// A model list sees no file of the volume but the sign-in, and can write
			// its state and the sign-in (decision 2026-12-23-no-agent-state).
			if client == "codex" {
				save = "echo three > /signin/codex/.auth-1; mv /signin/codex/.auth-1 " + file
			} else {
				save = "echo three > " + file
			}
			list := slices.Concat(emptyStateMounts(client), c.ownSignInMount())
			if got := in(list, "grep -rl secret /state /signin 2>/dev/null || true; touch /state/"+client+"/mine; cat "+file+"; "+save); got != "two" {
				t.Errorf("a model list's state shows %q, want only the sign-in", got)
			}
			// login starts empty and saves its sign-in on the volume.
			login := slices.Concat([]string{"run", "--rm", "--network", "none", "--user", workspace.AgentUser}, emptyStateMounts(client), []string{"-v", vol + ":" + signInPath,
				"--entrypoint", "sh", workspace.GitImage, "-c", loginShell(client), "sh", "-c", "cat " + loginFiles[client] + " 2>/dev/null; echo two > " + loginFiles[client]})
			if got := in(all, "cat "+loginFiles[client]); got != "three" {
				t.Errorf("after the model list's refresh the volume shows %q", got)
			}
			if got := docker(login...); got != "" {
				t.Errorf("login starts on a state with %q", got)
			}
			if got := in(all, "cat "+loginFiles[client]); got != "two" {
				t.Errorf("after login the volume shows %q", got)
			}
			docker("run", "--rm", "--network", "none", "-v", vol+":/s", "--entrypoint", "touch", workspace.GitImage, "/s/complete")
			hide := hideLoginMount(client, tools.Mount{Empty: "type=volume,src=" + vol + ",volume-subpath=complete,readonly"})
			if got := in(slices.Concat(all, hide), "cat "+loginFiles[client]+"; if [ -d /state/signin ]; then cat /state/signin/codex/auth.json; fi"); got != "" {
				t.Errorf("a key turn reads the sign-in: %q", got)
			}
			if err := DeleteSession(ctx, workspace.RunCommand, project, "CSR-7", ""); err != nil {
				t.Fatal(err)
			}
			if got := in(all, "ls /state/own; cat /state/"+shared); got != "secret" {
				t.Errorf("after DeleteSession: %q, want the own folder gone and the other session kept", got)
			}
		})
	}
}
