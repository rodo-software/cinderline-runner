package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
)

// ErrNotScripted is returned when a method's queue is empty.
var ErrNotScripted = errors.New("fake workspace: no scripted reply")

var _ Workspace = (*Fake)(nil)

// Call is one recorded method call.
type Call struct {
	Method string
	Args   []any
}

// PrepareReply is one scripted reply to Prepare.
type PrepareReply struct {
	Dir   string
	Start string // the commit a new branch started from; "": continued (Prepare only)
	Err   error
}

// DiffReply is one scripted reply to Diff.
type DiffReply struct {
	Diff Diff
	Err  error
}

// ChangedFilesReply is one scripted reply to ChangedFiles.
type ChangedFilesReply struct {
	Base  string
	Files []string
	Err   error
}

// CommitReply is one scripted reply to Commit.
type CommitReply struct {
	Committed bool
	Err       error
}

// MergeBaseReply is one scripted reply to MergeBase or Conflicts.
type MergeBaseReply struct {
	Conflicts []string
	Err       error
}

// IsAncestorReply is one scripted reply to IsAncestor.
type IsAncestorReply struct {
	Yes bool
	Err error
}

// HeadReply is one scripted reply to Head.
type HeadReply struct {
	Commit string
	Err    error
}

// StrandedReply is one scripted reply to Stranded.
type StrandedReply struct {
	Clones []Clone
	Err    error
}

// SaveReply is one scripted reply to SaveBranches.
type SaveReply struct {
	Saved []string
	Err   error
}

// BehindReply is one scripted reply to Behind.
type BehindReply struct {
	Branches []string
	Err      error
}

// HighestReply is one scripted reply to HighestTicket.
type HighestReply struct {
	Number int64
	Err    error
}

// BoolReply is one scripted reply to Clean, Changed, ConflictMarkers, SameTree or InBase.
type BoolReply struct {
	Yes bool
	Err error
}

// LogReply is one scripted reply to Log.
type LogReply struct {
	Log string
	Err error
}

