package cli

import (
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

func TestAddStoresModelKeys(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	// Anthropic (too long, re-asked), OpenRouter (skipped), OpenAI, Gemini.
	c, out, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok", strings.Repeat("x", secrets.MaxSecretBytes+1), "sk-ant-1", "", "sk-oai-1", "gem-1"))
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	p := config.Project{Workspace: "default", URL: u, Key: "WEB"}
	for k, want := range map[secrets.Kind]string{
		secrets.AnthropicCredential: "sk-ant-1", secrets.OpenRouterKey: "", secrets.OpenAIKey: "sk-oai-1", secrets.GeminiKey: "gem-1",
	} {
		if v := secret(t, c, p, k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	for _, s := range []string{"Not stored", "OpenRouter key", "Stored Anthropic", "Stored OpenAI API key for codex in the keychain", "Stored Gemini API key for gemini in the keychain", "Added WEB"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String(), "Stored OpenRouter") {
		t.Error("empty OpenRouter answer stored")
	}
	for _, v := range []string{"sk-ant-1", "sk-oai-1", "gem-1"} {
		if strings.Contains(out.String()+errb.String(), v) {
			t.Errorf("output echoes %q", v)
		}
	}
}

// With a runner's key for a client, add's prompt for that client says an
// empty answer uses it, and stores nothing for the project.
func TestAddOffersRunnerKey(t *testing.T) {
	u := instance(t, "WEB", repoURL)
	c, out, errb := newCLI(t, lines(u, goodToken, repoURL, "", "git-tok", "", "", "", ""))
	if _, err := c.Secrets.Set(secrets.Runner, secrets.OpenAIKey, "sk-oai-runner"); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"add"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"OpenAI API key for codex [empty to use the runner's key]: ", "OpenRouter key for opencode [empty to skip]: "} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if v := secret(t, c, config.Project{Workspace: "default", URL: u, Key: "WEB"}, secrets.OpenAIKey); v != "" {
		t.Errorf("the project got %q", v)
	}
}

func TestKeySet(t *testing.T) {
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	api := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "API", Repository: "https://git.example.com/o/api"}

	c, out, errb := newCLI(t, "sk-or-new\n")
	saveConfig(t, c, web, api)
	if _, err := c.Secrets.Set(web, secrets.OpenRouterKey, "sk-or-old"); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"key", "set", "opencode", "--project", "WEB"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if v := secret(t, c, web, secrets.OpenRouterKey); v != "sk-or-new" {
		t.Errorf("WEB openrouter %q, want replaced", v)
	}
	if v := secret(t, c, api, secrets.OpenRouterKey); v != "" {
		t.Errorf("API openrouter %q, want untouched", v)
	}
	if !strings.Contains(out.String(), "Stored OpenRouter key for opencode in the keychain") {
		t.Errorf("stdout %q", out.String())
	}
	if strings.Contains(out.String()+errb.String(), "sk-or") {
		t.Errorf("output echoes the key: %q %q", out.String(), errb.String())
	}

	for client, k := range map[string]secrets.Kind{"claude": secrets.AnthropicCredential, "codex": secrets.OpenAIKey, "gemini": secrets.GeminiKey} {
		c, _, errb := newCLI(t, "v-"+client+"\n")
		saveConfig(t, c, web)
		if code := c.Run([]string{"key", "set", client, "--project", "WEB"}); code != 0 {
			t.Fatalf("%s: code %d, stderr %q", client, code, errb.String())
		}
		if v := secret(t, c, web, k); v != "v-"+client {
			t.Errorf("%s: %s = %q", client, k, v)
		}
	}

	// Failures store nothing.
	for _, tt := range []struct {
		stdin string
		args  []string
		code  int
	}{
		{"x\n", []string{"key"}, 2},
		{"x\n", []string{"key", "set"}, 2},
		{"x\n", []string{"key", "get", "claude", "--project", "WEB"}, 2},
		{"x\n", []string{"key", "set", "git-token"}, 2},
		{"x\n", []string{"key", "set", "claude", "extra"}, 2},
		{"x\n", []string{"key", "set", "claude", "--project", "WEB", "extra"}, 2},
		{"x\n", []string{"key", "set", "aider", "--project", "WEB"}, 1},
		{"x\n", []string{"key", "set", "claude", "--project", "NOPE"}, 1},
		{"x\n", []string{"key", "set", "claude", "--project", "WEB", "-url", "https://b.example.com"}, 1},
		{"", []string{"key", "set", "claude", "--project", "WEB"}, 1},
		{"\n", []string{"key", "set", "claude", "--project", "WEB"}, 1},
	} {
		c, _, errb := newCLI(t, tt.stdin)
		saveConfig(t, c, web)
		if code := c.Run(tt.args); code != tt.code {
			t.Errorf("%v: code %d, want %d, stderr %q", tt.args, code, tt.code, errb.String())
		}
		if v := secret(t, c, web, secrets.AnthropicCredential); v != "" {
			t.Errorf("%v: stored %q", tt.args, v)
		}
	}

	// Two instances with key WEB: -url picks one.
	other := config.Project{Workspace: "default", URL: "https://b.example.com", Key: "WEB", Repository: "https://git.example.com/o/web2"}
	c, _, errb = newCLI(t, "k\n")
	saveConfig(t, c, web, other)
	if code := c.Run([]string{"key", "set", "claude", "--project", "WEB"}); code != 1 || !strings.Contains(errb.String(), "-url") {
		t.Errorf("ambiguous: code %d, stderr %q", code, errb.String())
	}
	c, _, errb = newCLI(t, "k\n")
	saveConfig(t, c, web, other)
	if code := c.Run([]string{"key", "set", "claude", "--project", "WEB", "-url", "https://b.example.com/"}); code != 0 {
		t.Fatalf("with -url: code %d, stderr %q", code, errb.String())
	}
	if secret(t, c, other, secrets.AnthropicCredential) != "k" || secret(t, c, web, secrets.AnthropicCredential) != "" {
		t.Error("stored on the wrong project")
	}
}

// key covers what the removed manage screen did: replace or delete a
// project's runner token, git token or model key. Only a runner token is
// checked, against the instance, and it must be this project's.
func TestKeyRunnerAndGitToken(t *testing.T) {
	u := instanceIn(t, "WEB", repoURL, "acme")
	web := config.Project{Workspace: "acme", URL: u, Key: "WEB", Repository: repoURL}
	run := func(stdin string, args ...string) (int, string) {
		c, out, errb := newCLI(t, stdin)
		saveConfig(t, c, web)
		code := c.Run(args)
		return code, out.String() + errb.String() + "|" + secret(t, c, web, secrets.RunnerToken) + "|" + secret(t, c, web, secrets.GitToken)
	}
	if code, got := run(goodToken+"\n", "key", "set", "runner-token", "--project", "WEB"); code != 0 || !strings.HasSuffix(got, "|"+goodToken+"|") {
		t.Errorf("good runner token: code %d, %q", code, got)
	}
	if code, got := run("wrong\n", "key", "set", "runner-token", "--project", "WEB"); code != 1 || !strings.Contains(got, "rejected") || !strings.HasSuffix(got, "||") {
		t.Errorf("rejected runner token: code %d, %q", code, got)
	}
	// CLR-375: a token in use is explained and the stored one stays.
	c, out, errb := newCLI(t, inUseToken+"\n")
	saveConfig(t, c, web)
	if _, err := c.Secrets.Set(web, secrets.RunnerToken, goodToken); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"key", "set", "runner-token", "--project", "WEB"}); code != 1 || !strings.Contains(out.String()+errb.String(), manage.ErrTokenInUse.Error()) || secret(t, c, web, secrets.RunnerToken) != goodToken {
		t.Errorf("runner token in use: code %d, %q, stored %q", code, out.String()+errb.String(), secret(t, c, web, secrets.RunnerToken))
	}
	if code, got := run("git-new\n", "key", "set", "git-token", "--project", "WEB"); code != 0 || !strings.HasSuffix(got, "||git-new") || strings.Contains(strings.TrimSuffix(got, "git-new"), "git-new") {
		t.Errorf("git token: code %d, %q", code, got)
	}

	// A token of the same key in another workspace is not this project's.
	beta := web
	beta.Workspace = "beta"
	c, _, errb = newCLI(t, goodToken+"\n")
	saveConfig(t, c, beta)
	if code := c.Run([]string{"key", "set", "runner-token", "--project", "WEB"}); code != 1 || !strings.Contains(errb.String(), "workspace acme") {
		t.Errorf("another workspace's token: code %d, stderr %q", code, errb.String())
	}

	c, out, errb = newCLI(t, "")
	saveConfig(t, c, web)
	for _, k := range []secrets.Kind{secrets.GitToken, secrets.OpenRouterKey} {
		if _, err := c.Secrets.Set(web, k, "v"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"git-token", "opencode"} {
		if code := c.Run([]string{"key", "delete", n, "--project", "WEB"}); code != 0 {
			t.Fatalf("delete %s: code %d, stderr %q", n, code, errb.String())
		}
	}
	if secret(t, c, web, secrets.GitToken) != "" || secret(t, c, web, secrets.OpenRouterKey) != "" || !strings.Contains(out.String(), "Deleted git-token of WEB") {
		t.Errorf("delete left a secret or said nothing: %q", out.String())
	}
}

