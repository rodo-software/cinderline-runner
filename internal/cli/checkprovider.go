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
// It exits 1 when the answer names another id, so a script can use it.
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
	key, _, err := c.Secrets.Get(secrets.Runner, secrets.ProviderKey(pr.Name)) // registers it with redact
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return c.fail(err)
	}
	ctx := context.Background()
	ids, listErr := run.FetchModels(ctx, run.ProviderURL(pr.BaseURL, "models"), key)
	listed := "no"
	switch {
	case listErr != nil:
		listed = "unknown, its models were not fetched: " + listErr.Error()
	case slices.Contains(ids, model):
		listed = "yes"
	}
	start := time.Now()
	a, err := askModel(ctx, run.ProviderURL(pr.BaseURL, "chat/completions"), key, model)
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		var se statusError
		answered := errors.As(err, &se)
		refused := answered && (se.code == http.StatusUnauthorized || se.code == http.StatusForbidden)
		switch {
		case refused && key == "":
			err = fmt.Errorf("%s wants an API key (%v); set it with %s key set provider:%s", pr.Name, err, name.Name, pr.Name)
		case refused:
			err = fmt.Errorf("%s refused its API key (%v); replace it with %s key set provider:%s", pr.Name, err, name.Name, pr.Name)
		case answered && (se.code == http.StatusNotFound || listed == "no"):
			err = fmt.Errorf("%s does not know model %s (%v)", pr.Name, model, err)
		default:
			err = fmt.Errorf("%s %v", pr.Name, err)
		}
		return c.fail(errors.New(redact.String(err.Error())))
	}
	var b strings.Builder
	line := func(label, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-13s%s\n", label+":", v)
		}
	}
	line("Provider", pr.Name+" at "+pr.BaseURL)
	line("Asked for", model)
	line("Listed", listed)
	answered := a.Model
	if answered == "" {
		answered = "(no model id)"
	}
	line("Answered as", answered)
	line("Fingerprint", a.Fingerprint)
	line("Served by", a.Provider)
	line("Took", took.String())
	same := a.Model == model
	if !same {
		fmt.Fprintf(&b, "The answer names %s, not %s: %s serves another model under that id\n", answered, model, pr.Name)
	}
	io.WriteString(c.Stdout, redact.String(b.String()))
	if !same {
		return 1
	}
	return 0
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
