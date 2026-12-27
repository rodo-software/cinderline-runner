// Package daemon is the service process: it holds the local API socket, writes
// the rotating log, and runs one loop per configured project until it is
// stopped.
package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/ca"
	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/run"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
	"github.com/rodo-software/cinderline-runner/internal/web"
	"github.com/rodo-software/cinderline-runner/internal/workspace"

	"golang.org/x/term"
)

// Options configure Run.
type Options struct {
	Paths   config.Paths
	Version string         // the build version, sent in the client's version header
	Verbose io.Writer      // non-nil (run -v): the log also goes here as text, and both outputs log at Debug
	Exec    workspace.Exec // runs the Docker check's commands and removes old images; nil: workspace.RunCommand
}

// ErrRestart is Run's answer once the drain of an update from the page has
// ended: the caller runs the new binary in its place (decision
// 2026-11-28-update-restart).
var ErrRestart = errors.New("restart with the new binary")

// webExec is what the page's handlers and the update run commands with; a variable so tests fake an update.
var webExec = workspace.RunCommand

// projectExec runs the projects' docker and git commands; a variable so
// tests fake the sign-in checks of their clients.
var projectExec = workspace.RunCommand

// detectInterval is how often client detection reruns (CSR-59).
const detectInterval = time.Hour

// sweepInterval is how often the transcripts the config keeps no longer are removed (CLR-283).
const sweepInterval = time.Hour

// retryEvery is how often a project that could not start, or a loop whose
// secrets could not be read, is tried again (CLR-564); a variable so tests are quick.
var retryEvery = 5 * time.Minute

// runLoop runs a project's loop; a variable so tests can hold a run in flight.
var runLoop = (*run.Project).Loop

// leavePoll sends a project's leaving poll; a variable so tests of fake loops reach no network.
var leavePoll = (*cinderline.Client).Leave

// dockerMemory reads Docker's total memory; a variable so tests need no Docker.
var dockerMemory = func(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return environment.DockerMemory(ctx, workspace.RunCommand)
}

// dockerEvery is how often the daemon checks Docker (decision
// 2026-12-04-docker-watched); a variable so tests are quick.
var dockerEvery = 10 * time.Second

// dockerStartWait is how long a Docker the daemon started has to answer
// before its sentence says the start did not help; a variable so tests are quick.
var dockerStartWait = 2 * time.Minute

// dockerOS is the OS whose way to start Docker the daemon takes; a variable so tests pick one.
var dockerOS = runtime.GOOS

// idleEvery is how often an update's drain looks whether every loop is idle; a variable so tests are quick.
var idleEvery = time.Second

// leaveTimeout bounds the leaving poll, so a stop never hangs on it; a variable so tests are quick.
var leaveTimeout = 5 * time.Second

// cleanUpTimeout bounds how long a stop waits for the clean-up of removed and
// renamed projects, so a Docker that hangs never holds it for good; a variable so tests are quick.
var cleanUpTimeout = 30 * time.Second

// slot is one project's loop. It holds the project ID's Docker names until it ends.
type slot struct {
	id    string
	proj  *run.Project
	env   *environment.Docker // proj's
	c     *cinderline.Client  // proj's
	token string              // c's runner token
	git   string              // proj's git token
	drain chan struct{}       // closed: take no new work, end once nothing is in flight
	gone  chan struct{}       // closed by end: the loop has ended
	stale bool                // drain is closed
	// blind: proj has unbuilt clients, whose credentials could not be read or
	// checked, or lacks the current config, as a secret could not be read.
	blind bool
	// unread: the last drainChanged could not read a token. Only Run's goroutine uses it.
	unread bool
}

// daemon is the state Run shares with the local API handlers. Only Run's
// goroutine writes it, under mu.
type daemon struct {
	mu       sync.Mutex
	projects []localapi.ProjectStatus // the config's projects; one that does not run carries its error
	ids      []string                 // per entry of projects, its ID
	live     []*run.Project           // per entry of projects, its loop under this config; nil while it does not run
	slots    map[string]*slot         // by ID: the loop that runs now, under this config or an older one
	docker   localapi.Docker          // Docker's state as last checked
	whyNot   error                    // why Docker is not fine, with its code; nil while it is or before the first check
	update   string                   // as localapi.Status.Update; written by startUpdate and the update's goroutine
	served   *string                  // as localapi.Status.WebAddr

	// Only Run's goroutine uses these.
	ctx        context.Context
	log        *slog.Logger
	o          Options
	cfg        *config.Config
	models     *run.Models                  // one fetch of the providers' models for this config's projects
	stopModels context.CancelFunc           // ends the fetch for the config before
	stopTools  context.CancelFunc           // ends the agent CLI updates for the config before
	ended      chan *slot                   // a slot's loop has ended
	budget     *run.Budget                  // the memory every project's runs share, one for the process
	failures   *tools.Failures              // the agent CLIs' failed updates in a row, one for the process, so a reload keeps them
	turns      *run.ProviderTurns           // the turns in flight on each provider, over every project and config, one for the process
	subs       map[string]*run.Subscription // by client, the subscription windows seen and their limits, one each for the process
	web        *http.Server                 // serves the local web page; nil while it does not
	webAddr    string                       // the address web listens on, "" while it is nil
	webTaken   string                       // the address the config asks the page on that could not be had, "" for none; logged once
	transcript *transcript.Store            // every project's transcripts
	dockerOK   bool                         // Docker is fine: agent CLI updates may run
	releases   *releases                    // the runner's latest release, one check for the process
	// instance names this process to the app on every project's requests:
	// made at each start and never written, as an id per install is copied
	// with a cloned VM or a home folder (decision 2026-12-05-one-active-runner).
	instance string

	// snapshot is the status GET /status answers, which the page shows too.
	snapshot func() localapi.Status
	// follow is the log's tail and stream, for `logs` and the page alike.
	follow func(n int) ([]byte, <-chan []byte, func(), error)
	// reload makes the main loop take config.json again, for `reload` and the page alike.
	reload func() error
	// setupChanged makes the setup asker read the setup code at once, after the page made or closed one.
	setupChanged func()
	// stop and drain end the daemon, at once or once its runs have finished, for the CLI and the page alike.
	stop, drain func()
	// stopping says a stop or drain, also an update's, has begun: no reload is taken any more.
	stopping func() bool
	// loopsEnded is closed once a stop has ended every loop, and cleanUps are
	// the clean-ups whenEnded started, which the stop waits for (finishCleanUps).
	loopsEnded chan struct{}
	cleanUps   sync.WaitGroup
	// restart drains the daemon, after which Run returns ErrRestart, for an update.
	restart func()
	// updating says the drain is for an update: the page's, the automatic
	// one's or `update`'s; the reports say restarting (CLR-438).
	updating atomic.Bool
	// restarted is closed once no loop has anything in flight during an
	// update's drain, which ends the loops that keep polling (run.Project.Restarted).
	restarted chan struct{}
	// shown is cfg for the page's handlers, which run on other goroutines.
	shown atomic.Pointer[config.Config]
}

