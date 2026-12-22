package run

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

type object = map[string]any

// fakeSignIn is an MCP server at /mcp and its sign-in server, whose issuer
// is /tenant1, on two ports. A test changes what they say before it asks.
type fakeSignIn struct {
	mcp, auth *httptest.Server
	header    string // the 401's WWW-Authenticate; "": no 401 but a 400
	// pages are the answers by "METHOD host-less path" of either server: an
	// object is JSON, an int a status, a string a redirect's target, a func
	// a handler; none is a 404.
	pages map[string]any

	mu    sync.Mutex
	asked []string // "METHOD path" of every request but the MCP server's own
	regs  []object // the registrations' bodies
}

const signInMetadata, signInOpenID = "GET /.well-known/oauth-authorization-server/tenant1", "GET /tenant1/.well-known/openid-configuration"

func newFakeSignIn(t *testing.T) *fakeSignIn {
	f := &fakeSignIn{pages: map[string]any{}}
	h := http.HandlerFunc(f.serve)
	f.mcp, f.auth = httptest.NewTLSServer(h), httptest.NewTLSServer(h)
	t.Cleanup(f.mcp.Close)
	t.Cleanup(f.auth.Close)
	f.header = `Basic realm="a, scope=no", Bearer realm="OAuth", resource_metadata="` + f.mcp.URL + `/described", scope="read write"`
	f.pages["GET /described"] = object{"resource": f.mcp.URL + "/mcp", "authorization_servers": []string{f.auth.URL + "/tenant1", "https://other.example"}, "scopes_supported": []string{"all"}}
	f.pages[signInMetadata] = object{
		"issuer": f.auth.URL + "/tenant1", "authorization_endpoint": f.auth.URL + "/authorize?tenant=1&resource=old", "token_endpoint": f.auth.URL + "/token",
		"registration_endpoint": f.auth.URL + "/register", "code_challenge_methods_supported": []string{"plain", "S256"},
		"client_id_metadata_document_supported": true, "authorization_response_iss_parameter_supported": true,
	}
	f.pages["POST /register"] = object{"client_id": "on-the-spot"}
	return f
}

func (f *fakeSignIn) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/mcp" {
		if r.Header.Get("Authorization") != "" || r.Method != "POST" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if page, ok := f.pages["POST /mcp"]; ok {
			f.answer(w, r, page)
			return
		}
		if f.header == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("WWW-Authenticate", f.header)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.asked = append(f.asked, key)
	if key == "POST /register" {
		var reg object
		_ = json.NewDecoder(r.Body).Decode(&reg)
		f.regs = append(f.regs, reg)
	}
	f.mu.Unlock()
	f.answer(w, r, f.pages[key])
}

func (f *fakeSignIn) answer(w http.ResponseWriter, r *http.Request, page any) {
	switch p := page.(type) {
	case nil:
		http.NotFound(w, r)
	case int:
		w.WriteHeader(p)
	case string:
		http.Redirect(w, r, p, http.StatusTemporaryRedirect)
	case func(http.ResponseWriter, *http.Request):
		p(w, r)
	default:
		_ = json.NewEncoder(w).Encode(p)
	}
}

// set changes fields of the description at page; nil removes one.
func (f *fakeSignIn) set(page string, fields object) {
	d := maps.Clone(f.pages[page].(object))
	maps.Copy(d, fields)
	maps.DeleteFunc(d, func(_ string, v any) bool { return v == nil })
	f.pages[page] = d
}

func (f *fakeSignIn) local() []string {
	return []string{environment.HostPort(f.mcp.URL), environment.HostPort(f.auth.URL)}
}

func (f *fakeSignIn) requests() ([]string, []object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked), slices.Clone(f.regs)
}

func (f *fakeSignIn) item(id string) cinderline.McpServerSignInItem {
	return cinderline.McpServerSignInItem{ID: id, Name: "crm", URL: f.mcp.URL + "/mcp", Step: "start",
		RedirectURI: "https://app.example/connections/return", ClientID: "https://app.example/connections/client"}
}

