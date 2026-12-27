// Package cinderline is the runner's client for the app's runner API
// (docs/runner-api/openapi.yaml, decision 2026-11-16-runner-protocol-v2):
// Poll, Next, DownloadAttachment, DownloadSkillBundle, AddAttachments, Setup
// and Prove, and the outbox of Next requests that could not be delivered.
//
// The runner token and agent tokens never appear in its logs or errors: it
// logs only method, path and status, and errors carry only the operation,
// the status code and the server's message.
package cinderline

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rodo-software/cinderline-runner/internal/name"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// Header names.
var (
	runnerVersionHeader = name.Name + "-Runner-Version"
	instanceHeader      = name.Name + "-Runner-Instance"
	apiVersionHeader    = name.Name + "-Api-Version"
)

// maxRetryAfter caps a Retry-After, so a bad value cannot stall the runner for good.
const maxRetryAfter = time.Hour

// UpgradeRequiredError is a 426: the app needs a newer runner.
type UpgradeRequiredError struct {
	MinimumRunnerVersion string
}

func (e *UpgradeRequiredError) Error() string {
	return "upgrade required: runner must be at least " + e.MinimumRunnerVersion
}

// ConflictError is a 409: the issue is not where the request expects it.
type ConflictError struct {
	Message string
	Status  string // the issue's status
}

func (e *ConflictError) Error() string {
	return "conflict: " + e.Message + " (status " + e.Status + ")"
}

// APIError is any other unexpected status.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string { return fmt.Sprintf("status %d: %s", e.StatusCode, e.Message) }

// MovedError is the 401 of a server whose workspace is on another one now
// (app decision 2026-12-27-workspace-moves). To is the new address as that
// server names it: untrusted, so nothing is sent there before the checks of
// decision 2026-12-27-follow-moved-workspace.
type MovedError struct{ To string }

func (e *MovedError) Error() string { return "the workspace moved to " + strconv.Quote(e.To) }

// unreadableError is a 200 whose JSON could not be read or decoded: the
// connection dropped or stalled in mid-body, or a proxy answered with a page
// of its own. It says nothing about whether the app took the request.
type unreadableError struct{ err error }

func (e *unreadableError) Error() string { return "decode response: " + e.err.Error() }
func (e *unreadableError) Unwrap() error { return e.err }

// Unavailable reports whether err means the app did not answer for now: no
// answer, a timeout, a 200 that cannot be read, a 5xx, 408 or 429, as during
// a deploy or under load. Waiting may help; any other answer will not change
// by waiting.
func Unavailable(err error) bool {
	var unreadable *unreadableError
	if errors.As(err, &unreadable) {
		return true
	}
	var api *APIError
	if errors.As(err, &api) {
		return api.StatusCode >= 500 || api.StatusCode == http.StatusRequestTimeout || api.StatusCode == http.StatusTooManyRequests
	}
	var u *url.Error
	return errors.As(err, &u)
}