// Run serves until ctx is done, a signal arrives or the local API asks it to
// stop, and returns nil after a clean stop. A held socket gives localapi.ErrHeld.
func Run(ctx context.Context, o Options) (err error) {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if runtime.GOOS != "windows" {
		// Subscribing would undo nohup (decision 2026-12-21-hang-up-is-a-clean-stop).
		if !signal.Ignored(syscall.SIGHUP) {
			signals = append(signals, syscall.SIGHUP)
		}
		// A broken stdout or stderr must neither stop Run nor kill it before it leaves.
		pipe := make(chan os.Signal, 1)
		signal.Notify(pipe, syscall.SIGPIPE)
		defer signal.Stop(pipe)
	}
	ctx, stopSignals := signal.NotifyContext(ctx, signals...)
	defer stopSignals()
	// A plain stop cancels a run in flight at once; the app blocks its issue at the next poll after the restart.
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	// An older runner still finishing its runs works on this same config.
	if err := localapi.Held(o.Paths.OldSocket); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.Paths.Socket), 0o700); err != nil {
		return err
	}
	// MkdirAll leaves the mode of an existing folder; this also refuses one another user made.
	if err := os.Chmod(filepath.Dir(o.Paths.Socket), 0o700); err != nil {
		return err
	}
	ln, err := localapi.Listen(o.Paths.Socket)
	if err != nil {
		return err
	}
	lf := &logFile{path: o.Paths.Log, max: maxLogSize}
	defer lf.Close()
	f, isFile := o.Verbose.(*os.File)
	log := logger(lf, o.Verbose, isFile && term.IsTerminal(int(f.Fd())))
	d := &daemon{ctx: ctx, log: log, o: o, slots: map[string]*slot{}, ended: make(chan *slot), stopModels: func() {}, stopTools: func() {}, budget: run.NewBudget(dockerMemory), failures: &tools.Failures{}, turns: &run.ProviderTurns{Out: &run.ServerOut{}},
		docker: localapi.Docker{State: "checking"}, instance: rand.Text(), restarted: make(chan struct{}), loopsEnded: make(chan struct{})}
	d.transcript = &transcript.Store{Dir: filepath.Join(o.Paths.State, "transcripts"), Log: log}
	d.subs = map[string]*run.Subscription{}
	for _, client := range config.LimitClients {
		d.subs[client] = run.NewSubscription(o.Paths.State, client, log)
	}
	d.releases = newReleases(o.Version, log)
	go d.releases.Run(ctx)
	setup := &setupAsker{paths: o.Paths, sec: secrets.New(o.Paths.State), version: o.Version, log: log, now: time.Now, wake: make(chan struct{}, 1)}
	var restarting atomic.Bool
	defer func() {
		d.stopModels()
		d.stopTools()
		if d.web != nil {
			d.web.Close()
		}
		// The socket and the page answer until here, also during the leaving
		// polls: a stop or drain they took since Run chose to restart wins too (CLR-507).
		if err == ErrRestart && (ctx.Err() != nil || !restarting.Load()) {
			log.Info("stopped: a stop came before the restart")
			err = nil
		}
	}()

	reloads := make(chan chan error)
	drain := make(chan struct{})
	var drainOnce sync.Once // a second drain request must not close it again
	api := localapi.Handlers{
		Version: o.Version,
		Status:  d.status,
		Memory: func() localapi.Memory {
			size, reserved := d.budget.Status()
			return localapi.Memory{Budget: size, Reserved: reserved}
		},
		Docker: func() localapi.Docker {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.docker
		},
		Release:    d.releases.Latest,
		AutoUpdate: d.autoUpdateOn,
		Update: func() string {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.update
		},
		Setup: setup.status,
		WebAddr: func() *string {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.served
		},
		Stop: stop,
		// A later drain wins, as a plain stop does (decision 2026-11-28-update-restart point 3):
		// even once an update's restart drain has begun, the runner stays stopped, and the
		// reports no longer say restarting, for it is not restarting (CLR-464).
		// The marks are cleared after Do, which waits for a restart's Do under
		// way, so a restart racing this drain cannot set them again.
		Drain: func() {
			drainOnce.Do(func() { close(drain) })
			restarting.Store(false)
			d.updating.Store(false)
		},
		DrainForUpdate: func() {
			drainOnce.Do(func() { d.updating.Store(true); close(drain) })
		},
		Follow: lf.follow,
		Reload: func() error {
			reply := make(chan error, 1)
			select {
			case reloads <- reply:
			case <-ctx.Done():
				return localapi.ErrStopping
			case <-drain:
				return localapi.ErrStopping
			}
			select {
			case err := <-reply:
				return err
			case <-ctx.Done():
				return localapi.ErrStopping
			case <-drain:
				return localapi.ErrStopping
			}
		},
	}
	d.snapshot, d.follow, d.reload, d.stop, d.drain = api.Snapshot, api.Follow, api.Reload, api.Stop, api.Drain
	d.stopping = func() bool {
		select {
		case <-ctx.Done():
		case <-drain:
		default:
			return false
		}
		return true
	}
	// A restart asked for once a drain has begun (stop --drain, update's own
	// drain) does nothing: the process ends as that drain asked, also when an
	// automatic install was under way (CLR-371).
	setup.reload, d.setupChanged = d.reload, setup.poke
	d.restart = func() { drainOnce.Do(func() { restarting.Store(true); d.updating.Store(true); close(drain) }) }
	var auto sync.WaitGroup
	autoCtx, stopAuto := context.WithCancel(ctx)
	auto.Go(func() { d.autoUpdate(autoCtx, drain) })
	defer auto.Wait()
	defer stopAuto() // before the wait: a failed start returns without a stop or a drain. Not stop(): the restart's check above reads ctx.Err()
	srv := &http.Server{Handler: localapi.Handler(api)}
	go srv.Serve(ln)
	defer srv.Close() // closes the listener, which removes the socket file
	// Before the socket closes, so no next start runs beside the clean-ups.
	defer d.finishCleanUps()
	var leaving sync.WaitGroup
	defer leaving.Wait() // before the socket closes, so a stopped runner has said it left

	// A missing config.json is an empty config: a new install serves its page
	// before any project exists (CLR-340).
	cfg, err := manage.Load(o.Paths)
	if err != nil {
		log.Error("config failed to load", "err", err)
		return err
	}
	warnDropped(log, cfg)
	// Made on the first start, renewed near its end (CLR-247); each run checks it again.
	authority, err := ca.Ensure(ca.Dir(o.Paths.State), time.Now())
	if err != nil {
		log.Error("the runner's CA failed to load", "err", err)
		return err
	}
	log.Info("runner CA", "certificate", authority.CertFile, "expires", authority.Cert.NotAfter)
	log.Info("started", "version", o.Version, "socket", o.Paths.Socket)
	// The page and the projects' loops come up whatever Docker's state is;
	// the loops take no work while it is not fine (decision 2026-12-04-docker-watched).
	dockerFine := make(chan bool)
	x := o.Exec
	if x == nil {
		x = workspace.RunCommand
	}
	go d.watchDocker(ctx, x, dockerEvery, dockerStartWait, dockerOS, dockerFine)
	d.transcript.MoveOnce(historyOwners(cfg.Projects)) // before a run or the page uses the folders
	d.apply(cfg)
	d.sweep()
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	retry := time.NewTicker(retryEvery)
	defer retry.Stop()

	// Started with the main loop, never before a return ahead of it: a
	// project an item added reloads, which waits for the loop or the stop.
	setupCtx, stopSetup := context.WithCancel(ctx)
	var asking sync.WaitGroup
	asking.Go(func() { setup.run(setupCtx) })
	defer asking.Wait()
	defer stopSetup() // before the wait, also after a drain, which cancels no ctx

	done, drained := ctx.Done(), (<-chan struct{})(drain)
	imagesTidied := false
	var idle <-chan time.Time // during an update's drain: when to look whether every loop is idle
	for {
		if (done == nil || drained == nil) && len(d.slots) == 0 {
			if done != nil && restarting.Load() { // a stop meanwhile wins: the runner stays stopped
				log.Info("restarting with the new binary")
				return ErrRestart
			}
			log.Info("stopped")
			return nil
		}
		select {
		case <-drained:
			drained = nil
			log.Info("draining", "update", d.updating.Load())
			d.drainAll()
			if d.updating.Load() {
				t := time.NewTicker(idleEvery)
				defer t.Stop()
				idle = t.C
			}
		case <-idle:
			if !d.busy() {
				idle = nil
				close(d.restarted)
			}
		case <-done:
			done = nil // every loop sees ctx and ends
		case <-sweep.C:
			d.sweep()
		case <-retry.C:
			if done != nil && drained != nil {
				d.drainChanged(d.cfg)
				d.fill()
			}
		case ok := <-dockerFine:
			d.dockerOK = ok
			if done != nil && drained != nil {
				d.startTools()
				if ok {
					if !imagesTidied {
						imagesTidied = true
						go d.removeOldImages(ctx, x)
					}
					d.rebuild()
					// What the clients' detection found while Docker was not fine is stale.
					go d.toolsSwitched(ctx)
				}
			}
		case s := <-d.ended:
			d.end(s)
			if done != nil && drained != nil {
				d.fill()
			}
			// Not after a reload's restart, nor a rename's loop under the
			// new ID: this process still holds the token.
			if !slices.ContainsFunc(slices.Collect(maps.Values(d.slots)), func(o *slot) bool { return o.token == s.token }) {
				leaving.Go(func() { d.leave(s) })
			}
		case reply := <-reloads:
			if done == nil || drained == nil {
				reply <- localapi.ErrStopping
				continue
			}
			log.Info("reloading")
			next, err := manage.Load(o.Paths)
			if err != nil {
				log.Error("config failed to reload, keeping the old one", "err", err)
				reply <- err
				continue
			}
			warnDropped(log, next)
			// Decision 2026-12-09-reload-in-place: only a loop that needs a
			// fresh one drains, and starts again with the newest config once
			// nothing is in flight; apply gives the others the new config.
			d.drainChanged(next)
			d.apply(next)
			reply <- nil
		}
	}
}