func (f *fakeSignIn) find(t *testing.T, it cinderline.McpServerSignInItem) (signInHalf, url.Values, error) {
	t.Helper()
	h, address, err := findSignIn(t.Context(), guardedClient(f.local()), f.local(), it)
	if err != nil {
		if address != "" || !reflect.DeepEqual(h, signInHalf{}) {
			t.Errorf("a failed sign-in keeps %+v, %q", h, address)
		}
		return h, nil, err
	}
	base, query, _ := strings.Cut(address, "?")
	if base != f.auth.URL+"/authorize" {
		t.Errorf("the sign-in address is at %s", base)
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	return h, q, nil
}

// The sign-in address has all the specification asks, keeps the query the
// server's own has, and names no parameter twice.
func TestSignInAddress(t *testing.T) {
	f := newFakeSignIn(t)
	it := f.item("id-1")
	h, q, err := f.find(t, it)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(h.verifier))
	want := url.Values{
		"tenant": {"1"}, "response_type": {"code"}, "client_id": {it.ClientID}, "redirect_uri": {it.RedirectURI}, "state": {"id-1"}, "resource": {it.URL},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "scope": {"read write"},
	}
	if !reflect.DeepEqual(q, want) {
		t.Errorf("sign-in address with %v, want %v", q, want)
	}
	if wantHalf := (signInHalf{verifier: h.verifier, namesIssuer: true, signIn: secrets.SignIn{Issuer: f.auth.URL + "/tenant1", TokenURL: f.auth.URL + "/token", ClientID: it.ClientID}}); h != wantHalf || len(h.verifier) != 43 {
		t.Errorf("kept %+v, want %+v", h, wantHalf)
	}
	if got := redact.String("v=" + h.verifier); got != "v=[redacted connection sign-in]" {
		t.Errorf("the PKCE half is not redacted: %q", got)
	}
	if asked, regs := f.requests(); regs != nil || !slices.Equal(asked, []string{"GET /described", signInMetadata}) {
		t.Errorf("asked %q, registered %v: want no registration where client documents are read", asked, regs)
	}
}

// Only a server that reads no client documents gets a registration; a
// secret it gives all the same is kept and redacted.
func TestSignInRegistersOnTheSpot(t *testing.T) {
	f := newFakeSignIn(t)
	f.set(signInMetadata, object{"client_id_metadata_document_supported": nil})
	f.set("POST /register", object{"client_secret": "registered-secret-0123456789"})
	h, q, err := f.find(t, f.item("id-1"))
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("client_id") != "on-the-spot" || h.signIn.ClientID != "on-the-spot" || h.signIn.ClientSecret != "registered-secret-0123456789" {
		t.Errorf("client %q in the address, kept %+v", q.Get("client_id"), h.signIn)
	}
	if got := redact.String("registered-secret-0123456789"); got != "[redacted connection sign-in]" {
		t.Errorf("the client secret is not redacted: %q", got)
	}
	want := []object{{"client_name": "Cinderline", "application_type": "web", "redirect_uris": []any{"https://app.example/connections/return"},
		"grant_types": []any{"authorization_code", "refresh_token"}, "response_types": []any{"code"}, "token_endpoint_auth_method": "none"}}
	if _, regs := f.requests(); !reflect.DeepEqual(regs, want) {
		t.Errorf("registered %v, want %v", regs, want)
	}
}

// The descriptions are found at the well-known addresses in the
// specification's order.
func TestSignInDiscoveryOrder(t *testing.T) {
	const pr = "GET /.well-known/oauth-protected-resource"
	f := newFakeSignIn(t)
	f.header = ""
	described, server := f.pages["GET /described"].(object), f.pages[signInMetadata]
	delete(f.pages, signInMetadata)
	f.pages[signInOpenID] = server
	f.pages[pr] = described
	f.set(pr, object{"resource": f.mcp.URL}) // made from the host alone
	_, q, err := f.find(t, f.item("id-1"))
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("scope") != "all" || q.Get("resource") != f.mcp.URL+"/mcp" {
		t.Errorf("scope %q, resource %q", q.Get("scope"), q.Get("resource"))
	}
	want := []string{pr + "/mcp", pr, signInMetadata, "GET /.well-known/openid-configuration/tenant1", signInOpenID}
	if asked, _ := f.requests(); !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	f.set(pr, object{"resource": f.mcp.URL + "/mcp"}) // of another address than it is at
	if _, _, err := f.find(t, f.item("id-1")); !errors.Is(err, unreachable) {
		t.Errorf("a description of another resource: %v, want unreachable", err)
	}
}