// Fake is a scripted Workspace. Fill the queues before use; each call pops
// the next reply in order and is recorded. An empty queue returns the zero
// value and ErrNotScripted.
type Fake struct {
	Prepares     []PrepareReply // replies to Prepare, Refresh and Judge
	Commits      []CommitReply
	MergeBases   []MergeBaseReply
	Ancestors    []IsAncestorReply
	Trees        []BoolReply // replies to SameTree
	Diffs        []DiffReply
	ChangedLists []ChangedFilesReply
	InBases      []BoolReply
	Pushes       []error    // replies to Push and PushTo
	Found        [][]Secret // what each Push found, in order; none when empty
	Heads        []HeadReply
	ForgeHeads   []HeadReply
	Cleans       []BoolReply
	Changes      []BoolReply
	Markers      []BoolReply // replies to ConflictMarkers
	Resets       []error
	Logs         []LogReply
	Strandeds    []StrandedReply
	Saves        []SaveReply
	Behinds      []BehindReply
	Trials       []MergeBaseReply // replies to Conflicts
	Highests     []HighestReply   // replies to HighestTicket
	FastForwards []error
	Removes      []error
	Frees        []FreeReply
	Clones       []string // dirs List returns and Exists reports, besides those on disk
	ExistsErrs   []error  // what each Exists fails with, in order; nil or none left: it looks
	InitBaseErr  error    // what InitBase returns; it never pushes
	// Root is the host folder Folder makes each dir in, by its base name,
	// and Remove removes it from; "": Folder is not scripted.
	Root string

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

// pop records the call and takes the next reply from q; an empty queue
// gives the zero reply and ErrNotScripted.
func pop[T any](f *Fake, q *[]T, method string, args ...any) (T, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(method, args...)
	var r T
	if len(*q) == 0 {
		return r, fmt.Errorf("%w for %s", ErrNotScripted, method)
	}
	r, *q = (*q)[0], (*q)[1:]
	return r, nil
}

// InitBase returns InitBaseErr: every run calls it, so it needs no script.
func (f *Fake) InitBase(_ context.Context, base string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("InitBase", base)
	return false, f.InitBaseErr
}

func (f *Fake) Prepare(_ context.Context, branch, base, start string, isolate bool) (string, string, error) {
	args := []any{branch, base}
	if start != "" { // recorded only when given, as most runs give none
		args = append(args, start)
	}
	if isolate { // the same
		args = append(args, "isolate")
	}
	r, err := pop(f, &f.Prepares, "Prepare", args...)
	return r.Dir, r.Start, cmp.Or(err, r.Err)
}

func (f *Fake) Refresh(_ context.Context, branch, base string) (string, error) {
	r, err := pop(f, &f.Prepares, "Refresh", branch, base)
	return r.Dir, cmp.Or(err, r.Err)
}

func (f *Fake) Judge(_ context.Context, branch, start string, entries []Entry) (string, error) {
	r, err := pop(f, &f.Prepares, "Judge", branch, start, fmt.Sprint(entries))
	return r.Dir, cmp.Or(err, r.Err)
}

func (f *Fake) Commit(_ context.Context, dir, author, message string) (bool, error) {
	r, err := pop(f, &f.Commits, "Commit", dir, author, message)
	return r.Committed, cmp.Or(err, r.Err)
}

func (f *Fake) MergeBase(_ context.Context, dir, base, author string, isolate bool) ([]string, error) {
	args := []any{dir, base, author}
	if isolate { // recorded only when set, as FastForward's
		args = append(args, "isolate")
	}
	r, err := pop(f, &f.MergeBases, "MergeBase", args...)
	return r.Conflicts, cmp.Or(err, r.Err)
}

func (f *Fake) IsAncestor(_ context.Context, dir, ancestor, descendant string) (bool, error) {
	r, err := pop(f, &f.Ancestors, "IsAncestor", dir, ancestor, descendant)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) SameTree(_ context.Context, dir, base string) (bool, error) {
	r, err := pop(f, &f.Trees, "SameTree", dir, base)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) Diff(_ context.Context, dir, start string) (Diff, error) {
	r, err := pop(f, &f.Diffs, "Diff", dir, start)
	return r.Diff, cmp.Or(err, r.Err)
}

func (f *Fake) ChangedFiles(_ context.Context, dir, base string) (string, []string, error) {
	r, err := pop(f, &f.ChangedLists, "ChangedFiles", dir, base)
	return r.Base, r.Files, cmp.Or(err, r.Err)
}

func (f *Fake) InBase(_ context.Context, dir, base string) (bool, error) {
	r, err := pop(f, &f.InBases, "InBase", dir, base)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) Push(_ context.Context, dir, branch, base, allowed string) ([]Secret, error) {
	r, err := pop(f, &f.Pushes, "Push", dir, branch, base, allowed)
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []Secret
	if len(f.Found) > 0 {
		found, f.Found = f.Found[0], f.Found[1:]
	}
	return found, cmp.Or(err, r)
}

func (f *Fake) PushTo(_ context.Context, dir, branch, base, allowed, to, lease string) ([]Secret, error) {
	r, err := pop(f, &f.Pushes, "PushTo", dir, branch, base, allowed, to, lease)
	return nil, cmp.Or(err, r)
}

func (f *Fake) ForgeHead(_ context.Context, branch string) (string, error) {
	r, err := pop(f, &f.ForgeHeads, "ForgeHead", branch)
	return r.Commit, cmp.Or(err, r.Err)
}

func (f *Fake) Head(_ context.Context, dir string) (string, error) {
	r, err := pop(f, &f.Heads, "Head", dir)
	return r.Commit, cmp.Or(err, r.Err)
}

func (f *Fake) Clean(_ context.Context, dir string) (bool, error) {
	r, err := pop(f, &f.Cleans, "Clean", dir)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) Changed(_ context.Context, dir, head string) (bool, error) {
	r, err := pop(f, &f.Changes, "Changed", dir, head)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) ConflictMarkers(_ context.Context, dir string, files []string) (bool, error) {
	r, err := pop(f, &f.Markers, "ConflictMarkers", dir, files)
	return r.Yes, cmp.Or(err, r.Err)
}

func (f *Fake) Reset(_ context.Context, dir, commit string) error {
	r, err := pop(f, &f.Resets, "Reset", dir, commit)
	return cmp.Or(err, r)
}

func (f *Fake) Log(_ context.Context, dir, base string) (string, error) {
	r, err := pop(f, &f.Logs, "Log", dir, base)
	return r.Log, cmp.Or(err, r.Err)
}

func (f *Fake) Stranded(_ context.Context) ([]Clone, error) {
	r, err := pop(f, &f.Strandeds, "Stranded")
	return r.Clones, cmp.Or(err, r.Err)
}

func (f *Fake) SaveBranches(_ context.Context, dir string) ([]string, error) {
	r, err := pop(f, &f.Saves, "SaveBranches", dir)
	return r.Saved, cmp.Or(err, r.Err)
}

func (f *Fake) Behind(_ context.Context, base string) ([]string, error) {
	r, err := pop(f, &f.Behinds, "Behind", base)
	return r.Branches, cmp.Or(err, r.Err)
}

func (f *Fake) Conflicts(_ context.Context, branch, base string) ([]string, error) {
	r, err := pop(f, &f.Trials, "Conflicts", branch, base)
	return r.Conflicts, cmp.Or(err, r.Err)
}

func (f *Fake) HighestTicket(_ context.Context, base string, keys []string) (int64, error) {
	r, err := pop(f, &f.Highests, "HighestTicket", base, keys)
	return r.Number, cmp.Or(err, r.Err)
}

// FreeReply is one scripted reply to Free.
type FreeReply struct {
	Bytes int64
	Err   error
}

// List returns Clones.
func (f *Fake) List(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("List")
	return slices.Clone(f.Clones), nil
}

// Exists reports whether dir exists on the host: tests make their clones
// with t.TempDir.
func (f *Fake) Exists(_ context.Context, dir string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Exists", dir)
	if len(f.ExistsErrs) > 0 {
		err := f.ExistsErrs[0]
		f.ExistsErrs = f.ExistsErrs[1:]
		if err != nil {
			return false, err
		}
	}
	_, err := os.Stat(dir)
	return err == nil || slices.Contains(f.Clones, dir), nil
}

func (f *Fake) FastForward(_ context.Context, dir, branch string, isolate bool) error {
	args := []any{dir, branch}
	if isolate { // recorded only when set, as Prepare's
		args = append(args, "isolate")
	}
	r, err := pop(f, &f.FastForwards, "FastForward", args...)
	return cmp.Or(err, r)
}

func (f *Fake) Remove(_ context.Context, dir string) error {
	r, err := pop(f, &f.Removes, "Remove", dir)
	if err = cmp.Or(err, r); err == nil && f.Root != "" {
		err = os.RemoveAll(filepath.Join(f.Root, path.Base(dir)))
	}
	return err
}

// Folder makes dir's folder under Root, keeping one that is there with keep.
func (f *Fake) Folder(_ context.Context, dir string, keep bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	args := []any{dir}
	if keep { // recorded only when set, as Prepare's isolate
		args = append(args, "keep")
	}
	f.record("Folder", args...)
	if f.Root == "" {
		return false, fmt.Errorf("%w for Folder", ErrNotScripted)
	}
	host := filepath.Join(f.Root, path.Base(dir))
	if _, err := os.Stat(host); keep && err == nil {
		return true, nil
	}
	if err := os.RemoveAll(host); err != nil {
		return false, err
	}
	return false, os.Mkdir(host, 0o755)
}

func (f *Fake) Free(_ context.Context) (int64, error) {
	r, err := pop(f, &f.Frees, "Free")
	return r.Bytes, cmp.Or(err, r.Err)
}
