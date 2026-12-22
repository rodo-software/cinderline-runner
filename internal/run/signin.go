package run

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// The start of a connection's sign-in (decision
// 2026-12-22-connection-sign-in, which names the rule of MCP's specification
// behind each step here): the loop takes the app's start items, finds each
// one's sign-in address beside itself, as the poll is the heartbeat, and
// reports it.

// signInLives is how long a pending sign-in is kept, as in the app.
const signInLives = 10 * time.Minute

// pendingSignIn is a sign-in the app started. It is in memory only: a
// restart loses it, and the admin starts again.
type pendingSignIn struct {
	item   cinderline.McpServerSignInItem
	at     time.Time
	cancel context.CancelFunc         // ends its requests
	answer cinderline.McpServerSignIn // State "" while its requests run
	half   signInHalf                 // once ready
}

// signInHalf is the runner's half of a sign-in that is ready: what the
// one-time code is checked against and swapped with.
type signInHalf struct {
	verifier string // PKCE's
	// namesIssuer: the sign-in server promises to name itself on the
	// browser's return, so a return without an issuer must be refused.
	namesIssuer bool
	signIn      secrets.SignIn // the issuer, the token address and the client; no tokens yet
}

// signInFound is what the requests of a pending sign-in came to.
type signInFound struct {
	of      *pendingSignIn
	half    signInHalf
	address string
	err     error
}

// signInError is a reason of the contract for a failed sign-in.
type signInError string

func (e signInError) Error() string { return string(e) }

const (
	noSignInServer     signInError = "no_sign_in_server"
	registrationByHand signInError = "registration_by_hand"
	noPKCE             signInError = "no_pkce"
	refusedAddress     signInError = "address_refused"
	unreachable        signInError = "unreachable"
)

// errNotThere is a server's 4xx: it has nothing at that address.
var errNotThere = errors.New("nothing there")

// takeSignIns takes an answer's start items: one the block does not list
// with a sign-in at that address is failed and no server is asked, one
// already answered gets the same answer, and any other is started in place
// of the connection's older one. It first drops the pending sign-ins that
// are too old or that the block no longer lists that way.
func (l *loop) takeSignIns(servers []cinderline.McpServer, items []cinderline.McpServerSignInItem) {
	l.signInAnswers = nil // delivered
	block := listed(servers)
	expected := func(it cinderline.McpServerSignInItem) bool {
		i := slices.IndexFunc(block, named(it.Name))
		return i >= 0 && block[i].SignIn && block[i].URL == it.URL
	}
	for name, s := range l.signIns {
		if now().Sub(s.at) >= signInLives || !expected(s.item) {
			s.cancel()
			delete(l.signIns, name)
		}
	}
	for _, it := range items[:min(len(items), cinderline.MaxMcpServers)] {
		if it.Step != "start" {
			continue // finish: CLR-546
		}
		old := l.signIns[it.Name]
		switch {
		case !expected(it):
			l.p.Log.Warn("connection's sign-in not started: the project lists no such connection with a sign-in", "project", l.p.Config.Key, "connection", it.Name)
			l.signInAnswers = append(l.signInAnswers, failedSignIn(it.ID, refusedAddress))
		case old != nil && old.item.ID == it.ID:
			if old.answer.State != "" {
				l.signInAnswers = append(l.signInAnswers, old.answer)
			}
		case !l.draining: // else the next loop starts it: this one would lose it
			if old != nil {
				old.cancel()
			}
			l.startSignIn(it)
		}
	}
}

func failedSignIn(id string, why signInError) cinderline.McpServerSignIn {
	return cinderline.McpServerSignIn{ID: id, State: "failed", Reason: string(why)}
}

// startSignIn runs the requests of it beside the loop, which gets what they
// came to on signInDone.
func (l *loop) startSignIn(it cinderline.McpServerSignInItem) {
	ctx, cancel := context.WithCancel(l.signInCtx)
	s := &pendingSignIn{item: it, at: now(), cancel: cancel}
	if l.signIns == nil {
		l.signIns = map[string]*pendingSignIn{}
	}
	l.signIns[it.Name] = s
	l.p.Log.Info("connection's sign-in started", "project", l.p.Config.Key, "connection", it.Name, "url", it.URL)
	local := l.p.ProxyHosts
	go func() {
		defer cancel()
		half, address, err := findSignIn(ctx, guardedClient(local), local, it)
		select {
		case l.signInDone <- signInFound{s, half, address, err}:
		case <-ctx.Done(): // replaced, dropped, or the loop ended
		}
	}()
}