func TestSignInScopes(t *testing.T) {
	for what, c := range map[string]struct {
		header   string // the 401's scope
		resource any    // the protected resource's scopes_supported
		server   any    // the sign-in server's
		want     string
		mustOmit bool
	}{
		"the 401's":                        {header: "read", resource: []string{"all"}, want: "read"},
		"the resource's":                   {resource: []string{"a", "b"}, server: []string{"x"}, want: "a b"},
		"with offline_access":              {header: "read", server: []string{"offline_access"}, want: "read offline_access"},
		"offline_access is not twice":      {header: "offline_access read", server: []string{"offline_access"}, want: "offline_access read"},
		"none, so the server's default":    {mustOmit: true},
		"none, never offline_access alone": {server: []string{"offline_access"}, mustOmit: true},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFakeSignIn(t)
			f.header = `Bearer resource_metadata="` + f.mcp.URL + `/described"`
			if c.header != "" {
				f.header += `, scope="` + c.header + `"`
			}
			f.set("GET /described", object{"scopes_supported": c.resource})
			f.set(signInMetadata, object{"scopes_supported": c.server})
			_, q, err := f.find(t, f.item("id-1"))
			if err != nil || q.Get("scope") != c.want || q.Has("scope") == c.mustOmit {
				t.Errorf("scope %q, %v, want %q", q["scope"], err, c.want)
			}
		})
	}
}

