package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/ansi"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// chatTimeout is how long the provider may take to answer the check's
// request: a server on the runner's machine may load the model first.
const chatTimeout = 2 * time.Minute

// chatAnswer is what check-provider reads of a chat completion.
type chatAnswer struct {
	Model       string `json:"model"`
	Fingerprint string `json:"system_fingerprint"`
	Provider    string `json:"provider"`
}

// statusError is a provider's answer other than 200 OK, with the message it gave.
type statusError struct {
	code         int
	status, text string
}

func (e statusError) Error() string {
	if e.text == "" {
		return "answered " + e.status
	}
	return "answered " + e.status + ": " + e.text
}

// checkProvider asks a runner's provider, from the runner's own machine,
// which model answers under an id: whether its /models lists the id, and
// the model, fingerprint and provider of one small chat completion (CLR-418).
// A provider with several servers is asked on each, and the one that fails
// is named (decision 2026-12-16-provider-servers). It exits 1 when the
// answer names another id, so a script can use it.
func (c *CLI) checkProvider(args []string) int {
	cfg, rest, code := c.providerFlags("check-provider", "NAME MODEL", args, 2, nil, nil, nil)
	if code != 0 {
		return code
	}
	j, err := providerIndex(cfg, rest[0])
	if err != nil {
		return c.fail(err)
	}
	pr, model := cfg.Providers[j], rest[1]
	if len(pr.Servers()) > 1 {
		return c.checkEachServer(pr, model)
	}
	chk, err := c.checkServer(pr, pr.BaseURL, model)
	if err != nil {
		return c.fail(err)
	}
	if chk.err != nil {
		return c.fail(errors.New(redact.String(chk.err.Error())))
	}
	var b strings.Builder
	line := func(label, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-13s%s\n", label+":", v)
		}
	}
	line("Provider", pr.Name+" at "+pr.BaseURL)
	line("Asked for", model)
	line("Listed", chk.listed)
	answered := chk.id
	if answered == "" {
		answered = "(no model id)"
	}
	line("Answered as", answered)
	line("Fingerprint", chk.fingerprint)
	line("Served by", chk.servedBy)
	line("Took", chk.took)
	same := chk.id == model
	if !same {
		fmt.Fprintf(&b, "The answer names %s, not %s: %s serves another model under that id\n", answered, model, pr.Name)
	}
	io.WriteString(c.Stdout, redact.String(b.String()))
	if !same {
		return 1
	}
	return 0
}

// serverCheck is what check-provider found on one of a provider's servers.
type serverCheck struct {
	listed          string // "yes", "no", or why the models were not fetched
	id, fingerprint string
	servedBy, took  string
	err             error // the completion's failure, phrased for this server
}

// checkServer asks one server of pr: whether its /models lists model, and
// the answer of one small chat completion. The error is a failing read of
// the server's key; the check's own failure is in serverCheck.err.
func (c *CLI) checkServer(pr config.Provider, base, model string) (serverCheck, error) {
	key, _, err := c.Secrets.Get(secrets.Runner, secrets.ServerKey(pr, base)) // registers it with redact
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return serverCheck{}, err
	}
	ctx := context.Background()
	ids, listErr := run.FetchModels(ctx, run.ProviderURL(base, "models"), key)
	listed := "no"
	switch {
	case listErr != nil:
		listed = "unknown, its models were not fetched: " + listErr.Error()
	case slices.Contains(ids, model):
		listed = "yes"
	}
	start := time.Now()
	a, err := askModel(ctx, run.ProviderURL(base, "chat/completions"), key, model)
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		return serverCheck{listed: listed, err: phraseCheckErr(pr, base, key, model, listed, err)}, nil
	}
	return serverCheck{listed: listed, id: a.Model, fingerprint: a.Fingerprint, servedBy: a.Provider, took: took.String()}, nil
}