// foundSignIn keeps what a sign-in's requests came to, for the next report.
func (l *loop) foundSignIn(f signInFound) {
	s := f.of
	if l.signIns[s.item.Name] != s {
		return // replaced or dropped meanwhile
	}
	log := l.p.Log.With("project", l.p.Config.Key, "connection", s.item.Name)
	if f.err != nil {
		why := signInReason(f.err)
		log.Warn("connection's sign-in failed", "reason", string(why), "err", f.err)
		s.answer = failedSignIn(s.item.ID, why)
	} else {
		log.Info("connection's sign-in waits for the admin's approval")
		s.half = f.half
		s.answer = cinderline.McpServerSignIn{ID: s.item.ID, State: "ready", AuthorizationURL: f.address}
	}
	l.signInAnswers = append(l.signInAnswers, s.answer)
}

// signInReason is the reason to report for an error of findSignIn.
func signInReason(err error) signInError {
	why := unreachable // errNotThere: a server named an address with nothing there
	errors.As(err, &why)
	return why
}

// protectedResource is an MCP server's description of itself (RFC 9728).
type protectedResource struct {
	Resource string   `json:"resource"`
	Servers  []string `json:"authorization_servers"`
	Scopes   []string `json:"scopes_supported"`
}

// signInServer is a sign-in server's description of itself (RFC 8414, or
// OpenID Connect Discovery).
type signInServer struct {
	Issuer           string   `json:"issuer"`
	AuthorizationURL string   `json:"authorization_endpoint"`
	TokenURL         string   `json:"token_endpoint"`
	RegistrationURL  string   `json:"registration_endpoint"`
	Scopes           []string `json:"scopes_supported"`
	PKCEMethods      []string `json:"code_challenge_methods_supported"`
	ClientDocuments  bool     `json:"client_id_metadata_document_supported"`
	NamesIssuer      bool     `json:"authorization_response_iss_parameter_supported"`
}

// maxSignInAddress is the longest sign-in address the contract takes.
const maxSignInAddress = 4000

// findSignIn finds the sign-in server of it's connection, registers there
// and makes the sign-in address, with the runner's half of it. Its error is
// a signInError or errNotThere, said of the step that failed: never a text a server sent, as it is logged.
func findSignIn(ctx context.Context, c *http.Client, local []string, it cinderline.McpServerSignInItem) (signInHalf, string, error) {
	fail := func(what string, err error) (signInHalf, string, error) {
		return signInHalf{}, "", fmt.Errorf("%s: %w", what, err)
	}
	u, err := url.Parse(it.URL)
	if err != nil {
		return fail("the connection's address", refusedAddress)
	}
	u.Host, u.Fragment, u.RawFragment = strings.ToLower(u.Host), "", "" // the canonical form
	resource := u.String()

	named, scope, err := challenge(ctx, c, resource)
	if err != nil {
		return fail("the MCP server", err)
	}
	places := []place{{named, resource}}
	if named == "" {
		host := "https://" + u.Host
		at := host + "/.well-known/oauth-protected-resource"
		own := *u
		if own.Path == "/" {
			own.Path = ""
		}
		places = slices.Compact([]place{{at + strings.TrimPrefix(own.String(), host), resource}, {at, host}})
	}
	pr, err := describe(ctx, c, places, func(d protectedResource) string { return d.Resource })
	if named == "" && errors.Is(err, errNotThere) || err == nil && len(pr.Servers) == 0 {
		err = noSignInServer
	}
	if err != nil {
		return fail("the MCP server's protected resource description", err)
	}

	issuer := pr.Servers[0] // the choice is the client's
	iu, err := url.Parse(issuer)
	if err != nil || mayNotAsk(iu, local) {
		return fail("the sign-in server's address", refusedAddress)
	}
	host, path := "https://"+iu.Host, strings.TrimSuffix(iu.EscapedPath(), "/")
	as, err := describe(ctx, c, slices.Compact([]place{
		{host + "/.well-known/oauth-authorization-server" + path, issuer},
		{host + "/.well-known/openid-configuration" + path, issuer},
		{host + path + "/.well-known/openid-configuration", issuer},
	}), func(d signInServer) string { return d.Issuer })
	if err != nil {
		return fail("the sign-in server's description", err)
	}
	if !slices.Contains(as.PKCEMethods, "S256") {
		return fail("the sign-in server's description", noPKCE)
	}
	for _, a := range []string{as.AuthorizationURL, as.TokenURL} {
		if a == "" {
			return fail("the sign-in server's description lacks an address", unreachable)
		}
		if au, err := url.Parse(a); err != nil || mayNotAsk(au, local) {
			return fail("an address in the sign-in server's description", refusedAddress)
		}
	}

	h := signInHalf{namesIssuer: as.NamesIssuer, signIn: secrets.SignIn{Issuer: issuer, TokenURL: as.TokenURL}}
	switch {
	case as.ClientDocuments:
		h.signIn.ClientID = it.ClientID
	case as.RegistrationURL == "":
		return fail("the sign-in server's description", registrationByHand)
	default:
		if h.signIn.ClientID, h.signIn.ClientSecret, err = register(ctx, c, as.RegistrationURL, it.RedirectURI); err != nil {
			return fail("registration at the sign-in server", err)
		}
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	h.verifier = base64.RawURLEncoding.EncodeToString(b)
	redact.Add("connection sign-in", h.verifier)
	if scope == "" {
		scope = strings.Join(pr.Scopes, " ")
	}
	if scope != "" && slices.Contains(as.Scopes, "offline_access") && !slices.Contains(strings.Fields(scope), "offline_access") {
		// Alone it would ask for nothing but renewal; without a scope the
		// server gives its default.
		scope += " offline_access"
	}

	au, _ := url.Parse(as.AuthorizationURL) // parsed above
	q, err := url.ParseQuery(au.RawQuery)   // kept; ours replace any it has
	if err != nil {
		return fail("the sign-in server's sign-in address", unreachable)
	}
	sum := sha256.Sum256([]byte(h.verifier))
	for k, v := range map[string]string{
		"response_type": "code", "client_id": h.signIn.ClientID, "redirect_uri": it.RedirectURI, "state": it.ID, "resource": resource,
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256", "scope": scope,
	} {
		q.Set(k, v)
	}
	if scope == "" {
		q.Del("scope")
	}
	au.RawQuery, au.Fragment, au.RawFragment = q.Encode(), "", ""
	address := au.String()
	if len(address) > maxSignInAddress {
		return fail("the sign-in address is too long", refusedAddress)
	}
	return h, address, nil
}

// challenge asks the MCP server at resource without a token, and returns
// the protected resource description's address and the scope its 401 names;
// "" for each it does not. The request is the specification's
// server/discover, which every server has: a GET may be a 405 now.
func challenge(ctx context.Context, c *http.Client, resource string) (named, scope string, err error) {
	const version = "2026-07-28"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resource, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"`+version+`","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	if err != nil {
		return "", "", refusedAddress
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", version)
	req.Header.Set("Mcp-Method", "server/discover")
	resp, err := c.Do(req)
	if err != nil {
		return "", "", asked(err)
	}
	_ = resp.Body.Close() // unread: it may be a stream
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		params := challengeParams(resp.Header.Values("WWW-Authenticate"))
		return params["resource_metadata"], params["scope"], nil
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return "", "", unreachable
	}
	return "", "", nil
}

