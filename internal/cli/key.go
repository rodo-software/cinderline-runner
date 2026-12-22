package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// modelKeys are the model credentials add asks for, in its order, and key
// stores (decision 2026-11-10-model-keys). The kind is secrets.ClientKeys[client].
var modelKeys = []struct{ client, label string }{
	{"claude", "Anthropic API key or `claude setup-token` token"},
	{"opencode", "OpenRouter key"},
	{"codex", "OpenAI API key"},
	{"gemini", "Gemini API key"},
	{"vibe", "Mistral API key"},
}

const keyUsage = "list|set NAME|delete NAME " + projectUsage + " | list | set|delete CLIENT | set|delete provider:NAME[@URL]"

// modelLabel is how output names client n's key, or n when n is no client.
func modelLabel(n string) string {
	for _, m := range modelKeys {
		if m.client == n {
			return m.label + " for " + n
		}
	}
	return n
}

// key lists which secrets a project has, or sets or deletes one: its runner
// token, its git token or a client's model key. Without --project, it does
// so for the runner's model keys (decision
// 2026-11-30-runner-wide-credentials). A new value is read as one line from
// stdin, without echo on a terminal, and never printed. Only a runner token
// is checked, against the instance, as add does.
func (c *CLI) key(args []string) int {
	if len(args) > 0 && args[0] == "list" {
		return c.keyList(args[1:])
	}
	if len(args) < 2 || (args[0] != "set" && args[0] != "delete") {
		c.flags("key", keyUsage).Usage()
		return 2
	}
	if pr, ok := strings.CutPrefix(args[1], "provider:"); ok {
		return c.providerKey(args[0], pr, args[2:])
	}
	if _, ok := secrets.ClientKeys[args[1]]; ok && len(args) == 2 {
		label := modelLabel(args[1]) + " of the runner"
		return c.runnerKey(args[0], args[1], label, label+": ")
	}
	cfg, i, _, code := c.repoFlags("key", keyUsage, args[2:], 0)
	if code != 0 {
		return code
	}
	p, n := cfg.Projects[i], args[1]
	if _, err := manage.KeyKind(n); err != nil {
		return c.fail(err)
	}
	label := modelLabel(n)
	if conn, ok, err := manage.Connection(p, n); ok {
		// Asked before the value is typed: set binds it to the address the
		// app listed last (decision 2026-12-20-connection-credentials).
		if err != nil && args[0] == "set" {
			return c.fail(err)
		}
		what := "credential"
		if conn.SignIn {
			what = "sign-in"
		}
		label = "the " + what + " of connection " + strings.TrimPrefix(n, "connection:")
		if err == nil || conn.SignIn {
			label += " at " + conn.URL
		}
	}
	if args[0] == "delete" {
		if err := manage.DeleteKey(c.Paths, c.Secrets, p, n); err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.Stdout, "Deleted %s of %s\n", label, p.Key)
		c.reload()
		return 0
	}
	v, err := c.secretAsk(label + ": ")
	if err != nil {
		return c.fail(err)
	}
	store, err := manage.SetKey(context.Background(), c.Paths, c.Secrets, c.Version, p, n, v)
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "Stored %s in %s\n", label, c.storeName(store))
	if line := c.accessLine(p, p.ID(), n, "for project "+p.Key, "--project "+p.Key); line != "" {
		fmt.Fprintln(c.Stdout, line)
	}
	c.reload()
	return 0
}

// providerKey sets or deletes the runner-wide key of the runner's provider
// pr (decision 2026-11-17-local-model-providers); it takes no --project.
func (c *CLI) providerKey(verb, pr string, args []string) int {
	cfg, _, code := c.providerFlags("key", keyUsage, args, 0, nil, nil, nil)
	if code != 0 {
		return code
	}
	// pr is NAME, or NAME@URL for one of its servers (decision 2026-12-16-provider-servers).
	n, url, onServer := strings.Cut(pr, "@")
	if _, err := providerIndex(cfg, n); err != nil {
		return c.fail(err)
	}
	at := ""
	if onServer {
		at = " at " + url
	}
	return c.runnerKey(verb, "provider:"+pr, "the key of "+n+at, "API key for "+n+at+": ")
}

// runnerKey sets or deletes the runner's key kind, as manage takes it with
// the zero project: provider:NAME or a client's.
func (c *CLI) runnerKey(verb, kind, label, prompt string) int {
	if verb == "delete" {
		if err := manage.DeleteKey(c.Paths, c.Secrets, config.Project{}, kind); err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.Stdout, "Deleted %s\n", label)
		c.reload()
		return 0
	}
	v, err := c.secretAsk(prompt)
	if err != nil {
		return c.fail(err)
	}
	store, err := manage.SetKey(context.Background(), c.Paths, c.Secrets, c.Version, config.Project{}, kind, v)
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "Stored %s in %s\n", label, c.storeName(store))
	if line := c.accessLine(secrets.Runner, "", kind, "for the runner", ""); line != "" {
		fmt.Fprintln(c.Stdout, line)
	}
	c.reload()
	return 0
}

// keyList prints which of a project's secrets are set and where, or
// without arguments which of the runner's model keys, never a value.
func (c *CLI) keyList(args []string) int {
	var p config.Project // the zero one: the runner's
	if len(args) > 0 {
		cfg, i, _, code := c.repoFlags("key", keyUsage, args, 0)
		if code != 0 {
			return code
		}
		p = cfg.Projects[i]
	}
	ks, err := manage.ListKeys(c.Secrets, p)
	if err != nil {
		return c.fail(err)
	}
	for _, k := range ks {
		conn := strings.HasPrefix(k.Kind, "connection:")
		switch {
		case conn && k.SignIn && k.Set:
			fmt.Fprintf(c.Stdout, "%-13s signed in, in %s\n", k.Kind, c.storeName(k.Store))
		case conn && k.SignIn:
			fmt.Fprintf(c.Stdout, "%-13s not signed in: sign in at the connection in Cinderline\n", k.Kind)
		case k.SignIn:
			fmt.Fprintf(c.Stdout, "%-13s set, in %s: a setup-token token, a sign-in\n", k.Kind, c.storeName(k.Store))
		case k.Set:
			fmt.Fprintf(c.Stdout, "%-13s set, in %s\n", k.Kind, c.storeName(k.Store))
		default:
			fmt.Fprintf(c.Stdout, "%-13s not set\n", k.Kind)
		}
	}
	// The sign-ins, which a client holds beside its key (decision
	// 2026-12-14-key-and-sign-in-at-once); the runner's on its own volume.
	volume := ""
	if p.Key != "" {
		volume = p.ID()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, cl := range client.RunnerLogins {
		state := "not signed in"
		switch signedIn, err := client.LoginExists(ctx, c.exec, volume, cl); {
		case err != nil:
			state = "not known: " + err.Error()
		case signedIn:
			state = "signed in"
		}
		fmt.Fprintf(c.Stdout, "%-13s %s\n", cl+" login", state)
	}
	return 0
}

// secretAsk prints prompt and reads one line from stdin; on a terminal the
// typed value is not echoed.
func (c *CLI) secretAsk(prompt string) (string, error) {
	f, ok := c.Stdin.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return c.lineAsk()(prompt)
	}
	fmt.Fprint(c.Stdout, prompt)
	b, err := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(c.Stdout)
	return strings.TrimSpace(string(b)), err
}

// storeKey stores v as p's secret of kind and says where, never what.
func (c *CLI) storeKey(p config.Project, kind secrets.Kind, label, v string) error {
	store, err := c.Secrets.Set(p, kind, v)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Stored %s in %s\n", label, c.storeName(store))
	return nil
}