func TestSignInFailures(t *testing.T) {
	const pr = "GET /.well-known/oauth-protected-resource"
	unread := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }
	for what, c := range map[string]struct {
		change func(f *fakeSignIn)
		want   signInError
	}{
		"no description":                      {func(f *fakeSignIn) { f.header = "" }, noSignInServer},
		"a 401 that names none":               {func(f *fakeSignIn) { f.header = "Bearer" }, noSignInServer},
		"a description without a server":      {func(f *fakeSignIn) { f.set("GET /described", object{"authorization_servers": nil}) }, noSignInServer},
		"the MCP server is down":              {func(f *fakeSignIn) { f.pages["POST /mcp"] = 502 }, unreachable},
		"the MCP server redirects":            {func(f *fakeSignIn) { f.pages["POST /mcp"] = f.auth.URL }, refusedAddress},
		"the named description is gone":       {func(f *fakeSignIn) { delete(f.pages, "GET /described") }, unreachable},
		"the named description is http":       {func(f *fakeSignIn) { f.header = `Bearer resource_metadata="http://crm.example/d"` }, refusedAddress},
		"the named description is private":    {func(f *fakeSignIn) { f.header = `Bearer resource_metadata="https://192.168.1.1/d"` }, refusedAddress},
		"the named description redirects":     {func(f *fakeSignIn) { f.pages["GET /described"] = f.auth.URL + "/x" }, refusedAddress},
		"a description of another resource":   {func(f *fakeSignIn) { f.set("GET /described", object{"resource": f.mcp.URL + "/mcp/"}) }, unreachable},
		"a well-known address that redirects": {func(f *fakeSignIn) { f.header, f.pages[pr+"/mcp"] = "", f.auth.URL }, refusedAddress},
		"a sign-in server at http": {func(f *fakeSignIn) {
			f.set("GET /described", object{"authorization_servers": []string{"http://auth.example"}})
		}, refusedAddress},
		"a sign-in server with user info": {func(f *fakeSignIn) {
			f.set("GET /described", object{"authorization_servers": []string{"https://a@auth.example"}})
		}, refusedAddress},
		"a sign-in server on this machine": {func(f *fakeSignIn) {
			f.set("GET /described", object{"authorization_servers": []string{"https://127.0.0.1:1"}})
		}, refusedAddress},
		"no sign-in server's description":   {func(f *fakeSignIn) { delete(f.pages, signInMetadata) }, unreachable},
		"a sign-in server that redirects":   {func(f *fakeSignIn) { f.pages[signInMetadata] = f.mcp.URL }, refusedAddress},
		"a description that is no JSON":     {func(f *fakeSignIn) { f.pages[signInMetadata] = unread }, unreachable},
		"a description over the size limit": {func(f *fakeSignIn) { f.set(signInMetadata, object{"a": strings.Repeat("a", maxGuardedBody)}) }, unreachable},
		"a description of another issuer":   {func(f *fakeSignIn) { f.set(signInMetadata, object{"issuer": f.auth.URL + "/tenant1/"}) }, unreachable},
		"no PKCE methods":                   {func(f *fakeSignIn) { f.set(signInMetadata, object{"code_challenge_methods_supported": nil}) }, noPKCE},
		"PKCE without S256": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"code_challenge_methods_supported": []string{"plain"}})
		}, noPKCE},
		"no token address":                   {func(f *fakeSignIn) { f.set(signInMetadata, object{"token_endpoint": nil}) }, unreachable},
		"a token address at http":            {func(f *fakeSignIn) { f.set(signInMetadata, object{"token_endpoint": "http://auth.example/token"}) }, refusedAddress},
		"a sign-in address that is a script": {func(f *fakeSignIn) { f.set(signInMetadata, object{"authorization_endpoint": "javascript:alert(1)"}) }, refusedAddress},
		"a sign-in address that is too long": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"authorization_endpoint": f.auth.URL + "/" + strings.Repeat("a", maxSignInAddress)})
		}, refusedAddress},
		"neither way to register": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"client_id_metadata_document_supported": nil, "registration_endpoint": nil})
		}, registrationByHand},
		"a registration refused": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"client_id_metadata_document_supported": false})
			f.pages["POST /register"] = 403
		}, registrationByHand},
		"a registration that redirects": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"client_id_metadata_document_supported": false})
			f.pages["POST /register"] = f.mcp.URL
		}, refusedAddress},
		"a registration without a client's id": {func(f *fakeSignIn) {
			f.set(signInMetadata, object{"client_id_metadata_document_supported": false})
			f.pages["POST /register"] = object{}
		}, unreachable},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFakeSignIn(t)
			c.change(f)
			if _, _, err := f.find(t, f.item("id-1")); err == nil || signInReason(err) != c.want {
				t.Errorf("%v, want %v", err, c.want)
			}
		})
	}
}

// The guarded client asks no address of this machine's or a private network
// that is no local entry, whatever a name resolves to.
func TestGuardedClientRefusesAddresses(t *testing.T) {
	f := newFakeSignIn(t)
	port := strings.TrimPrefix(f.mcp.URL, "https://127.0.0.1")
	for _, a := range []string{"http://crm.example/", f.mcp.URL, "https://localhost" + port, "https://host.docker.internal/", "https://10.0.0.1/", "https://[::1]/", "https://[::ffff:100.64.0.1]/", "https://a:b@crm.example/"} {
		if err := ask(t.Context(), guardedClient(nil), "GET", a, nil, nil); err != refusedAddress {
			t.Errorf("%s: %v, want %v", a, err, refusedAddress)
		}
	}
	// Past the name's own check, as a public name with a private address is.
	if c, err := guardedDial(nil)(t.Context(), "tcp", "localhost"+port); err != refusedAddress {
		t.Errorf("a name at a loopback address: %v, %v, want %v", c, err, refusedAddress)
	}
	if asked, _ := f.requests(); asked != nil {
		t.Errorf("asked %q, want nothing", asked)
	}
}