var (
	challengeParam = regexp.MustCompile(`([A-Za-z0-9_-]+)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^\s,"]+))`)
	quotedPair     = regexp.MustCompile(`\\(.)`)
)

// challengeParams are the parameters of WWW-Authenticate headers, by name
// in lower case, the first of each name.
func challengeParams(headers []string) map[string]string {
	out := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(strings.Join(headers, ", "), -1) {
		if k := strings.ToLower(m[1]); out[k] == "" {
			out[k] = quotedPair.ReplaceAllString(m[2], "$1") + m[3]
		}
	}
	return out
}

// place is where a description may be, and what it must then say it is of.
type place struct{ address, of string }

// describe reads the first usable description of places: one that is there
// and whose own name for itself, of, is identical to the place's. Any
// failure sends it on to the next place; the gravest is its error.
func describe[T any](ctx context.Context, c *http.Client, places []place, of func(T) string) (T, error) {
	worst := errNotThere
	for _, pl := range places {
		var d T
		err := ask(ctx, c, http.MethodGet, pl.address, nil, &d)
		if err == nil && of(d) == pl.of {
			return d, nil
		}
		if err == nil {
			err = unreachable // another's description: not to be used
		}
		if worst == errNotThere || err == refusedAddress {
			worst = err
		}
	}
	var none T
	return none, worst
}

// register registers the app on the spot, as a web application with
// redirectURI as its only return address and no client secret; a server may
// give one all the same.
func register(ctx context.Context, c *http.Client, address, redirectURI string) (id, secret string, err error) {
	body, err := json.Marshal(map[string]any{
		"client_name": "Cinderline", "application_type": "web", "redirect_uris": []string{redirectURI},
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
	if err != nil {
		return "", "", err
	}
	var got struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	err = ask(ctx, c, http.MethodPost, address, body, &got)
	if err == errNotThere {
		err = registrationByHand // refused: this server wants another way
	} else if err == nil && got.ID == "" {
		err = unreachable
	}
	redact.Add("connection sign-in", got.Secret)
	return got.ID, got.Secret, err
}

// ask sends one request to address and decodes the JSON of its 200 or 201
// into v. Its error is errNotThere, refusedAddress or unreachable.
func ask(ctx context.Context, c *http.Client, method, address string, body []byte, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return refusedAddress
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return asked(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated:
	case resp.StatusCode/100 == 4 && resp.StatusCode != http.StatusTooManyRequests:
		return errNotThere
	default:
		return unreachable
	}
	if json.NewDecoder(resp.Body).Decode(v) != nil {
		return unreachable // also over the size limit
	}
	return nil
}

// asked is a guarded client's error without what a server sent, which the
// error may quote, such as a redirect's address.
func asked(err error) error {
	if errors.Is(err, refusedAddress) {
		return refusedAddress
	}
	return unreachable
}