// historyOwners gives each key of projects the ID of the one project that has
// it, or "" when several do: whose history an older runner kept under that
// key is not clear then.
func historyOwners(projects []config.Project) map[string]string {
	ids := map[string]string{}
	for _, p := range projects {
		if _, shared := ids[p.Key]; shared {
			ids[p.Key] = ""
		} else {
			ids[p.Key] = p.ID()
		}
	}
	return ids
}

// sweep removes the transcripts the config keeps no longer: by each
// project's transcript_days, the runner-wide one for a project the config
// no longer has, and by transcript_max_size.
func (d *daemon) sweep() {
	cfg := d.cfg
	days := func(id string) int {
		i := slices.IndexFunc(cfg.Projects, func(p config.Project) bool { return p.ID() == id })
		if i < 0 {
			return cfg.TranscriptDaysFor(config.Project{})
		}
		return cfg.TranscriptDaysFor(cfg.Projects[i])
	}
	if _, err := d.transcript.Sweep(time.Now(), days, cfg.TranscriptMax()); err != nil {
		d.log.Warn("transcripts not all removed", "err", err)
	}
}

// removeOldImages removes the images an update left behind, once per start:
// `update --refresh` is too early, as the old daemon still runs its turns on
// them then (decision 2026-12-22-old-images-removed). A failure only logs.
func (d *daemon) removeOldImages(ctx context.Context, x workspace.Exec) {
	if err := manage.RemoveOldImages(ctx, x); err != nil && ctx.Err() == nil {
		d.log.Warn("old images not all removed", "err", err)
	}
}

