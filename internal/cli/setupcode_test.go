package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
)

// setupInstance answers every setup request with closed and records the
// requests' bearer tokens and bodies.
func setupInstance(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		mu.Unlock()
		io.WriteString(w, `{"status":"closed"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

var codeForm = regexp.MustCompile(`cls_[0-9a-f]{64}`)

// Decision 2026-12-21-setup-window: setup-code takes 1 or 24 hours, offers
// a project's address, prints the code once with its end and where to enter
// it, and says that nothing asks while the runner is not running.
func TestSetupCodePrintsTheCodeOnce(t *testing.T) {
	u, _ := setupInstance(t)
	c, out, errb := daemonCLI(t, "\n")
	saveConfig(t, c, config.Project{URL: u, Key: "WEB", Workspace: config.DefaultWorkspace, Repository: repoURL})
	if code := c.Run([]string{"setup-code", "24"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	sc, ok, err := manage.StoredSetupCode(c.Secrets, time.Now())
	if err != nil || !ok || sc.URL != u {
		t.Fatalf("stored %+v %v %v, want a code for the offered %s", sc, ok, err, u)
	}
	got := out.String()
	if codes := codeForm.FindAllString(got, -1); len(codes) != 1 || codes[0] != sc.Code {
		t.Errorf("printed codes %v, want the stored one once:\n%s", codes, got)
	}
	for _, want := range []string{"[Enter for " + u + "]", "It ends at " + when(sc.ExpiresAt), "may add a project to this runner", `Cinderline → Runners → "Enter a setup code"`, "nothing asks Cinderline with this code until it runs"} {
		if !strings.Contains(got, want) {
			t.Errorf("stdout lacks %q:\n%s", want, got)
		}
	}
	if d := time.Until(sc.ExpiresAt); d < 23*time.Hour || d > 24*time.Hour {
		t.Errorf("ends in %v, want 24 hours", d)
	}
}

func TestSetupCodeRefusesOtherHours(t *testing.T) {
	for _, arg := range []string{"0", "2", "12", "48", "one", "1h"} {
		c, out, errb := daemonCLI(t, "https://cl.example.com\n")
		if code := c.Run([]string{"setup-code", arg}); code != 2 || !strings.Contains(errb.String(), "valid 1 or 24 hours") {
			t.Errorf("%s: code %d, stderr %q", arg, code, errb.String())
		}
		if _, ok, _ := manage.StoredSetupCode(c.Secrets, time.Now()); ok || codeForm.MatchString(out.String()) {
			t.Errorf("%s: a code was made", arg)
		}
	}
}

// A second code says first that it ends the earlier one, whose closing is
// the only later request that holds it; close ends the window and tells
// the app; the address is asked again until add's check takes it.
func TestSetupCodeSecondAndClose(t *testing.T) {
	u, asked := setupInstance(t)
	c, out, errb := daemonCLI(t, lines("http://cl.example.com", u))
	if code := c.Run([]string{"setup-code", "1"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "must be an absolute https URL") {
		t.Errorf("plain http was not refused:\n%s", out)
	}
	first, _, _ := manage.StoredSetupCode(c.Secrets, time.Now())
	out.Reset()
	c.Stdin = strings.NewReader(u + "\n")
	if code := c.Run([]string{"setup-code", "24"}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	second, _, _ := manage.StoredSetupCode(c.Secrets, time.Now())
	if !strings.HasPrefix(out.String(), "A setup code for "+u+" is open until "+when(first.ExpiresAt)+"; a new one ends it.\n") {
		t.Errorf("stdout does not first say the earlier code ends:\n%s", out)
	}
	if strings.Contains(out.String(), first.Code) || first.Code == second.Code {
		t.Errorf("the earlier code is printed again or reused:\n%s", out)
	}
	if r := asked(); len(r) != 1 || !strings.Contains(r[0], "Bearer "+first.Code) || !strings.Contains(r[0], `"closing":true`) {
		t.Errorf("requests %q, want the earlier code's closing", r)
	}
	out.Reset()
	if code := c.Run([]string{"setup-code", "close"}); code != 0 || !strings.Contains(out.String(), "Closed the setup window for "+u) {
		t.Errorf("close: code %d, stdout %q", code, out.String())
	}
	if r := asked(); len(r) != 2 || !strings.Contains(r[1], "Bearer "+second.Code) || !strings.Contains(r[1], `"closing":true`) {
		t.Errorf("requests %q, want the closing of the second code", r)
	}
	if _, ok, _ := manage.StoredSetupCode(c.Secrets, time.Now()); ok {
		t.Error("closed code still stored")
	}
	out.Reset()
	if code := c.Run([]string{"setup-code", "close"}); code != 0 || out.String() != "No setup code is open.\n" {
		t.Errorf("second close: code %d, stdout %q", code, out.String())
	}
	if codeForm.MatchString(errb.String()) {
		t.Errorf("a code on stderr: %q", errb.String())
	}
}

// status names the setup window, never its code.
func TestStatusNamesTheSetupWindow(t *testing.T) {
	until := time.Date(2026, 12, 21, 18, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		w    localapi.SetupWindow
		want string
	}{
		{localapi.SetupWindow{URL: "https://cl.example.com", Until: until, State: "waiting"}, "Setup window: waiting for its code to be entered at https://cl.example.com, until 2026-12-21 18:00:00"},
		{localapi.SetupWindow{URL: "https://cl.example.com", Until: until, State: "open", Workspace: "Acme"}, "Setup window: open for workspace Acme at https://cl.example.com until 2026-12-21 18:00:00; it may add a project to this runner"},
		{localapi.SetupWindow{URL: "https://cl.example.com", Until: until, State: "waiting", Unknown: true}, "Setup window: Cinderline at https://cl.example.com does not know setup codes; the runner keeps asking until 2026-12-21 18:00:00, as an update may bring them"},
	} {
		c, out, errb := daemonCLI(t, "")
		serve(t, c, localapi.Handlers{Version: "4.5.6", Status: func() []localapi.ProjectStatus { return nil }, Setup: func() *localapi.SetupWindow { return &tc.w }})
		if code := c.Run([]string{"status"}); code != 0 {
			t.Fatalf("code %d, stderr %q", code, errb.String())
		}
		if !strings.Contains(out.String(), tc.want+"\n") {
			t.Errorf("stdout lacks %q:\n%s", tc.want, out)
		}
	}
}