// UploadRetryable reports whether an AddAttachments error means the request
// surely did not arrive, so sending it again cannot attach the files twice:
// a failed dial, a 503 or a 429. A timeout, a reset connection in
// mid-request, or a 502/504 is not retried: the app may have stored the
// files, and the upload carries no id to de-duplicate with
// (decision 2026-12-16-outbox-upload-retry). Unavailable stays for poll and
// next, whose requests carry an id.
func UploadRetryable(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.StatusCode == http.StatusServiceUnavailable || api.StatusCode == http.StatusTooManyRequests
	}
	var u *url.Error
	if !errors.As(err, &u) {
		return false
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// AnotherInstance reports whether err is a 423: another instance of the
// runner is active on this runner token and online, so this one stands by
// (decision 2026-12-05-one-active-runner). Told by the status only, never
// by the message (app decision 2026-11-30-app-texts-as-data).
func AnotherInstance(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.StatusCode == http.StatusLocked
}

// Undelivered reports whether err means the app did not take a request it may
// take later, unchanged: it did not answer, another instance of the runner is
// active, it needs a newer runner first, or the workspace moved and its new
// server takes the request. A run's report is then kept in the outbox.
func Undelivered(err error) bool {
	var upgrade *UpgradeRequiredError
	var moved *MovedError
	return Unavailable(err) || AnotherInstance(err) || errors.As(err, &upgrade) || errors.As(err, &moved)
}

// Client talks to one instance with one runner token. Set its fields before
// first use; after that it is safe for concurrent use.
type Client struct {
	HTTP    *http.Client
	Log     *slog.Logger  // one debug line per request
	Timeout time.Duration // per request, except a download
	// Outbox is the file of the Next requests that could not be delivered;
	// empty keeps them in memory only.
	Outbox string
	// Instance is the daemon's runner instance id, sent on every request;
	// empty, as for the CLI's own requests, sends none.
	Instance string

	base, token, version string

	mu      sync.Mutex
	retryAt time.Time // no request before this: the latest Retry-After

	outMu  sync.Mutex
	loaded bool
	queued []Queued
	failed error // the counted failure the last replay stopped at, until a poll is answered
}

// New returns a client for the instance at baseURL, e.g. https://cinderline.example.com.
func New(baseURL, token, version string) *Client {
	return &Client{
		HTTP:    &http.Client{},
		Log:     slog.Default(),
		Timeout: 30 * time.Second,
		base:    strings.TrimRight(baseURL, "/") + "/api/runner/v2",
		token:   token,
		version: version,
	}
}

// Version is the runner's version, as it sends it on every request.
func (c *Client) Version() string { return c.version }

// Poll sends the runner's report and what it holds, and returns what to do.
// Report error messages and the texts of failed checks are redacted, and
// everything is cut to the app's limits: the first entries of a list are sent.
func (c *Client) Poll(ctx context.Context, r PollRequest) (PollAnswer, error) {
	errs := make([]ReportError, 0, len(r.Report.Errors)) // a copy: the caller's slice stays
	for _, e := range first(r.Report.Errors, maxErrors) {
		e.Message, e.Issue = clip(redact.String(e.Message), MaxErrorMessage), clip(e.Issue, maxRef)
		e.MessageCode, e.MessageValues = codedAsIs(e.MessageCode, e.MessageValues, MaxErrorMessage)
		errs = append(errs, e)
	}
	r.Report.Errors = errs
	r.Report.RunnerVersion = clip(r.Report.RunnerVersion, maxName)
	clients := make([]ReportClient, 0, len(r.Report.Clients))
	for _, cl := range first(r.Report.Clients, maxClients) {
		cl.Name = clip(cl.Name, maxName)
		if cl.Version != nil {
			v := clip(*cl.Version, maxName)
			cl.Version = &v
		}
		cl.Models = modelIDs(cl.Models, maxClientModel)
		clients = append(clients, cl)
	}
	r.Report.Clients = clients
	r.Report.Environments = first(r.Report.Environments, maxEnvironments)
	r.Report.ModelProviders = fitting(r.Report.ModelProviders, maxProviders, maxProviderName)
	var free []string // nil when none, so the field is left out
	for _, n := range r.Report.FreeProviders {
		if len(free) < maxProviders && n != "openrouter" && slices.Contains(r.Report.ModelProviders, n) {
			free = append(free, n)
		}
	}
	r.Report.FreeProviders = free
	models := []ProviderModels{}
	for _, pm := range r.Report.ProviderModels {
		if len(models) < maxProviderModels && utf8.RuneCountInString(pm.Provider) <= maxProviderName {
			if pm.Models = modelIDs(pm.Models, maxProviderModel); pm.Models == nil {
				pm.Models = []string{} // the app needs the key
			}
			models = append(models, pm)
		}
	}
	r.Report.ProviderModels = models
	r.ProviderPlaces = slices.Clone(first(r.ProviderPlaces, maxProviders))
	for i, p := range r.ProviderPlaces {
		r.ProviderPlaces[i].Free = min(p.Free, maxFreePlaces)
	}
	r.Running = refs(r.Running, maxRunning)
	// Only runs of running may wait, so it fits running's limit too.
	r.Waiting = slices.DeleteFunc(slices.Clone(r.Waiting), func(w WaitingRun) bool { return !slices.Contains(r.Running, w.Ref) })
	r.Held = refs(r.Held, maxListed)
	if r.Review != nil {
		review := []ReviewFact{}
		for _, f := range r.Review {
			if len(review) < maxListed && utf8.RuneCountInString(f.Ref) <= maxRef {
				f.Conflicts = redactClipAll(f.Conflicts, maxConflicts, maxText)
				f.Checks = checks(f.Checks)
				f.Reason = reason(f.Reason)
				f.ReasonCode, f.ReasonValues = coded(f.Reason != nil, f.ReasonCode, f.ReasonValues, maxReason)
				review = append(review, f)
			}
		}
		r.Review = review
	}
	if r.MergeChecks != nil {
		checked := []MergeCheckFact{}
		for _, f := range r.MergeChecks {
			if len(checked) < maxListed && utf8.RuneCountInString(f.Ref) <= maxRef {
				f.Conflicts = redactClipAll(f.Conflicts, maxConflicts, maxText)
				f.Checks = checks(f.Checks)
				f.Reason = reason(f.Reason)
				f.ReasonCode, f.ReasonValues = coded(f.Reason != nil, f.ReasonCode, f.ReasonValues, maxReason)
				checked = append(checked, f)
			}
		}
		r.MergeChecks = checked
	}
	r.CancelMerges = refs(r.CancelMerges, maxListed)
	r.Diverged = diverged(r.Diverged)
	var out PollAnswer
	err := c.call(ctx, "poll", "POST", "/poll", r, &out)
	if err == nil {
		c.countFailed()
	}
	return out, err
}

// Setup sends the setup request of a runner that holds a setup code, which
// is the client's token, and returns the window's state (decision
// 2026-12-21-setup-window). It sends no instance id, as no runner token is
// behind it. One try.
func (c *Client) Setup(ctx context.Context, r SetupRequest) (SetupAnswer, error) {
	var out SetupAnswer
	err := c.call(ctx, "setup", "POST", "/setup", r, &out)
	return out, err
}

// Project asks which project the token belongs to, with a poll that carries
// no report: the app then stores, blocks and offers nothing. For add, key and rename.
func (c *Client) Project(ctx context.Context) (Project, error) {
	var out PollAnswer
	err := c.call(ctx, "poll", "POST", "/poll", struct{}{}, &out)
	return out.Project, err
}

// Leave tells the app this instance stops cleanly, with a poll that carries
// no report and `leaving`, so the app frees the runner token at once
// (decision 2026-12-05-one-active-runner). One try, as every call.
func (c *Client) Leave(ctx context.Context) error {
	var out PollAnswer
	return c.call(ctx, "leaving poll", "POST", "/poll", struct {
		Leaving bool `json:"leaving"`
	}{true}, &out)
}

// Prove asks the server at https://<host>, with hc, to prove that it has the
// client's runner token, and is nil only when its proof is right (app
// decision 2026-12-27-workspace-moves). host is the name hc connects to, in
// lower case. The server is not trusted yet: it gets the token's id and never
// a part of the secret, so this shares no request code with the calls that
// send the token.
func (c *Client) Prove(ctx context.Context, hc *http.Client, host string) error {
	id, secret, _ := strings.Cut(c.token, "|")
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 || secret == "" {
		return errors.New("this runner token has no id to ask a proof for")
	}
	random := make([]byte, 32)
	rand.Read(random) // never fails
	nonce := hex.EncodeToString(random)
	body, err := json.Marshal(ProofRequest{TokenID: n, Nonce: nonce})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+host+"/api/runner/v2/proof", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(runnerVersionHeader, c.version)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.Log.Debug("runner api request", "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode, "host", host)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server gave no proof (status %d)", resp.StatusCode)
	}
	var out ProofResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return errors.New("the server's proof cannot be read")
	}
	if !hmac.Equal([]byte(out.Proof), []byte(proof(secret, nonce, host))) {
		return errors.New("the server's proof is wrong: it does not have this runner's token")
	}
	return nil
}