// checkEachServer checks every server of a provider and prints what each
// found, naming any server that failed and how.
func (c *CLI) checkEachServer(pr config.Provider, model string) int {
	var b strings.Builder
	fmt.Fprintf(&b, "%-13s%s\nAsked for:  %s\n", "Provider:", pr.Name, model)
	failed := false
	for _, s := range pr.Servers() {
		chk, err := c.checkServer(pr, s.BaseURL, model)
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(&b, "\nServer %s\n", s.BaseURL)
		fmt.Fprintf(&b, "  %-13s%s\n", "Listed:", chk.listed)
		if chk.err != nil {
			failed = true
			fmt.Fprintf(&b, "  %-13s%v\n", "Failed:", chk.err)
			continue
		}
		answered := chk.id
		if answered == "" {
			answered = "(no model id)"
		}
		fmt.Fprintf(&b, "  %-13s%s\n", "Answered as:", answered)
		if chk.fingerprint != "" {
			fmt.Fprintf(&b, "  %-13s%s\n", "Fingerprint:", chk.fingerprint)
		}
		if chk.servedBy != "" {
			fmt.Fprintf(&b, "  %-13s%s\n", "Served by:", chk.servedBy)
		}
		fmt.Fprintf(&b, "  %-13s%s\n", "Took:", chk.took)
		if chk.id != model {
			failed = true
			fmt.Fprintf(&b, "  The answer names %s, not %s: %s serves another model under that id\n", answered, model, s.BaseURL)
		}
	}
	io.WriteString(c.Stdout, redact.String(b.String()))
	if failed {
		return 1
	}
	return 0
}

// phraseCheckErr words a completion's failure on one of a provider's
// servers; who names the server when the provider has several.
func phraseCheckErr(pr config.Provider, base, key, model, listed string, err error) error {
	who := pr.Name
	if base != pr.BaseURL {
		who = fmt.Sprintf("%s server %s", pr.Name, base)
	}
	var se statusError
	answered := errors.As(err, &se)
	refused := answered && (se.code == http.StatusUnauthorized || se.code == http.StatusForbidden)
	switch {
	case refused && key == "":
		return fmt.Errorf("%s wants an API key (%v); set it with %s key set %s", who, err, name.Name, keyEntry(pr, base))
	case refused:
		return fmt.Errorf("%s refused its API key (%v); replace it with %s key set %s", who, err, name.Name, keyEntry(pr, base))
	case answered && (se.code == http.StatusNotFound || listed == "no"):
		return fmt.Errorf("%s does not know model %s (%v)", who, model, err)
	default:
		return fmt.Errorf("%s %v", who, err)
	}
}

// keyEntry is the key entry of a server: provider:NAME for the provider's
// first server, and provider:NAME@URL for another (decision
// 2026-12-16-provider-servers).
func keyEntry(pr config.Provider, base string) string {
	if base == pr.BaseURL {
		return "provider:" + pr.Name
	}
	return "provider:" + pr.Name + "@" + base
}

// askModel sends one chat completion of a few tokens, without tools, to url.
func askModel(ctx context.Context, url, key, model string) (chatAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "Say OK."}},
		"max_tokens": 5,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return chatAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return chatAnswer{}, notReachable(url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return chatAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return chatAnswer{}, statusError{resp.StatusCode, resp.Status, errorText(raw)}
	}
	var a chatAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return chatAnswer{}, fmt.Errorf("answered with no chat completion: %w", err)
	}
	return a, nil
}

// notReachable says the provider did not answer, without Go's "Post URL:" prefix.
func notReachable(u string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("is not reachable at %s: %w", u, err)
}

// errorText is the message of an OpenAI-style error body, {"error":
// {"message": ...}} or {"error": "..."}, short and safe to print; "" for none.
func errorText(raw []byte) string {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Error == nil {
		return ""
	}
	var s string
	if json.Unmarshal(e.Error, &s) != nil {
		var m struct {
			Message string `json:"message"`
		}
		json.Unmarshal(e.Error, &m)
		s = m.Message
	}
	s = ansi.Clean(strings.Join(strings.Fields(s), " "), false)
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + "…"
	}
	return s
}