// signInLoop runs the loop, whose polls get the items next gives for the
// report before them, until next says stop.
func signInLoop(t *testing.T, f *fakeSignIn, log io.Writer, next func(n int, stands []cinderline.McpServerSignIn) (items []cinderline.McpServerSignInItem, stop bool)) []cinderline.PollRequest {
	t.Helper()
	fx := newFixture(t)
	fx.p.ProxyHosts = f.local()
	if log != nil {
		fx.p.Log = slog.New(slog.NewTextHandler(log, nil)) // not redacted
	}
	return runLoop(t, fx, &fakeApp{}, nil, nil, func(n int, req cinderline.PollRequest, stop func()) reply {
		items, end := next(n, req.Report.McpServerSignIns)
		if end {
			stop()
		}
		pr := proj
		pr.McpServers = []cinderline.McpServer{{Name: "crm", URL: f.mcp.URL + "/mcp", SignIn: true}, {Name: "wiki", URL: f.mcp.URL + "/wiki"}}
		b, err := json.Marshal(items)
		if err != nil {
			t.Error(err)
		}
		return answer(t, pr, `"mcp_server_sign_ins":`+string(b))
	})
}

// An item that arrives again is answered with the same address, a new id
// makes a new sign-in, and the PKCE half is in no report and no log line.
func TestSignInIsReportedAndStartedOnce(t *testing.T) {
	f := newFakeSignIn(t)
	f.set(signInMetadata, object{"client_id_metadata_document_supported": nil})
	var log strings.Builder
	addresses := map[string][]string{}
	polls := signInLoop(t, f, &log, func(n int, stands []cinderline.McpServerSignIn) ([]cinderline.McpServerSignInItem, bool) {
		for _, s := range stands {
			if s.State != "ready" {
				t.Errorf("poll %d: %+v", n, s)
			}
			addresses[s.ID] = append(addresses[s.ID], s.AuthorizationURL)
		}
		id := "id-1"
		if len(addresses["id-1"]) >= 3 {
			id = "id-2"
		}
		return []cinderline.McpServerSignInItem{f.item(id)}, len(addresses["id-2"]) >= 2
	})
	for id, as := range addresses {
		if len(slices.Compact(slices.Clone(as))) != 1 || !strings.Contains(as[0], "state="+id) {
			t.Errorf("%s got the addresses %q, want one", id, as)
		}
	}
	if _, regs := f.requests(); len(regs) != 2 {
		t.Errorf("%d registrations, want one per id", len(regs))
	}
	b, _ := json.Marshal(polls)
	for _, s := range []string{string(b), log.String()} {
		if red := redact.String(s); red != s {
			t.Errorf("a secret in the reports or the log: %s", red)
		}
	}
}

// A slow server delays no poll, a sign-in replaced meanwhile is never
// reported, and an item that waits is not answered.
func TestSlowSignInServerDelaysNoPoll(t *testing.T) {
	f := newFakeSignIn(t)
	release := make(chan struct{})
	var once sync.Once
	page := f.pages[signInMetadata]
	f.pages[signInMetadata] = func(w http.ResponseWriter, r *http.Request) {
		first := false
		once.Do(func() { first = true })
		if first {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		f.answer(w, r, page)
	}
	defer close(release)
	begun := time.Now()
	polls := signInLoop(t, f, nil, func(n int, stands []cinderline.McpServerSignIn) ([]cinderline.McpServerSignInItem, bool) {
		if asked, _ := f.requests(); n < 5 || len(asked) < 2 {
			if len(stands) > 0 {
				t.Errorf("poll %d reports %+v while the server is silent", n, stands)
			}
			return []cinderline.McpServerSignInItem{f.item("id-1")}, false
		}
		for _, s := range stands {
			if s.ID != "id-2" || s.State != "ready" {
				t.Errorf("poll %d reports %+v, want id-2 ready", n, s)
			}
		}
		return []cinderline.McpServerSignInItem{f.item("id-2")}, len(stands) > 0
	})
	if took := time.Since(begun); took >= guardedTimeout {
		t.Errorf("%d polls took %s", len(polls), took)
	}
}

func TestSignInServerThatDoesNotAnswer(t *testing.T) {
	t.Parallel() // waits for guardedTimeout
	f := newFakeSignIn(t)
	f.pages["POST /mcp"] = func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // so the server sees the client leave
		<-r.Context().Done()
	}
	if _, _, err := f.find(t, f.item("id-1")); !errors.Is(err, unreachable) {
		t.Errorf("%v, want unreachable", err)
	}
}

