package forge

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/rodo-software/cinderline-runner/internal/text"
)

// ErrNotScripted is returned when a method's queue is empty.
var ErrNotScripted = errors.New("fake forge: no scripted reply")

// RefusedError is a refusal of the forge named forge with status and
// message, for tests of other packages.
func RefusedError(forge string, status int, message string) error {
	return &apiError{forge: forge, status: status, message: message}
}

var _ Forge = (*Fake)(nil)

// Call is one recorded method call.
type Call struct {
	Method string
	Args   []any
}

// DefaultBranchReply is one scripted reply to DefaultBranch.
type DefaultBranchReply struct {
	Branch string
	Err    error
}

// PullRequestReply is one scripted reply to OpenPullRequest.
type PullRequestReply struct {
	PullRequest PullRequest
	Err         error
}

// FindReply is one scripted reply to FindPullRequest.
type FindReply struct {
	PullRequest PullRequest
	Found       bool
	Err         error
}

// MergeStateReply is one scripted reply to MergeState.
type MergeStateReply struct {
	State           MergeState
	Head            string
	URL             string
	Target          string
	Running         bool
	Failed          []Check
	Unscheduled     string
	UnscheduledCode text.Coded
	Conflict        bool
	Unmergeable     bool
	MergeStatus     string
	Err             error
}

// CheckLogReply is one scripted reply to CheckLog.
type CheckLogReply struct {
	Log string
	Err error
}

// Fake is a scripted Forge. Fill the queues before use; each call pops the
// next reply in order and is recorded. An empty queue returns the zero value
// and ErrNotScripted.
type Fake struct {
	DefaultBranches []DefaultBranchReply
	PullRequests    []PullRequestReply
	Bodies          []error // replies to SetBody
	Finds           []FindReply
	Merges          []error // replies to RequestMerge
	Cancels         []error // replies to CancelMerge
	MergeStates     []MergeStateReply
	CheckLogs       []CheckLogReply

	mu    sync.Mutex
	calls []Call
}

// Calls returns the calls made so far, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

func (f *Fake) record(method string, args ...any) {
	f.calls = append(f.calls, Call{method, args})
}

func (f *Fake) DefaultBranch(_ context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DefaultBranch")
	if len(f.DefaultBranches) == 0 {
		return "", fmt.Errorf("%w for DefaultBranch", ErrNotScripted)
	}
	r := f.DefaultBranches[0]
	f.DefaultBranches = f.DefaultBranches[1:]
	return r.Branch, r.Err
}

func (f *Fake) OpenPullRequest(_ context.Context, in PullRequestInput) (PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("OpenPullRequest", in)
	if len(f.PullRequests) == 0 {
		return PullRequest{}, fmt.Errorf("%w for OpenPullRequest", ErrNotScripted)
	}
	r := f.PullRequests[0]
	f.PullRequests = f.PullRequests[1:]
	return r.PullRequest, r.Err
}

func (f *Fake) SetBody(_ context.Context, pr PullRequest, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SetBody", pr, body)
	if len(f.Bodies) == 0 {
		return fmt.Errorf("%w for SetBody", ErrNotScripted)
	}
	err := f.Bodies[0]
	f.Bodies = f.Bodies[1:]
	return err
}

func (f *Fake) FindPullRequest(_ context.Context, branch, base string) (PullRequest, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("FindPullRequest", branch, base)
	if len(f.Finds) == 0 {
		return PullRequest{}, false, fmt.Errorf("%w for FindPullRequest", ErrNotScripted)
	}
	r := f.Finds[0]
	f.Finds = f.Finds[1:]
	return r.PullRequest, r.Found, r.Err
}

func (f *Fake) RequestMerge(_ context.Context, pr PullRequest, now bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("RequestMerge", pr, now)
	if len(f.Merges) == 0 {
		return fmt.Errorf("%w for RequestMerge", ErrNotScripted)
	}
	err := f.Merges[0]
	f.Merges = f.Merges[1:]
	return err
}

func (f *Fake) CancelMerge(_ context.Context, pr PullRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CancelMerge", pr)
	if len(f.Cancels) == 0 {
		return fmt.Errorf("%w for CancelMerge", ErrNotScripted)
	}
	err := f.Cancels[0]
	f.Cancels = f.Cancels[1:]
	return err
}

func (f *Fake) MergeState(_ context.Context, branch, base string, merge bool) (PullState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("MergeState", branch, base, merge)
	if len(f.MergeStates) == 0 {
		return PullState{}, fmt.Errorf("%w for MergeState", ErrNotScripted)
	}
	r := f.MergeStates[0]
	f.MergeStates = f.MergeStates[1:]
	return PullState{State: r.State, Head: r.Head, URL: r.URL, Target: r.Target, Running: r.Running, Failed: r.Failed, Unscheduled: r.Unscheduled, UnscheduledCode: r.UnscheduledCode,
		Conflict: r.Conflict, Unmergeable: r.Unmergeable, MergeStatus: r.MergeStatus}, r.Err
}

// CompareURL is a page on forge.example; it is not recorded, as it asks
// the forge nothing.
func (f *Fake) CompareURL(start, branch string) string {
	return "https://forge.example/compare/" + start + "..." + branch
}

func (f *Fake) CheckLog(_ context.Context, c Check) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CheckLog", c)
	if len(f.CheckLogs) == 0 {
		return "", fmt.Errorf("%w for CheckLog", ErrNotScripted)
	}
	r := f.CheckLogs[0]
	f.CheckLogs = f.CheckLogs[1:]
	return r.Log, r.Err
}