// warnDropped warns of the old fields Load dropped from the config file.
func warnDropped(log *slog.Logger, cfg *config.Config) {
	if len(cfg.Dropped) > 0 {
		log.Warn("config fields of an older runner ignored; the next change to the config leaves them out", "fields", cfg.Dropped)
	}
}

// apply makes cfg the config: it lists its projects and starts those whose
// ID no loop holds now. A project that cannot run gets its error in the status.
func (d *daemon) apply(cfg *config.Config) {
	d.stopModels()
	// The left-out servers outlive a reload, as the turns in flight do: the
	// fetch of the new config asks them again (decision 2026-12-16-provider-servers).
	old := d.models
	d.models = &run.Models{Out: d.turns.Out}
	sec := secrets.New(d.o.Paths.State)
	openRouter := run.OpenRouterKeyed(sec, cfg.Projects)
	d.models.Keep(old, cfg.Providers, openRouter)
	if len(cfg.Projects) > 0 && (len(cfg.Providers) > 0 || openRouter) {
		var ctx context.Context
		ctx, d.stopModels = context.WithCancel(d.ctx)
		go d.models.Watch(ctx, cfg.Providers, openRouter, sec, d.log)
	} else {
		d.stopModels = func() {}
	}
	d.shown.Store(cfg)
	// At once, not after the loops drain: a limit holds back only starts (CLR-362).
	for client, sub := range d.subs {
		fiveHour, week := cfg.Limits(client)
		sub.SetLimits(*fiveHour, *week)
	}
	d.serveWeb(cfg)
	served := d.webAddr // where it listens, not where the config asks: `web` sends the token there (CLR-605)
	d.mu.Lock()
	d.served = &served
	d.mu.Unlock()
	d.cfg = cfg
	d.startTools()
	projects := make([]localapi.ProjectStatus, len(cfg.Projects))
	ids := make([]string, len(cfg.Projects))
	seen := map[string]bool{}
	for i, p := range cfg.Projects {
		ids[i] = p.ID()
		projects[i] = localapi.ProjectStatus{Project: p.Label(), ID: ids[i], NoRepository: p.NoRepository, Moved: p.Moved} // the label: the ID is another name for an entry of an older runner
		// Volumes, containers and networks are named by the ID, so two
		// projects with one ID would share them.
		if seen[ids[i]] {
			err := errors.New("another project has key " + ids[i] + ": only the first one runs; remove one of them")
			d.log.Error("another project has the same key, project not started", "project", p.Key, "err", err)
			projects[i].LastError, projects[i].LastErrorAt = err.Error(), time.Now()
		}
		seen[ids[i]] = true
	}
	d.mu.Lock()
	d.projects, d.ids, d.live = projects, ids, make([]*run.Project, len(projects))
	d.mu.Unlock()
	d.fill()
}

// startTools makes the agent CLIs follow their vendors' releases, checked by
// the projects that run (CLR-317), with the config's pins, once Docker is fine.
func (d *daemon) startTools() {
	d.stopTools()
	d.stopTools = func() {}
	if !d.dockerOK || len(d.cfg.Projects) == 0 {
		return
	}
	var ctx context.Context
	ctx, d.stopTools = context.WithCancel(d.ctx)
	go d.updater().Run(ctx)
}