func TestKeyList(t *testing.T) {
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	c, out, errb := newCLI(t, "")
	saveConfig(t, c, web)
	if _, err := c.Secrets.Set(web, secrets.GitToken, "git-secret"); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"key", "list", "--project", "WEB"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"git-token     set, in the keychain", "runner-token  not set", "claude        not set"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String()+errb.String(), "git-secret") {
		t.Error("output shows a secret's value")
	}
}

// Decision 2026-11-30-runner-wide-credentials: without --project, key sets,
// lists and deletes the runner's model key of a client, never printing it.
func TestKeyRunner(t *testing.T) {
	web := config.Project{Workspace: "default", URL: "https://a.example.com", Key: "WEB", Repository: "https://git.example.com/o/web"}
	// No config yet: a runner's key comes before any project.
	c, out, errb := newCLI(t, "sk-ant-runner\n")
	if code := c.Run([]string{"key", "set", "claude"}); code != 0 {
		t.Fatalf("set: code %d, stderr %q", code, errb.String())
	}
	if v := secret(t, c, secrets.Runner, secrets.AnthropicCredential); v != "sk-ant-runner" {
		t.Errorf("the runner's anthropic key = %q", v)
	}
	if v := secret(t, c, web, secrets.AnthropicCredential); v != "" {
		t.Errorf("the project got %q", v)
	}
	if code := c.Run([]string{"key", "list"}); code != 0 {
		t.Fatalf("list: code %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"Stored Anthropic API key or `claude setup-token` token for claude of the runner in the keychain", "claude        set, in the keychain", "codex         not set"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String(), "runner-token") {
		t.Errorf("the runner's list shows a project's token:\n%s", out.String())
	}
	if code := c.Run([]string{"key", "delete", "claude"}); code != 0 {
		t.Fatalf("delete: code %d, stderr %q", code, errb.String())
	}
	if v := secret(t, c, secrets.Runner, secrets.AnthropicCredential); v != "" {
		t.Errorf("left after delete: %q", v)
	}
	if strings.Contains(out.String()+errb.String(), "sk-ant-runner") {
		t.Error("output shows the key")
	}
}
