package manage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// SetupCode is the runner's setup code, with the app's address it is for and
// its end: while it has not ended, the daemon asks the app with it whether
// there is something for this runner, the setup window (decision
// 2026-12-21-setup-window). The runner has one at a time. It is a secret:
// kept in the keychain or the fallback file, never in config.json, a log
// line, a transcript or the status.
type SetupCode struct {
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// codeLabel names the code in the redaction marker.
const codeLabel = "setup code"

// CheckSetupHours refuses a validity other than 1 or 24 hours, the two
// Willem chose (CL-943).
func CheckSetupHours(hours int) error {
	if hours != 1 && hours != 24 {
		return Field{"hours", Refused{fmt.Errorf("a setup code is valid 1 or 24 hours, not %d", hours)}}
	}
	return nil
}

// MakeSetupCode makes a new setup code for the app at url, valid hours from
// now, and stores it. An earlier code is ended first, as CloseSetupCode ends
// it, so it is in no request after this one is stored; when the keychain
// cannot say whether there is one, none is made. A refused url or hours is a
// Field.
func MakeSetupCode(ctx context.Context, sec *secrets.Secrets, version, url string, hours int, now time.Time) (SetupCode, error) {
	if err := CheckSetupHours(hours); err != nil {
		return SetupCode{}, err
	}
	url, err := CheckInstanceURL(url)
	if err != nil {
		return SetupCode{}, Field{"url", err}
	}
	if _, _, err := CloseSetupCode(ctx, sec, version, now); err != nil {
		return SetupCode{}, err
	}
	// The form the app accepts: cls_ and 32 random bytes in lower-case hex.
	b := make([]byte, 32)
	rand.Read(b)
	sc := SetupCode{Code: "cls_" + hex.EncodeToString(b), URL: url, ExpiresAt: now.Add(time.Duration(hours) * time.Hour).UTC().Truncate(time.Second)}
	redact.Add(codeLabel, sc.Code)
	v, err := json.Marshal(sc)
	if err != nil {
		return SetupCode{}, err
	}
	if _, err := sec.Set(secrets.Runner, secrets.SetupCode, string(v)); err != nil {
		return SetupCode{}, err
	}
	return sc, nil
}

// StoredSetupCode returns the runner's setup code and true while it has not
// ended at now; one that has ended is forgotten. The code is registered with
// redact.
func StoredSetupCode(sec *secrets.Secrets, now time.Time) (SetupCode, bool, error) {
	v, _, err := sec.Get(secrets.Runner, secrets.SetupCode)
	if errors.Is(err, secrets.ErrNotFound) {
		return SetupCode{}, false, nil
	}
	if err != nil {
		return SetupCode{}, false, err
	}
	var sc SetupCode
	if err := json.Unmarshal([]byte(v), &sc); err != nil || sc.Code == "" {
		return SetupCode{}, false, sec.Delete(secrets.Runner, secrets.SetupCode) // not one this runner wrote
	}
	redact.Add(codeLabel, sc.Code)
	if !now.Before(sc.ExpiresAt) {
		return SetupCode{}, false, ForgetSetupCode(sec, sc.Code)
	}
	return sc, true, nil
}

// CheckSetupCode returns nil while code is still the runner's setup code and
// has not ended at now, else why nothing may go through its window any more,
// also when that cannot be read.
func CheckSetupCode(sec *secrets.Secrets, code string, now time.Time) error {
	sc, ok, err := StoredSetupCode(sec, now)
	if err != nil {
		return err
	}
	if !ok || sc.Code != code {
		return errors.New("the setup code has ended, was closed or was replaced")
	}
	return nil
}

// ForgetSetupCode deletes the stored setup code when it is still code, so a
// code made meanwhile stays.
func ForgetSetupCode(sec *secrets.Secrets, code string) error {
	v, _, err := sec.Get(secrets.Runner, secrets.SetupCode)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var sc SetupCode
	if json.Unmarshal([]byte(v), &sc) == nil && sc.Code != code {
		return nil
	}
	return sec.Delete(secrets.Runner, secrets.SetupCode)
}

// CloseSetupCode ends the setup window at once: it forgets the code, so the
// daemon asks no more, then sends the app one last setup request with
// closing, best effort. It returns the code it closed (none: there was
// none, or it had ended) and notTold, why the app could not be told; err is
// a failure to forget the code.
func CloseSetupCode(ctx context.Context, sec *secrets.Secrets, version string, now time.Time) (closed SetupCode, notTold, err error) {
	sc, ok, err := StoredSetupCode(sec, now)
	if err != nil || !ok {
		return SetupCode{}, nil, err
	}
	if err := ForgetSetupCode(sec, sc.Code); err != nil {
		return SetupCode{}, nil, err
	}
	_, notTold = cinderline.New(sc.URL, sc.Code, version).Setup(ctx, cinderline.SetupRequest{ExpiresAt: sc.ExpiresAt, Closing: true})
	return sc, notTold, nil
}

// Codes of a refused setup window item, TextCode's results[].code (decision
// 2026-12-21-setup-window).
const (
	codeAlreadyAdded       = "already_added"
	codeRepositoryRefused  = "repository_refused"
	codeForgeRefused       = "forge_refused"
	codeRunnerTokenRefused = "runner_token_refused"
	codeRunnerTokenInUse   = "runner_token_in_use"
	codeStorageFailed      = "storage_failed"
	codeUnknownKind        = "unknown_kind"
)

// AddSetupItem does what item, from the setup window of sc, asks, and
// returns the result for the app and, with a refusal, why, for the runner's
// own log. An add_project item is added as AddProject, and so `add`, adds
// it, at sc's address: no field of the item names one. Nothing is added once
// ctx, the window, has ended, or sc was closed or replaced. The caller
// registers its tokens with redact as they arrive, also a refused item's.
func AddSetupItem(ctx context.Context, paths config.Paths, sec *secrets.Secrets, version string, sc SetupCode, item cinderline.SetupItem) (cinderline.SetupResult, error) {
	r := cinderline.SetupResult{ID: item.ID, Outcome: cinderline.SetupAdded}
	if item.Kind != cinderline.SetupAddProject {
		r.Outcome, r.Code = cinderline.SetupRefused, codeUnknownKind
		return r, fmt.Errorf("kind %q is not one this runner knows", item.Kind)
	}
	in := NewProject{URL: sc.URL, RunnerToken: item.RunnerToken, NoRepository: item.NoRepository, Repository: item.Repository, Forge: item.Forge, GitToken: item.GitToken}
	proj, err := Instance(ctx, in.URL, in.RunnerToken, version) // before the locks: it may take 30 seconds
	if err == nil {
		Writes.Lock()
		defer Writes.Unlock()
		var cfg *config.Config
		var unlock func()
		if cfg, unlock, err = loadToChange(paths); err == nil {
			defer unlock()
			// The window may have ended or been closed during the token check or the wait for the locks.
			if err = ctx.Err(); err == nil {
				err = CheckSetupCode(sec, sc.Code, time.Now())
			}
			if err == nil {
				_, _, err = addChecked(paths, sec, cfg, proj, in)
			}
		}
	}
	if err != nil {
		r.Outcome, r.Code = cinderline.SetupRefused, refusalCode(err)
	}
	return r, err
}

// refusalCode is the code of err, AddProject's refusal, by the check that
// made it.
func refusalCode(err error) string {
	var f Field
	var coded *text.Error
	switch {
	case errors.Is(err, ErrTokenInUse):
		return codeRunnerTokenInUse
	// "url" is the token check failing otherwise: the window's address was checked when its code was made.
	case errors.As(err, &f) && (f.Name == "runner_token" || f.Name == "url"):
		return codeRunnerTokenRefused
	case errors.As(err, &f) && f.Name == "forge":
		return codeForgeRefused
	case errors.As(err, &f): // repository, git_token
		return codeRepositoryRefused
	case errors.As(err, &coded) && coded.Code == codeAlreadyAdded:
		return codeAlreadyAdded
	default: // config.json or a token not stored
		return codeStorageFailed
	}
}
