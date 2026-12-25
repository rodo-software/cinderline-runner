package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// attachmentsDir is the host folder the agent containers of the run on ref
// mount read-only at workspace.AttachmentsPath. One per issue, as the
// project may run two issues at once (CLR-194): every run step with
// attachments refills it.
func attachmentsDir(state string, p config.Project, ref string) string {
	return filepath.Join(state, "attachments", p.ID(), ref)
}

// resetAttachments empties ref's attachments folder; it stays, so a bind
// mount never makes it as root.
func (p *Project) resetAttachments(ref string) error {
	dir := attachmentsDir(p.State, p.Config, ref)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755) // read by the container's agent user
}

// dropAttachments deletes ref's attachments and outbox folders, once its
// run's clone is gone (CLR-194): a removed run's files must not linger.
func (p *Project) dropAttachments(ctx context.Context, ref string) error {
	return errors.Join(os.RemoveAll(attachmentsDir(p.State, p.Config, ref)), p.removeOutbox(ctx, ref))
}

// DropFiles deletes the attachments, outbox and library skills folders of
// every issue of p, a project no longer in the config (CLR-566). They are
// named by p's ID alone: call it only when no other project has that ID.
func DropFiles(state string, p config.Project) error {
	var errs []error
	for _, dir := range []string{attachmentsDir(state, p, ""), outboxDir(state, p, ""), libraryDir(state, p, "")} {
		// The config allows any id without whitespace: one like ".." names a folder that is not p's.
		if filepath.Base(dir) != p.ID() {
			return fmt.Errorf("the id %q is no folder name, so its attachments, outbox and library skills folders are not removed", p.ID())
		}
		errs = append(errs, os.RemoveAll(dir))
	}
	return errors.Join(errs...)
}

// outboxDir is the host folder the agent containers of the run on ref mount
// writable at workspace.OutboxPath (CL-648): the regular files they leave
// directly in it go to the step's issue. One per run, as ref is the run's
// top-level issue and the project may run two issues at once (CLR-194).
func outboxDir(state string, p config.Project, ref string) string {
	return filepath.Join(state, "agent-outbox", p.ID(), ref)
}

// removeOutbox deletes ref's outbox folder. What an agent put in a folder it
// made there only the agent's user may delete, which on Linux need not be the
// runner's: when the runner cannot, a container empties the outbox first.
func (p *Project) removeOutbox(ctx context.Context, ref string) error {
	dir := outboxDir(p.State, p.Config, ref)
	err := os.RemoveAll(dir)
	if err == nil || p.emptyOutbox == nil {
		return err
	}
	if cerr := p.emptyOutbox(ctx, ref, dir); cerr != nil {
		return errors.Join(err, cerr)
	}
	return os.RemoveAll(dir)
}

// emptyOutbox deletes all in dir, the outbox folder of ref's run, from a
// container that runs as the agent's user. The chmod is for a folder whose
// write or search bit the agent took away.
func emptyOutbox(ctx context.Context, x workspace.Exec, project, ref, dir string) error {
	argv := append([]string{"docker", "run", "--rm"}, workspace.Labels(project, ref)...)
	_, err := x(ctx, nil, append(argv, "--network", "none", "--user", workspace.AgentUser, "-v", dir+":"+workspace.OutboxPath,
		"--entrypoint", "sh", workspace.GitImage, "-c",
		`find "$1" -mindepth 1 -type d -exec chmod u+rwx {} \;; find "$1" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +`, "sh", workspace.OutboxPath)...)
	return err
}

// resetOutbox empties ref's outbox folder; it stays, so a bind mount never
// makes it as root.
func (p *Project) resetOutbox(ctx context.Context, ref string) error {
	dir := outboxDir(p.State, p.Config, ref)
	if err := p.removeOutbox(ctx, ref); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // MkdirAll obeys the umask
		return err
	}
	// The state folder is the user's own, so no other user reaches it: give
	// the container's agent user, uid 1000, the write bits the umask took.
	return os.Chmod(dir, 0o777)
}

// sendOutbox sends the regular files the agent of ref's run left directly in
// its outbox to issue, in one request, and empties the folder. It only logs:
// a failed upload never fails the run (CL-648).
func (p *Project) sendOutbox(ctx context.Context, c *cinderline.Client, ref, issue string) {
	log := p.Log.With("project", p.Config.Key, "issue", issue)
	dir := outboxDir(p.State, p.Config, ref)
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Warn("outbox not read", "err", err)
	}
	var files []cinderline.Upload
	var total int64
	for i, e := range entries {
		if !e.Type().IsRegular() {
			continue // a folder or a symlink: what it holds or points at is not the agent's to send
		}
		fi, ferr := e.Info()
		if ferr != nil {
			continue
		}
		total += fi.Size()
		files = append(files, cinderline.Upload{Name: fileName(i, e.Name()), Path: filepath.Join(dir, e.Name())})
	}
	n := len(files)
	switch {
	case n > cinderline.MaxUploadFiles || total > cinderline.MaxUploadBytes:
		// The app would refuse the whole request, so the files are not read.
		log.Warn("outbox not attached: over the app's limits", "files", n, "bytes", total)
	case n > 0:
		for i := 0; ; i++ {
			err = c.AddAttachments(ctx, issue, files)
			// Only when the request surely did not arrive (decision
			// 2026-12-16-outbox-upload-retry): a repeat after a lost answer
			// would attach every file twice.
			if err == nil || i == len(nextWaits) || !cinderline.UploadRetryable(err) || sleep(ctx, nextWaits[i]) != nil {
				break
			}
		}
		if err == nil {
			log.Info("outbox attached", "files", n, "bytes", total)
		} else {
			log.Warn("outbox not attached", "err", err)
		}
	}
	if err := p.resetOutbox(ctx, ref); err != nil {
		log.Warn("outbox not emptied", "err", err)
	}
}

// fileName is an attachment's untrusted name made safe as one file name on every host
// and as one line of a prompt: no path separators, characters Windows
// refuses, control characters or backticks, and never "." or "..".
func fileName(id int, untrusted string) string {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`+"`", r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(untrusted))
	if strings.Trim(name, ".") == "" {
		return "attachment-" + strconv.Itoa(id)
	}
	return name
}