// proof is the proof of the contract's /proof: the key is the hex text of
// the SHA-256 of the token's secret, not its bytes.
func proof(secret, nonce, host string) string {
	key := sha256.Sum256([]byte(secret))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(key[:])))
	mac.Write([]byte(nonce + "\n" + host))
	return hex.EncodeToString(mac.Sum(nil))
}

// Next reports the step the runner just did in the run of the top-level
// issue ref and returns the next one. One try: the caller decides on
// retries. The texts it sends are redacted.
func (c *Client) Next(ctx context.Context, ref string, r NextRequest) (NextAnswer, error) {
	var out NextAnswer
	err := c.call(ctx, "next", "POST", "/runs/"+url.PathEscape(ref)+"/next", redacted(r), &out)
	return out, err
}

// redacted is r with the texts that can hold an agent's output or an error
// redacted, the error's URLs replaced, and every text and list cut to the
// app's limits: a tail keeps its end, anything else its start. The caller's
// r is not changed.
func redacted(r NextRequest) NextRequest {
	text := func(s *string, n int) *string {
		if s == nil {
			return nil
		}
		v := clip(redact.String(*s), n)
		return &v
	}
	if r.Last != nil {
		l := *r.Last
		if l.Error != nil {
			// The app quotes it to agents, which get no forge URL (CL
			// decision 2026-11-25-forge-off-limits-for-agents).
			e := noURLs(*l.Error)
			l.Error = &e
		}
		l.Error, l.Report, l.Commits = text(l.Error, maxStepError), text(l.Report, maxLongText), text(l.Commits, maxLongText)
		l.PullRequest, l.Commit, l.Merged = text(l.PullRequest, maxURL), text(l.Commit, maxCommit), text(l.Merged, maxPath)
		if l.Tail != nil {
			v := clipTail(redact.String(*l.Tail), maxTail)
			l.Tail = &v
		}
		// A file's name is the agent's text, so it may hold a value too.
		l.Conflicts = redactClipAll(l.Conflicts, maxConflicts, maxText)
		l.Checks = checks(l.Checks)
		l.Reason = reason(l.Reason)
		l.ErrorCode, l.ErrorValues = coded(l.Error != nil, l.ErrorCode, l.ErrorValues, maxStepError)
		l.ReasonCode, l.ReasonValues = coded(l.Reason != nil, l.ReasonCode, l.ReasonValues, maxReason)
		if l.Secrets != nil {
			found := make([]StepSecret, 0, min(len(l.Secrets), maxSecrets))
			for _, f := range first(l.Secrets, maxSecrets) {
				// A file's name is the agent's text, so it may hold a value too.
				f.Kind, f.Commit, f.Path = clip(f.Kind, maxName), clip(f.Commit, maxCommit), text(f.Path, maxText)
				found = append(found, f)
			}
			l.Secrets = found
		}
		l.CIFiles = redactClipAll(l.CIFiles, maxCIFiles, maxText)
		l.Refused, l.Opened = refused(l.Refused), opened(l.Opened)
		l.Issue, l.Agent = clip(l.Issue, maxIssue), text(l.Agent, maxName)
		if u := l.Usage; u != nil {
			v := *u
			v.Issue, v.Agent, v.Model = clip(v.Issue, maxIssue), clip(v.Agent, maxName), text(v.Model, maxName)
			// Left out rather than redacted or clipped: either would name another model.
			if m := v.ServedModel; m != nil && (utf8.RuneCountInString(*m) > maxName || redact.String(*m) != *m) {
				v.ServedModel = nil
			}
			v.Tools = nil
			for _, t := range u.Tools {
				// Left out rather than redacted or clipped: either would count another tool.
				if len(v.Tools) < maxTools && t.Name != "" && utf8.RuneCountInString(t.Name) <= maxName && redact.String(t.Name) == t.Name && t.Calls > 0 {
					v.Tools = append(v.Tools, ToolCalls{t.Name, min(t.Calls, maxToolCalls)})
				}
			}
			l.Usage = &v
		}
		r.Last = &l
	}
	sessions := make([]Session, 0, len(r.Sessions))
	for _, s := range first(r.Sessions, maxSessions) {
		s.Issue, s.Agent = clip(s.Issue, maxIssue), clip(s.Agent, maxName)
		sessions = append(sessions, s)
	}
	r.Sessions = sessions
	w := r.Workspace
	w.Notes = make([]string, 0, len(w.Notes))
	for _, n := range first(r.Workspace.Notes, maxNotes) {
		w.Notes = append(w.Notes, clip(redact.String(n), maxText))
	}
	w.NoteCodes = nil
	for _, n := range first(r.Workspace.NoteCodes, len(w.Notes)) {
		var nc *NoteCode
		if n != nil {
			if code, vs := codedAsIs(n.Code, n.Values, maxText); code != "" {
				nc = &NoteCode{code, vs}
			}
		}
		w.NoteCodes = append(w.NoteCodes, nc)
	}
	w.Branch, w.Base = clip(w.Branch, maxPath), clip(w.Base, maxPath)
	w.ExtraRepositories = make([]WorkspaceRepository, 0, len(r.Workspace.ExtraRepositories))
	for _, e := range first(r.Workspace.ExtraRepositories, maxWorkspaceList) {
		w.ExtraRepositories = append(w.ExtraRepositories, WorkspaceRepository{Path: clip(e.Path, maxPath), URL: clip(e.URL, maxURL)})
	}
	w.LinkedProjects = make([]WorkspaceLink, 0, len(r.Workspace.LinkedProjects))
	for _, l := range first(r.Workspace.LinkedProjects, maxWorkspaceList) {
		w.LinkedProjects = append(w.LinkedProjects, WorkspaceLink{Key: clip(l.Key, maxKey), Paths: clipAll(l.Paths, maxWorkspaceList, maxPath)})
	}
	w.Skills = nil
	for _, s := range first(r.Workspace.Skills, maxSkills) {
		w.Skills = append(w.Skills, SkillState{Name: clip(s.Name, maxSkillName), State: s.State})
	}
	w.LibrarySkills = nil
	for _, s := range first(r.Workspace.LibrarySkills, maxSkills) {
		w.LibrarySkills = append(w.LibrarySkills, SkillState{Name: clip(s.Name, maxSkillName), State: s.State})
	}
	r.Workspace = w
	return r
}

