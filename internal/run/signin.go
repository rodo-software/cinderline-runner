package run

import (
	"bytes"
	"cmp"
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
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// A connection's sign-in (decision 2026-12-22-connection-sign-in, which
// names the rule of MCP's specification behind each step here): the loop
// takes the app's items. For a start item it finds the sign-in address, for a
// finish item it swaps the one-time code for tokens and stores them. The
// requests run beside the loop, as the poll is the heartbeat, and the next
// report says what they came to.

// signInLives is how long a pending sign-in is kept, as in the app.
const signInLives = 10 * time.Minute

// pendingSignIn is a sign-in the app started. It is in memory only: a
// restart loses it, and the admin starts again.
type pendingSignIn struct {
	item   cinderline.McpServerSignInItem // the start item
	at     time.Time
	cancel context.CancelFunc         // ends its requests
	answer cinderline.McpServerSignIn // State "" while its requests run
	half   signInHalf                 // only while ready: a code is good for one swap
	swaps  bool                       // its code is being swapped: the loop does not end meanwhile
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
	half    signInHalf     // of a start
	address string         // of a start
	signIn  secrets.SignIn // of a finish, with its tokens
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
	issuerMismatch     signInError = "issuer_mismatch"
	codeRefused        signInError = "code_refused"
	tooLarge           signInError = "too_large"
)

// errNotThere is a server's 4xx: it has nothing at that address.
var errNotThere = errors.New("nothing there")

// takeSignIns takes an answer's items: one the block does not list with a
// sign-in at that address is failed and no server is asked, and one already
// answered gets the same answer. Any other start item is started in place of
// the connection's older one, and a finish item is finished when its sign-in
// is ready here, else failed. It first drops the pending sign-ins that are
// too old or that the block no longer lists that way.
func (l *loop) takeSignIns(servers []cinderline.McpServer, items []cinderline.McpServerSignInItem) {
	l.signInAnswers = nil // delivered
	for _, it := range items {
		redact.Add("connection sign-in", it.Code)
	}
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
		old := l.signIns[it.Name]
		same := old != nil && old.item.ID == it.ID
		switch {
		case !expected(it):
			l.p.Log.Warn("connection's sign-in refused: the project lists no such connection with a sign-in", "project", l.p.Config.Key, "connection", it.Name, "step", it.Step)
			l.signInAnswers = append(l.signInAnswers, failedSignIn(it.ID, refusedAddress))
		case same && it.Step == "finish" && old.answer.State == "ready":
			l.finishSignIn(old, it) // also while draining: the next loop has no half of it
		case same:
			if old.answer.State != "" {
				l.signInAnswers = append(l.signInAnswers, old.answer)
			}
		case it.Step == "finish":
			l.p.Log.Warn("connection's sign-in not finished: it was not started here, or the runner restarted meanwhile", "project", l.p.Config.Key, "connection", it.Name)
			l.signInAnswers = append(l.signInAnswers, failedSignIn(it.ID, codeRefused))
		case it.Step == "start" && !l.draining: // else the next loop starts it: this one would lose it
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

// startSignIn finds the sign-in address of the start item it.
func (l *loop) startSignIn(it cinderline.McpServerSignInItem) {
	s := &pendingSignIn{item: it, at: now()}
	if l.signIns == nil {
		l.signIns = map[string]*pendingSignIn{}
	}
	l.signIns[it.Name] = s
	l.p.Log.Info("connection's sign-in started", "project", l.p.Config.Key, "connection", it.Name, "url", it.URL)
	local := l.p.ProxyHosts
	l.askForSignIn(l.signInCtx, s, func(ctx context.Context) signInFound {
		half, address, err := findSignIn(ctx, guardedClient(local), local, it)
		return signInFound{of: s, half: half, address: address, err: err}
	})
}

// finishSignIn swaps the code of the finish item it for the tokens of s,
// which is ready. Its half is gone from here on, so nothing swaps twice, and
// the loop's end does not cancel the swap: the server takes the code once.
func (l *loop) finishSignIn(s *pendingSignIn, it cinderline.McpServerSignInItem) {
	half := s.half
	s.half, s.answer, s.swaps = signInHalf{}, cinderline.McpServerSignIn{}, true
	c := guardedClient(l.p.ProxyHosts)
	l.askForSignIn(context.WithoutCancel(l.signInCtx), s, func(ctx context.Context) signInFound { // bounded by the guarded client
		v, err := swapCode(ctx, c, half, s.item, it)
		return signInFound{of: s, signIn: v, err: err}
	})
}

// swapping says a code is being swapped, whose tokens the loop has to store.
func (l *loop) swapping() bool {
	for _, s := range l.signIns {
		if s.swaps {
			return true
		}
	}
	return false
}

// askForSignIn runs the requests of s beside the loop, until ctx is done; the
// loop gets what they came to on signInDone.
func (l *loop) askForSignIn(ctx context.Context, s *pendingSignIn, requests func(ctx context.Context) signInFound) {
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go func() {
		defer cancel()
		f := requests(ctx)
		select {
		case l.signInDone <- f:
		case <-ctx.Done(): // replaced, dropped, or the loop ended
		}
	}()
}

// foundSignIn keeps what a sign-in's requests came to, for the next report:
// the runner's half and the address, or the tokens, which it stores.
func (l *loop) foundSignIn(f signInFound) {
	s := f.of
	if l.signIns[s.item.Name] != s {
		return // replaced or dropped meanwhile
	}
	s.swaps = false
	log := l.p.Log.With("project", l.p.Config.Key, "connection", s.item.Name)
	err := f.err
	if err == nil && f.address == "" {
		err = l.storeSignIn(s.item, f.signIn)
	}
	switch {
	case err != nil:
		why := signInReason(err)
		log.Warn("connection's sign-in failed", "reason", string(why), "err", err)
		s.answer = failedSignIn(s.item.ID, why)
	case f.address != "":
		log.Info("connection's sign-in waits for the admin's approval")
		s.half = f.half
		s.answer = cinderline.McpServerSignIn{ID: s.item.ID, State: "ready", AuthorizationURL: f.address}
	default:
		log.Info("connection signed in", "url", s.item.URL)
		s.answer = cinderline.McpServerSignIn{ID: s.item.ID, State: "done"}
	}
	l.signInAnswers = append(l.signInAnswers, s.answer)
}

// storeSignIn stores v for it's connection, in place of an older sign-in,
// which stays when v is not stored.
func (l *loop) storeSignIn(it cinderline.McpServerSignInItem, v secrets.SignIn) error {
	p, c := l.p, config.Connection{Name: it.Name, URL: it.URL, SignIn: true}
	err := p.storedSignIn(c, v, p.Secrets.SetSignIn(p.Config, c, v))
	if errors.Is(err, secrets.ErrTooLarge) {
		return fmt.Errorf("%w: %w", tooLarge, err)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", codeRefused, err) // the contract's nearest: start again
	}
	return nil
}

// storedSignIn is err, what storing v for c gave, or nil when v is the one
// served all the same. An older copy left in the fallback file is served
// before v, so then err stays (CLR-601).
func (p *Project) storedSignIn(c config.Connection, v secrets.SignIn, err error) error {
	if err == nil {
		return nil
	}
	if held, _, herr := p.Secrets.SignIn(p.Config, c); herr != nil || held.AccessToken != v.AccessToken || held.RenewalToken != v.RenewalToken {
		return err
	}
	p.Log.Warn("connection's sign-in stored, with an error", "project", p.Config.Key, "connection", c.Name, "err", err)
	return nil
}

// signInReason is the reason to report for the error of a sign-in.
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
	u, err := canonical(it.URL)
	if err != nil {
		return fail("the connection's address", err)
	}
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

// canonical is a connection's address in the form the resource parameter
// needs, the same in the sign-in address and in every token request.
func canonical(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, refusedAddress
	}
	u.Host, u.Fragment, u.RawFragment = strings.ToLower(u.Host), "", ""
	return u, nil
}

// maxTokenLife caps a token's named life, so no number overflows.
const maxTokenLife = 10 * 365 * 24 * time.Hour

// swapCode checks the browser's return, the item finish, against half and
// swaps its code for tokens at the recorded token address. start is the
// sign-in's start item. Its error is as findSignIn's.
func swapCode(ctx context.Context, c *http.Client, half signInHalf, start, finish cinderline.McpServerSignInItem) (secrets.SignIn, error) {
	v := half.signIn
	fail := func(what string, err error) (secrets.SignIn, error) {
		return secrets.SignIn{}, fmt.Errorf("%s: %w", what, err)
	}
	// Before the code goes anywhere, and as plain strings: no form of the
	// issuer but the recorded one counts.
	if finish.Iss == nil && half.namesIssuer || finish.Iss != nil && *finish.Iss != v.Issuer {
		return fail("the browser's return", issuerMismatch)
	}
	v, err := askForTokens(ctx, c, v, start.URL, url.Values{
		"grant_type": {"authorization_code"}, "code": {finish.Code}, "code_verifier": {half.verifier}, "redirect_uri": {start.RedirectURI},
	})
	if errors.Is(err, errNotThere) {
		err = codeRefused
	}
	if err != nil {
		return fail("the swap of the one-time code", err)
	}
	return v, nil
}

// errGrantOver is a sign-in server's invalid_grant: what the token request
// was made with, a one-time code or a renewal token, is no longer valid.
var errGrantOver = fmt.Errorf("no longer valid: %w", errNotThere)

// askForTokens sends form, with v's client and the connection's address as
// resource, to v's token address, and returns v with the tokens of the
// answer; v's renewal token stays where the answer has none. Its error is as
// findSignIn's, and errNotThere also for an answer without an access token.
func askForTokens(ctx context.Context, c *http.Client, v secrets.SignIn, address string, form url.Values) (secrets.SignIn, error) {
	fail := func(err error) (secrets.SignIn, error) { return secrets.SignIn{}, err }
	resource, err := canonical(address)
	if err != nil {
		return fail(err)
	}
	form.Set("client_id", v.ClientID)
	form.Set("resource", resource.String())
	if v.ClientSecret != "" {
		// shortcut: in the body, which every OAuth 2.1 server must take
		// (2.4.1); keep the registration's method if one takes only Basic.
		form.Set("client_secret", v.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fail(refusedAddress)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var got struct {
		AccessToken  string      `json:"access_token"`
		Type         string      `json:"token_type"`
		ExpiresIn    json.Number `json:"expires_in"` // takes a number in quotes too
		RenewalToken string      `json:"refresh_token"`
		Error        string      `json:"error"`
	}
	begun := now()
	err = send(c, req, &got)
	redact.Add("connection sign-in", got.AccessToken)
	redact.Add("connection sign-in", got.RenewalToken)
	switch {
	case (err == nil && got.AccessToken == "" || err == errNotThere) && got.Error == "invalid_grant":
		return fail(errGrantOver)
	case err == nil && got.AccessToken == "":
		return fail(errNotThere)
	case err != nil:
		return fail(err)
	case !strings.EqualFold(got.Type, "Bearer"):
		return fail(fmt.Errorf("tokens of a type the gateway does not know: %w", unreachable))
	}
	v.AccessToken, v.RenewalToken, v.Ends = got.AccessToken, cmp.Or(got.RenewalToken, v.RenewalToken), time.Time{}
	if s, _ := got.ExpiresIn.Float64(); s > 0 { // else the server named no end
		v.Ends = begun.Add(time.Duration(min(s, maxTokenLife.Seconds()) * float64(time.Second))).UTC().Truncate(time.Second)
	}
	return v, nil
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

// ask sends one request, with a JSON body or none, to address, as send.
func ask(ctx context.Context, c *http.Client, method, address string, body []byte, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return refusedAddress
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return send(c, req, v)
}

// send sends req and decodes the JSON of its 200 or 201 into v, and what
// there is of it in a 4xx, for a reason. Its error is errNotThere,
// refusedAddress or unreachable.
func send(c *http.Client, req *http.Request, v any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return asked(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated:
	case resp.StatusCode/100 == 4 && resp.StatusCode != http.StatusTooManyRequests:
		_ = json.NewDecoder(resp.Body).Decode(v) // a token address says why, if it says anything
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