// updater is the agent CLIs' updater under the current config.
func (d *daemon) updater() *tools.Updater {
	return &tools.Updater{State: d.o.Paths.State, Exec: workspace.RunCommand, HTTP: &http.Client{Timeout: time.Minute},
		Pins: d.cfg.Pinned, Check: d.checkTools, NewModels: d.newModels, Switched: d.toolsSwitched, Failures: d.failures, Log: d.log}
}

// watchDocker checks Docker with x now and every interval for as long as
// the daemon runs, keeping what it found for the status and the loops, and
// sends on fine each time Docker turns fine or stops being so. While Docker
// is fine it only asks whether it answers; else it checks all of it, and
// tries once per outage to start a Docker that does not run (decision
// 2026-12-04-docker-watched). It may outlive Run for a moment, so it reads no
// package variable, which a test may be setting by then.
func (d *daemon) watchDocker(ctx context.Context, x workspace.Exec, every, startWait time.Duration, goos string, fine chan<- bool) {
	ok, logged := false, ""
	var tried time.Time // when the start of this outage was tried; zero: not yet
	var startErr error
	for {
		// A Docker Desktop that hangs must not hold the check for good; the
		// free disk check may pull the git image first.
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		state, why := environment.DockerFine, error(nil)
		if !ok || environment.DockerAnswers(cctx, x) != nil {
			state, why = environment.CheckDocker(cctx, x)
		}
		switch {
		case state == environment.DockerFine:
			tried = time.Time{} // a next outage is tried again
		case state != environment.DockerNotRunning:
		case tried.IsZero():
			var started bool
			if started, startErr = environment.StartDocker(cctx, x, goos); started {
				tried = time.Now()
				d.log.Info("tried to start Docker", "err", startErr)
			}
		case time.Since(tried) >= startWait:
			err := startErr
			if err == nil {
				err = environment.DockerAnswers(cctx, x) // what the check after the start says
			}
			if err != nil {
				why = environment.StartFailed(err)
			}
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		sentence := ""
		if why != nil {
			sentence = why.Error()
		}
		d.mu.Lock()
		d.docker, d.whyNot = localapi.Docker{State: state, Sentence: sentence}, why
		d.mu.Unlock()
		if state == environment.DockerFine && !ok {
			d.log.Info("Docker is fine")
		}
		if sentence != logged && sentence != "" { // once per sentence, not every 10 s
			d.log.Warn("no project takes work until Docker is fine", "docker", state, "err", sentence)
		}
		logged = sentence
		if now := state == environment.DockerFine; now != ok {
			ok = now
			select {
			case fine <- ok:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// dockerState is Docker's state for the loops: whether it is fine and, if
// not, why, nil before the first check.
func (d *daemon) dockerState() (fine bool, why error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.docker.State == environment.DockerFine, d.whyNot
}

// serveWeb serves the local web page where cfg asks, moving it when that
// changed. A taken port is logged once and the daemon runs on without the
// page (decision 2026-11-26-local-web-page), or with it where it was
// (CLR-606); every reload tries the port again.
func (d *daemon) serveWeb(cfg *config.Config) {
	addr := ""
	if cfg.WebOn() {
		addr = cfg.WebAddr()
	}
	if addr == d.webAddr {
		d.webTaken = ""
		return
	}
	var ln net.Listener
	if addr != "" {
		var err error
		if ln, err = net.Listen("tcp", addr); err != nil {
			// Not on a port cfg gives to a provider: agents reach it there (CLR-273).
			if d.web != nil && !mayServeOn(*cfg, d.webAddr) {
				d.web.Close()
				d.web, d.webAddr, d.webTaken = nil, "", "" // logged again: the page is gone now
			}
			if addr != d.webTaken {
				d.webTaken = addr
				d.log.Error("web page not served", "addr", addr, "still_served", d.webAddr, "err", err)
			}
			return
		}
	}
	if d.web != nil {
		d.web.Close()
	}
	d.web, d.webAddr, d.webTaken = nil, addr, ""
	if addr == "" {
		return
	}
	d.web = &http.Server{Handler: web.Handler(d.o.Paths.State, ln.Addr().(*net.TCPAddr).Port, web.Handlers{Status: d.snapshot, Follow: d.follow,
		Transcripts: *d.transcript, Config: d.shown.Load, Stats: d.stats, Paths: d.o.Paths, Reload: d.reload, Subscriptions: d.subs,
		Secrets: secrets.New(d.o.Paths.State), Exec: webExec, Log: d.log, Version: d.o.Version, Instance: d.instance,
		Stop: d.stop, Drain: d.drain, Stopping: d.stopping, WhenEnded: d.whenEnded, SetupChanged: d.setupChanged, Update: func() bool { return d.startUpdate("") }, ServiceInstalled: manage.ServiceInstalled})}
	go d.web.Serve(ln)
	d.log.Info("web page served", "url", "http://"+addr+"/")
}

// mayServeOn says whether cfg would be valid with the page on addr.
func mayServeOn(cfg config.Config, addr string) bool {
	_, port, _ := net.SplitHostPort(addr)
	cfg.WebPort, _ = strconv.Atoi(port)
	return cfg.Validate() == nil
}

// stats measures the containers of the run of issue of the project with
// ID project, which transcripts name it by.
func (d *daemon) stats(ctx context.Context, project, issue string) ([]environment.ContainerStats, error) {
	d.mu.Lock()
	s := d.slots[project]
	d.mu.Unlock()
	if s == nil {
		return []environment.ContainerStats{}, nil // the project does not run: none of its containers do
	}
	return s.env.Stats(ctx, issue)
}

// fill starts every project of the config that does not run yet, also one
// that could not start before, and whose ID no loop holds: an older loop must
// end first, as both would use the same Docker names. A loop that does not
// drain gets the config's version of its project instead (renew), again while
// it is blind and Docker is fine.
func (d *daemon) fill() {
	// Run's goroutine is the only writer, so it reads without mu; building a
	// project reads the keychain, which may ask the person, so mu is not
	// held meanwhile and status still answers.
	for i, p := range d.cfg.Projects {
		if d.ctx.Err() != nil {
			return // a stop: no further project starts (CLR-581)
		}
		s := d.slots[d.ids[i]]
		if slices.Index(d.ids, d.ids[i]) < i || s != nil && s.stale {
			continue // another project has its key (apply), or its loop still drains
		}
		if d.live[i] != nil && !(s != nil && s.blind && d.dockerOK) {
			continue
		}
		var proj *run.Project
		var err error
		if s != nil {
			proj, err = d.renew(s, p)
		} else {
			proj, err = d.start(p)
			if err != nil && err.Error() != d.projects[i].LastError { // once per reason, not at every retry
				d.log.Error("project not started", "project", p.Key, "err", err)
			}
		}
		last, at := "", time.Time{}
		if err != nil {
			last, at = err.Error(), time.Now()
		}
		d.mu.Lock()
		d.projects[i].LastError, d.projects[i].LastErrorAt = last, at
		d.live[i] = proj
		d.mu.Unlock()
	}
}

// start builds a client and a project for p and runs its loop and its
// hourly client detection until ctx is done, or until its drain once the
// loop is done. A project without a runner token does not run.
func (d *daemon) start(p config.Project) (*run.Project, error) {
	log := d.log
	token, _, err := secrets.New(d.o.Paths.State).Get(p, secrets.RunnerToken)
	if err != nil {
		return nil, err
	}
	c := cinderline.New(p.URL, token, d.o.Version)
	c.Log = log.With("project", p.Key)
	c.Outbox = run.OutboxFile(d.o.Paths.State, p)
	c.Instance = d.instance
	git, err := gitToken(secrets.New(d.o.Paths.State), p)
	if err != nil {
		return nil, err
	}
	proj, env, err := d.build(p, nil)
	if err != nil {
		return nil, err
	}
	s := &slot{id: p.ID(), proj: proj, env: env, c: c, token: token, git: git, drain: make(chan struct{}), gone: make(chan struct{}), blind: len(proj.Unbuilt) > 0}
	d.mu.Lock()
	d.slots[s.id] = s
	d.mu.Unlock()
	ctx := d.ctx
	go func() {
		detectCtx, stopDetect := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Go(func() {
			// Each detection, and every ten minutes between, the clients
			// list their models (decision 2026-11-24-model-lists), after
			// another detection if the last could not look.
			detect, models := time.NewTicker(detectInterval), time.NewTicker(run.ModelsEvery)
			defer detect.Stop()
			defer models.Stop()
			for proj.Detect(detectCtx); ; {
				proj.ListModels(detectCtx)
				select {
				case <-detectCtx.Done():
					return
				case <-detect.C:
					proj.Detect(detectCtx)
				case <-models.C:
					proj.RetryDetect(detectCtx)
				}
			}
		})
		runLoop(proj, ctx, c, s.drain)
		stopDetect() // a drained loop ends its detection too
		wg.Wait()
		d.ended <- s // Run receives until every slot has ended
	}()
	log.Info("project started", "project", p.Key)
	return proj, nil
}

// renew gives the loop of s, which does not drain, p's version of its
// project from the current config and keys: the runs and passes it starts
// from its next poll on take it (decision 2026-12-09-reload-in-place). As
// keys may have changed, its clients are detected again. A project that
// cannot be built drains, as one that cannot start does not run, unless a
// secret could not be read: its loop goes on as it is until fill's next try.
func (d *daemon) renew(s *slot, p config.Project) (*run.Project, error) {
	next, _, err := d.build(p, s.proj)
	if unread(err) {
		d.log.Warn("project not renewed yet: it keeps the config it has until its secrets can be read", "project", p.Key, "err", err)
		d.mu.Lock()
		s.blind = true
		d.mu.Unlock()
		return s.proj, nil
	}
	if err != nil {
		d.log.Error("project not renewed: it stops once its runs have finished", "project", p.Key, "err", err)
		d.mu.Lock()
		s.stale = true
		close(s.drain)
		d.mu.Unlock()
		return nil, err
	}
	d.mu.Lock()
	s.blind = len(next.Unbuilt) > 0
	d.mu.Unlock()
	go func() {
		s.proj.Detect(d.ctx)
		s.proj.ListModels(d.ctx)
	}()
	d.log.Info("project takes the new config", "project", p.Key)
	return s.proj, nil
}

// build makes p's project with the current config: a new one or, given
// first, the first version of p's running loop, its newest (run.Project.Renew).
func (d *daemon) build(p config.Project, first *run.Project) (*run.Project, *environment.Docker, error) {
	log, cfg := d.log, d.cfg
	sec := secrets.New(d.o.Paths.State)
	var proj *run.Project
	env := &environment.Docker{
		Project: p.ID(), Log: log, Exec: projectExec, Memory: p.MemoryLimit(),
		Allow:     environment.ProjectHosts(p.URL, slices.Concat(cfg.AllowHosts, p.AllowHosts)),
		OnRefused: func(issue string, r environment.Refusal) { proj.AddRefused(issue, r) },
		OnOpened:  func(issue, host, port string) { proj.AddOpened(issue, host, port) },
		CA:        ca.Dir(d.o.Paths.State),
	}
	proj, err := run.NewProject(d.ctx, p, cfg.Providers, sec, d.o.Paths.State, env, log)
	if err != nil {
		return nil, nil, err
	}
	proj.KeepFor, proj.MinFree, proj.Others, proj.Models, proj.HostPolicy, proj.Budget, proj.Turns = cfg.KeepSessions(), cfg.MinFree(), cfg.Projects, d.models, cfg.HostPolicy, d.budget, d.turns
	proj.MaxParallelRuns = cfg.MaxParallelRuns
	proj.Subscriptions = d.subs
	proj.Docker, proj.Failures = d.dockerState, d.failures
	proj.UpgradeRequired = d.releases.UpgradeRequired
	proj.Update, proj.Restarted = d.reportUpdate, d.restarted
	proj.TakeForge = func(kind string) error {
		err := manage.TakeForge(d.o.Paths, manage.Project{Key: p.Key, URL: p.URL, Workspace: p.Workspace}, kind)
		if err == nil {
			// Saved: config.json now names kind while the loop's own config
			// still holds "", so a reload counts it (drainChanged, CLR-469).
			proj.SetForgeTaken(kind)
		}
		return err
	}
	proj.SaveConnections = func(cs []config.Connection) error {
		return manage.SetConnections(d.o.Paths, manage.Project{Key: p.Key, URL: p.URL, Workspace: p.Workspace}, cs)
	}
	proj.SaveMove = func(to string) error {
		if err := manage.MoveProject(d.o.Paths, p.ID(), p.URL, to); err != nil {
			return err
		}
		// The new address needs a fresh loop (drainChanged); a daemon that
		// stops has it at its next start.
		if err := d.reload(); !errors.Is(err, localapi.ErrStopping) {
			return err
		}
		return nil
	}
	proj.Transcripts, proj.DiscardTranscripts = d.transcript, cfg.TranscriptDaysFor(p) == 0
	proj.AllowSkills = slices.Concat(cfg.AllowSkills, p.AllowSkills)
	proj.ProxyHosts = env.Allow
	if first != nil {
		first.Renew(proj) // proj shares first's state, so AddRefused above reaches it
	}
	return proj, env, nil
}

// leave sends the leaving poll of s, whose loop has ended and whose runner
// token no loop of this process uses any more: the process stops cleanly or
// the project was removed. The app then frees the token at once, so the next
// start need not stand by (decision 2026-12-05-one-active-runner). None
// while standing by: this process is not the active one. Tried once, and
// only logged: a stop never hangs or fails on it.
func (d *daemon) leave(s *slot) {
	key := s.proj.Config.Key
	if s.proj.Status().StandingBy != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(d.ctx), leaveTimeout)
	defer cancel()
	if err := leavePoll(s.c, ctx); err != nil {
		d.log.Warn("leaving poll failed: the next start may stand by for up to two minutes (about four in a project where nothing happened for a while)", "project", key, "err", err)
		return
	}
	d.log.Info("leaving poll sent: the runner token is free for the next start", "project", key)
}

// drainChanged drains the loops that need a fresh one under next: their
// project is gone, renamed, or has another instance, workspace, key,
// repository, forge, runner token or git token, which the loop, its client
// and its workspace hold (decision 2026-12-09-reload-in-place). The others
// keep running and get next's settings from apply. A forge counts as the
// project's own when it is the kind the loop took over from the app once
// (CLR-469). A token that could not be read is no changed one: its loop goes
// on, and a call with the current config compares only those loops again (CLR-564).
func (d *daemon) drainChanged(next *config.Config) {
	// Run's goroutine is the only writer of slots, so it reads them without
	// mu, which the keychain reads must not hold (fill).
	sec := secrets.New(d.o.Paths.State)
	for _, s := range d.slots {
		if s.stale || next == d.cfg && !s.unread {
			continue
		}
		was := s.proj.Current().Config
		i := slices.IndexFunc(next.Projects, func(p config.Project) bool { return p.ID() == s.id })
		keep := i >= 0
		if keep {
			p := next.Projects[i]
			token, _, err := sec.Get(p, secrets.RunnerToken)
			git, gitErr := gitToken(sec, p)
			// The loop's own config keeps Forge "" after a takeover wrote the
			// kind to config.json, so the taken kind stands in for it (CLR-469).
			s.unread = unread(err) || unread(gitErr)
			keep = (unread(err) || err == nil && token == s.token) && (unread(gitErr) || gitErr == nil && git == s.git) &&
				// Against d.cfg only a token can differ, and it may lack the kind taken since.
				(next == d.cfg || p.URL == was.URL && p.Key == was.Key && p.Workspace == was.Workspace && p.Repository == was.Repository &&
					p.Forge == cmp.Or(was.Forge, s.proj.ForgeTaken()))
		}
		if !keep {
			d.mu.Lock()
			s.stale = true
			close(s.drain)
			if i := slices.Index(d.ids, s.id); i >= 0 {
				d.live[i] = nil // so fill starts it again without a reload
			}
			d.mu.Unlock()
		}
	}
}

// unread says err, of reading a secret, does not tell whether it is there.
func unread(err error) bool { return err != nil && !errors.Is(err, secrets.ErrNotFound) }

// gitToken is p's git token; "" for a project without a repository, which
// has none (decision 2026-12-20-no-repository).
func gitToken(sec *secrets.Secrets, p config.Project) (string, error) {
	if !p.HasRepository() {
		return "", nil
	}
	git, _, err := sec.Get(p, secrets.GitToken)
	return git, err
}

// drainAll makes every loop take no new work and end once nothing is in flight.
func (d *daemon) drainAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.slots {
		if !s.stale {
			s.stale = true
			close(s.drain)
		}
	}
}

// rebuild drains the loops of the config with unbuilt clients, as one built
// while Docker was not fine has; fill starts them again once they have
// ended. With Docker down they ran nothing, so they end at once.
func (d *daemon) rebuild() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, p := range d.live {
		if s := d.slots[d.ids[i]]; p != nil && s != nil && s.proj == p && s.blind && !s.stale {
			s.stale, d.live[i] = true, nil
			close(s.drain)
		}
	}
}

// end forgets the slot, whose loop has ended.
func (d *daemon) end(s *slot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.slots[s.id] == s {
		delete(d.slots, s.id)
	}
	close(s.gone)
	d.log.Info("project stopped", "project", s.proj.Config.Key)
}

// whenEnded runs do in the background once the loop of the project with id,
// which a change just took out of the config, has ended. The caller holds
// manage.Writes, as finishCleanUps counts on. During a stop it waits for
// every loop: that change may have come too late for a reload, so the loop is
// not marked as draining, or may even start once more.
func (d *daemon) whenEnded(id string, do func()) {
	var ended chan struct{} // nil: no loop to wait for
	d.mu.Lock()
	if s := d.slots[id]; d.stopping() {
		ended = d.loopsEnded
	} else if s != nil && s.stale { // one that does not drain is another project's with the same ID
		ended = s.gone
	}
	d.mu.Unlock()
	d.cleanUps.Go(func() {
		if ended != nil {
			<-ended
		}
		do()
	})
}

// finishCleanUps waits, at the end of a stop, for the clean-ups of removed
// and renamed projects, for cleanUpTimeout at most: no later start knows of
// them (decision 2026-12-24-page-refuses-while-stopping).
func (d *daemon) finishCleanUps() {
	close(d.loopsEnded)
	done := make(chan struct{})
	go func() {
		// A write that passed the page's check before the stop began holds
		// Writes until its clean-up is in cleanUps; each later one is refused.
		manage.Writes.Lock()
		//lint:ignore SA2001 taken only to wait for that write
		manage.Writes.Unlock()
		d.cleanUps.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(cleanUpTimeout):
		d.log.Warn("stopping before the clean-up of a removed or renamed project has finished", "waited", cleanUpTimeout)
	}
}

// status lists the config's projects in order, with their loops' facts for
// those that run, then the loops of projects the config no longer has that
// still finish their runs. A project whose loop drains for the new config
// shows that loop, draining (decision 2026-12-09-reload-in-place).
func (d *daemon) status() []localapi.ProjectStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]localapi.ProjectStatus, len(d.projects))
	for i, p := range d.projects {
		// One with its own error does not run, also when a namesake does.
		switch s := d.slots[d.ids[i]]; {
		case p.LastError != "":
		case d.live[i] != nil:
			p = d.live[i].Status()
		case s != nil:
			p = s.proj.Status()
			p.Draining = true
		}
		p.Moved = d.projects[i].Moved // the config's, also while the loop at the old address drains
		out[i] = p
	}
	var gone []localapi.ProjectStatus
	for id, s := range d.slots {
		if !slices.Contains(d.ids, id) {
			p := s.proj.Status()
			p.Draining = true
			gone = append(gone, p)
		}
	}
	slices.SortFunc(gone, func(a, b localapi.ProjectStatus) int { return strings.Compare(a.Project, b.Project) })
	return append(out, gone...)
}

