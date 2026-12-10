package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const providerKey = "sk-local-0123456789abcdef"

// providerServer is an OpenAI-compatible server listing ids that answers
// a chat completion as answer, or with status and body when status is set.
func providerServer(t *testing.T, ids []string, answer string, status int, body string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+providerKey {
			t.Errorf("%s %s: Authorization %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		if status != 0 {
			w.WriteHeader(status)
			w.Write([]byte(body))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			data := []map[string]string{}
			for _, id := range ids {
				data = append(data, map[string]string{"id": id})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "POST /v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Tools    any    `json:"tools"`
				Messages []any  `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "qwen4" || req.Tools != nil || len(req.Messages) != 1 {
				t.Errorf("request %+v, %v", req, err)
			}
			if answer == "" {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"message":"model qwen4 not found","type":"invalid_request_error"}}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"model": answer, "system_fingerprint": "fp_123", "provider": "Upstream"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestCheckProvider(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, tt := range []struct {
		name     string
		url      string
		code     int
		stdout   []string // each in stdout
		stderr   string   // in stderr, which is then one line
		noStdout bool
	}{
		{name: "same id", url: providerServer(t, []string{"llama", "qwen4"}, "qwen4", 0, "").URL, code: 0,
			stdout: []string{"Listed:      yes\n", "Answered as: qwen4\n", "Fingerprint: fp_123\n", "Served by:   Upstream\n", "Took:        "}},
		{name: "different id", url: providerServer(t, []string{"qwen4"}, "other", 0, "").URL, code: 1,
			stdout: []string{"Asked for:   qwen4\n", "Answered as: other\n", "The answer names other, not qwen4"}},
		{name: "not listed", url: providerServer(t, []string{"llama"}, "", 0, "").URL, code: 1,
			stderr: "error: cerebellum does not know model qwen4 (answered 404 Not Found: model qwen4 not found)", noStdout: true},
		{name: "401", url: providerServer(t, nil, "", 401, `{"error":"invalid key `+providerKey+`"}`).URL, code: 1,
			stderr: "error: cerebellum refused its API key (answered 401 Unauthorized: invalid key [redacted provider key])", noStdout: true},
		{name: "unreachable", url: closed.URL, code: 1,
			stderr: "error: cerebellum is not reachable at " + closed.URL + "/v1/chat/completions: ", noStdout: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, out, errb := newCLI(t, lines(providerKey))
			if code := c.Run([]string{"add-provider", "cerebellum", tt.url + "/v1"}); code != 0 {
				t.Fatalf("add-provider: code %d, stderr %q", code, errb.String())
			}
			out.Reset()
			if code := c.Run([]string{"check-provider", "cerebellum", "qwen4"}); code != tt.code {
				t.Errorf("code %d, want %d; stdout %q, stderr %q", code, tt.code, out.String(), errb.String())
			}
			for _, s := range tt.stdout {
				if !strings.Contains(out.String(), s) {
					t.Errorf("stdout lacks %q:\n%s", s, out.String())
				}
			}
			if tt.noStdout && out.Len() != 0 {
				t.Errorf("stdout %q, want none", out.String())
			}
			if !strings.Contains(errb.String(), tt.stderr) || strings.Count(errb.String(), "\n") > 1 {
				t.Errorf("stderr %q, want one line with %q", errb.String(), tt.stderr)
			}
			if strings.Contains(out.String()+errb.String(), providerKey) {
				t.Error("output shows the key")
			}
		})
	}
}

func TestCheckProviderUnknownProvider(t *testing.T) {
	c, _, errb := newCLI(t, "")
	if code := c.Run([]string{"check-provider", "nope", "qwen4"}); code != 1 || !strings.Contains(errb.String(), "no provider nope") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if code := c.Run([]string{"check-provider", "nope"}); code != 2 {
		t.Errorf("one argument: code %d, want 2", code)
	}
}