// MaxAttachmentBytes caps one attachment's download: the app allows 10 MB per issue.
const MaxAttachmentBytes = 11 << 20

var errTooLarge = errors.New("attachment larger than " + strconv.Itoa(MaxAttachmentBytes>>20) + " MB")

// downloadTimeout is per attachment: 10 MB on a slow line takes longer than Timeout.
const downloadTimeout = 5 * time.Minute

// DownloadAttachment streams attachment id of issue ref to a new file at
// path, refusing more than MaxAttachmentBytes; on an error the file is
// removed. The URL is built from ref and id, so the runner token only ever
// goes to the instance's own API.
func (c *Client) DownloadAttachment(ctx context.Context, ref string, id int, path string) error {
	if err := c.Pause(ctx); err != nil {
		return fmt.Errorf("downloadAttachment: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := c.request(ctx, "downloadAttachment", "GET", "/issues/"+url.PathEscape(ref)+"/attachments/"+strconv.Itoa(id), nil)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // read by the container's agent user
	if err != nil {
		return err
	}
	err = c.send(req, "downloadAttachment", &capped{w: f, n: MaxAttachmentBytes})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// MaxSkillBundleBytes caps one library skill's bundle, the app's limit.
const MaxSkillBundleBytes = 8 << 20

// DownloadSkillBundle streams the skill bundle with hash sha256 (checked
// lower-case hex) to a new file at path, which must be exactly size bytes;
// on an error the file is removed. The URL is built from the hash alone, so
// the runner token only ever goes to the instance's own API. The caller
// checks the hash.
func (c *Client) DownloadSkillBundle(ctx context.Context, sha256, path string, size int64) error {
	if err := c.Pause(ctx); err != nil {
		return fmt.Errorf("downloadSkillBundle: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := c.request(ctx, "downloadSkillBundle", "GET", "/skill-bundles/"+url.PathEscape(sha256), nil)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // read by the runner only
	if err != nil {
		return err
	}
	w := &capped{w: f, n: size}
	err = c.send(req, "downloadSkillBundle", w)
	switch {
	case errors.Is(err, errTooLarge):
		err = fmt.Errorf("downloadSkillBundle: longer than its size, %d bytes", size)
	case err == nil && w.n > 0:
		err = fmt.Errorf("downloadSkillBundle: %d bytes short of its size, %d bytes", w.n, size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// Upload is one file for AddAttachments: its part's file name, which the
// caller made safe, and the host file it reads.
type Upload struct {
	Name, Path string
}

// MaxUploadFiles and MaxUploadBytes are the app's limits on one issue's files
// (its AttachmentRules): over either it refuses the whole request.
const (
	MaxUploadFiles = 5
	MaxUploadBytes = 10 << 20
)

// AddAttachments attaches the files to issue ref in one multipart/form-data
// request (CL-648): each file a part named files[] with its name and type,
// 201 with no body being success. The body is built in full before the
// request, so a file that cannot be read sends nothing. One try, and no
// check of the app's limits (MaxUploadFiles, MaxUploadBytes): the caller
// decides on both.
func (c *Client) AddAttachments(ctx context.Context, ref string, files []Upload) error {
	if err := c.Pause(ctx); err != nil {
		return fmt.Errorf("addAttachments: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	buf := &bytes.Buffer{}
	w := multipart.NewWriter(buf)
	for _, f := range files {
		ctype := mime.TypeByExtension(filepath.Ext(f.Name))
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {multipart.FileContentDisposition("files[]", f.Name)},
			"Content-Type":        {ctype},
		})
		if err != nil {
			return fmt.Errorf("addAttachments: %w", err)
		}
		src, err := os.Open(f.Path)
		if err != nil {
			return fmt.Errorf("addAttachments: %w", err)
		}
		_, err = io.Copy(part, src)
		if cerr := src.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("addAttachments: %w", err)
		}
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("addAttachments: %w", err)
	}
	req, err := c.request(ctx, "addAttachments", "POST", "/issues/"+url.PathEscape(ref)+"/attachments", nil)
	if err != nil {
		return err
	}
	req.Body = io.NopCloser(bytes.NewReader(buf.Bytes()))
	req.ContentLength = int64(buf.Len())
	req.Header.Set("Content-Type", w.FormDataContentType())
	return c.send(req, "addAttachments", nil)
}

// capped writes to w and refuses to write more than n bytes in total.
type capped struct {
	w io.Writer
	n int64
}

func (c *capped) Write(p []byte) (int, error) {
	if int64(len(p)) > c.n {
		return 0, errTooLarge
	}
	c.n -= int64(len(p))
	return c.w.Write(p)
}

// call does one JSON request with the default timeout, after any Retry-After.
func (c *Client) call(ctx context.Context, op, method, path string, in, out any) error {
	if err := c.Pause(ctx); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := c.request(ctx, op, method, path, in)
	if err != nil {
		return err
	}
	return c.send(req, op, out)
}

// Pause waits until the latest Retry-After has passed, or ctx is done. It
// holds every request, not only the one refused: the app limits per token,
// and a 503 during a deploy means the whole app.
func (c *Client) Pause(ctx context.Context) error {
	c.mu.Lock()
	d := time.Until(c.retryAt)
	c.mu.Unlock()
	if d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// retryAfter parses a Retry-After value, whole seconds or an HTTP date, capped.
func retryAfter(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		// Clamped in seconds first, so a huge value cannot overflow the Duration.
		return time.Duration(min(max(n, 0), int64(maxRetryAfter/time.Second))) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(max(time.Until(t), 0), maxRetryAfter), true
	}
	return 0, false
}

func (c *Client) request(ctx context.Context, op, method, path string, in any) (*http.Request, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set(runnerVersionHeader, c.version)
	if c.Instance != "" {
		req.Header.Set(instanceHeader, c.Instance)
	}
	return req, nil
}

// send does req and decodes a 200 into out: JSON, or the bytes when out is
// an io.Writer. A nil out reads none: any 2xx is then success. Any other
// status becomes a typed error. Bodies are never put in errors or logs, only
// the server's message.
func (c *Client) send(req *http.Request, op string, out any) error {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()
	c.Log.Debug("runner api request", "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode, "api_version", resp.Header.Get(apiVersionHeader))

	if out == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil // no body to read, as for addAttachments' 201
	}

	if resp.StatusCode == http.StatusOK {
		if w, ok := out.(io.Writer); ok {
			_, err = io.Copy(w, resp.Body)
		} else if err = json.NewDecoder(resp.Body).Decode(out); err != nil {
			err = &unreadableError{err}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", op, err)
		}
		return nil
	}

	if d, ok := retryAfter(resp.Header.Get("Retry-After")); ok {
		c.mu.Lock()
		if t := time.Now().Add(d); t.After(c.retryAt) {
			c.retryAt = t
		}
		c.mu.Unlock()
	}
	var e struct {
		Message              string `json:"message"`
		Status               string `json:"status"`
		MinimumRunnerVersion string `json:"minimum_runner_version"`
		Code                 string `json:"code"`
		MovedTo              string `json:"moved_to"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&e) // a body that is not JSON leaves them empty
	switch {
	case resp.StatusCode == http.StatusUnauthorized && e.Code == "workspace_moved":
		err = &MovedError{To: clip(e.MovedTo, maxURL)}
	case resp.StatusCode == http.StatusUpgradeRequired:
		err = &UpgradeRequiredError{MinimumRunnerVersion: e.MinimumRunnerVersion}
	case resp.StatusCode == http.StatusConflict:
		err = &ConflictError{Message: e.Message, Status: e.Status}
	default:
		err = &APIError{StatusCode: resp.StatusCode, Message: e.Message}
	}
	return fmt.Errorf("%s: %w", op, err)
}