// running is the projects whose loops run under the current config.
func (d *daemon) running() []*run.Project {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(d.live), func(p *run.Project) bool { return p == nil })
}

// checkTools checks new agent CLIs with every running project's
// credentials: a client fails when it fails for any of them.
func (d *daemon) checkTools(ctx context.Context, v tools.Versions) ([]string, error) {
	projs := d.running()
	if len(projs) == 0 {
		return nil, errors.New("no project runs to check them with")
	}
	var failed []string
	for _, p := range projs {
		f, err := p.CheckTools(ctx, v)
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", p.Config.Key, err)
		}
		for _, c := range f {
			if !slices.Contains(failed, c) {
				failed = append(failed, c)
			}
		}
	}
	return failed, nil
}

// newModels is the models Claude Code of v lists that a running project's
// live one lacks, for any of them, each with its own credential. A project
// that cannot ask is skipped; when none could, also as none runs, that is
// tools.ErrNotAsked, so the updater asks the same version again.
func (d *daemon) newModels(ctx context.Context, v tools.Versions) ([]string, error) {
	var models []string
	asked := false
	for _, p := range d.running() {
		m, err := p.NewModels(ctx, v)
		if errors.Is(err, tools.ErrNotAsked) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", p.Config.Key, err)
		}
		for _, id := range m {
			if !slices.Contains(models, id) {
				models = append(models, id)
			}
		}
		asked = true
	}
	if !asked {
		return nil, fmt.Errorf("no running project could list them: %w", tools.ErrNotAsked)
	}
	return models, nil
}

// toolsSwitched redetects every running project's clients and lists their
// models, so the next poll reports the new versions and what they list.
func (d *daemon) toolsSwitched(ctx context.Context) {
	for _, p := range d.running() {
		p.Detect(ctx)
		p.ListModels(ctx)
	}
}