// An item for a connection the block does not list with a sign-in at that
// address is failed, and no server is asked.
func TestSignInOfNoListedConnection(t *testing.T) {
	f := newFakeSignIn(t)
	moved, wiki, ghost, finish := f.item("moved"), f.item("wiki"), f.item("ghost"), f.item("finish")
	moved.URL += "/x"
	wiki.Name, wiki.URL = "wiki", f.mcp.URL+"/wiki"
	ghost.Name = "ghost"
	finish.Step = "finish"
	polls := signInLoop(t, f, nil, func(n int, _ []cinderline.McpServerSignIn) ([]cinderline.McpServerSignInItem, bool) {
		if n > 0 {
			return nil, n == 2
		}
		return []cinderline.McpServerSignInItem{moved, wiki, ghost, finish}, false
	})
	want := []cinderline.McpServerSignIn{failedSignIn("moved", refusedAddress), failedSignIn("wiki", refusedAddress), failedSignIn("ghost", refusedAddress)}
	if got := polls[1].Report.McpServerSignIns; !slices.Equal(got, want) {
		t.Errorf("reported %+v, want %+v", got, want)
	}
	if got := polls[2].Report.McpServerSignIns; got == nil || len(got) != 0 {
		t.Errorf("reported again: %+v, want an empty list", got)
	}
	if asked, _ := f.requests(); asked != nil {
		t.Errorf("asked %q, want nothing", asked)
	}
}

// A pending sign-in is dropped after ten minutes, and once the block no
// longer lists its connection that way; a draining loop starts none.
func TestPendingSignInIsDropped(t *testing.T) {
	f := newFixture(t)
	it := cinderline.McpServerSignInItem{ID: "id-1", Name: "crm", URL: "https://crm.example/mcp", Step: "start"}
	block := []cinderline.McpServer{{Name: "crm", URL: it.URL, SignIn: true}}
	for what, c := range map[string]struct {
		age   time.Duration
		block []cinderline.McpServer
		stays bool
	}{
		"young":               {signInLives - time.Second, block, true},
		"ten minutes old":     {signInLives, block, false},
		"no longer a sign-in": {0, []cinderline.McpServer{{Name: "crm", URL: it.URL}}, false},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		l := &loop{p: f.p, draining: true, signIns: map[string]*pendingSignIn{"crm": {item: it, at: now().Add(-c.age), cancel: cancel}}}
		l.takeSignIns(c.block, nil)
		if stays := l.signIns["crm"] != nil; stays != c.stays || (ctx.Err() == nil) != c.stays {
			t.Errorf("%s: kept %v, its requests %v, want kept %v", what, stays, ctx.Err(), c.stays)
		}
		l.signIns = nil
		l.takeSignIns(block, []cinderline.McpServerSignInItem{it})
		if len(l.signIns) != 0 || l.signInAnswers != nil {
			t.Errorf("%s: a draining loop started %v, answered %v", what, l.signIns, l.signInAnswers)
		}
	}
}

func TestChallengeParams(t *testing.T) {
	for header, want := range map[string]map[string]string{
		`Bearer`: {},
		`Bearer Resource_Metadata = "https://a.example/x?a=1,b", error="invalid_token"`: {"resource_metadata": "https://a.example/x?a=1,b", "error": "invalid_token"},
		`Bearer error_description="say \"scope=no\"", scope=read`:                       {"error_description": `say "scope=no"`, "scope": "read"},
	} {
		if got := challengeParams([]string{header}); !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", header, got, want)
		}
	}
}
