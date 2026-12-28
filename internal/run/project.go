// Package run is one project's work: the loop that polls the app (loop.go),
// the runs that follow the app's steps (run.go), the upkeep of Review
// branches (review.go) and the tidying of kept sessions and clones
// (tidy.go). It keeps no workflow state (decision 0091): session notes and
// the outbox are caches it may lose.
package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/forge"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

var keys = secrets.ClientKeys

// modelCredential is the credential client name's turns on project p run
// with: the first that exists of, in this order (decision
// 2026-11-30-runner-wide-credentials), the project's key, the project's
// sign-in, the runner's key, the runner's sign-in. An empty key is a
// sign-in, the runner's when runnerLogin, or none. A client without a key,
// as Antigravity CLI, has only the two sign-ins.
//
// place says which of those four it is, as the runner API names them for the
// signed_out outcome (cinderline.Credential*); "": no credential. The order
// lives here, so the label follows the branch that chose (CLR-424). A Claude
// `setup-token` token sits in the key's slot and order, but is a sign-in
// (decision 2026-12-14-key-and-sign-in-at-once).
func modelCredential(ctx context.Context, exec workspace.Exec, sec *secrets.Secrets, p config.Project, name string) (key string, runnerLogin bool, place string, err error) {
	kind, keyed := keys[name]
	if !keyed {
		if signedIn, err := client.LoginExists(ctx, exec, p.ID(), name); signedIn || err != nil {
			return "", false, cinderline.CredentialProjectSignin, err
		}
		runnerLogin, err = client.LoginExists(ctx, exec, "", name)
		if runnerLogin {
			place = cinderline.CredentialRunnerSignin
		}
		return "", runnerLogin, place, err
	}
	v, _, err := sec.Get(p, kind)
	if !errors.Is(err, secrets.ErrNotFound) {
		if setupToken(name, v) {
			return v, false, cinderline.CredentialProjectSignin, err
		}
		return v, false, cinderline.CredentialProjectKey, err
	}
	v, _, err = sec.Get(secrets.Runner, kind)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return "", false, "", err
	}
	runnerKey := err == nil
	// Docker is asked only when a sign-in decides, so a client with neither a
	// runner's key nor a runner's sign-in needs none here.
	if !runnerKey && !slices.Contains(client.RunnerLogins, name) {
		return "", false, "", nil
	}
	if signedIn, err := client.LoginExists(ctx, exec, p.ID(), name); signedIn || err != nil {
		return "", false, cinderline.CredentialProjectSignin, err
	}
	if runnerKey {
		if setupToken(name, v) {
			return v, false, cinderline.CredentialRunnerSignin, nil
		}
		return v, false, cinderline.CredentialRunnerKey, nil
	}
	runnerLogin, err = client.LoginExists(ctx, exec, "", name)
	if runnerLogin {
		place = cinderline.CredentialRunnerSignin
	}
	return "", runnerLogin, place, err
}

// setupToken says client name's stored credential v is a Claude
// `setup-token` token: a sign-in, not a key.
func setupToken(name, v string) bool { return name == "claude" && client.ClaudeOAuth(v) }

// bothKinds says client name can have a key and a sign-in at once: Claude
// Code and Codex (decision 2026-12-14-key-and-sign-in-at-once). The others
// have one kind, and report and run as before.
func bothKinds(name string) bool {
	_, keyed := keys[name]
	return keyed && slices.Contains(client.RunnerLogins, name)
}

// accessCredential is the credential of access, AccessSignin or AccessKey,
// of client name, which has bothKinds, on project p: the project's own of
// that kind first, else the runner's (decision
// 2026-12-14-key-and-sign-in-at-once). A Claude `setup-token` token is a
// sign-in. It returns as modelCredential does; place "": the runner does
// not have that access. A sign-in check that fails is an error, never the
// runner's, as in modelCredential.
func accessCredential(ctx context.Context, exec workspace.Exec, sec *secrets.Secrets, p config.Project, name, access string) (key string, runnerLogin bool, place string, err error) {
	signin := access == cinderline.AccessSignin
	places := [2]string{cinderline.CredentialProjectKey, cinderline.CredentialRunnerKey} // the project's, the runner's
	if signin {
		places = [2]string{cinderline.CredentialProjectSignin, cinderline.CredentialRunnerSignin}
	}
	for i, owner := range []config.Project{p, secrets.Runner} {
		v, _, err := sec.Get(owner, keys[name])
		switch {
		case err == nil && setupToken(name, v) == signin:
			return v, false, places[i], nil
		case err != nil && !errors.Is(err, secrets.ErrNotFound):
			return "", false, "", err
		}
		if !signin {
			continue
		}
		volume := p.ID()
		if i == 1 {
			volume = "" // the runner's sign-in volume
		}
		signedIn, err := client.LoginExists(ctx, exec, volume, name)
		if err != nil {
			return "", false, "", err
		}
		if signedIn {
			return "", i == 1, places[i], nil
		}
	}
	return "", false, "", nil
}

// claudeAccount is the Claude subscription a project's Claude turns use with
// cred, as modelCredential found it: "runner" for the runner's sign-in or
// token, "project <ID>" for the project's own, "" for an API key, which has
// no subscription windows (CLR-362). A project ID has no space.
func claudeAccount(sec *secrets.Secrets, p config.Project, cred string, runnerLogin bool) string {
	own := !runnerLogin
	if cred != "" {
		if !client.ClaudeOAuth(cred) {
			return ""
		}
		_, _, err := sec.Get(p, keys["claude"])
		own = err == nil
	}
	if own {
		return signInSlot(p)
	}
	return signInSlot(config.Project{})
}

// codexAccount is the ChatGPT sign-in a project's Codex agents use with
// cred, as modelCredential found it: named as claudeAccount names them, ""
// for an API key, which has no subscription windows (decision
// 2026-12-08-codex-usage-limits).
func codexAccount(p config.Project, cred string, runnerLogin bool) string {
	switch {
	case cred != "":
		return ""
	case runnerLogin:
		return signInSlot(config.Project{})
	}
	return signInSlot(p)
}

// signInSlot is the account of p's own sign-in or token, or with the zero
// p the runner's, as claudeAccount and codexAccount name it.
func signInSlot(p config.Project) string {
	if p.Key == "" {
		return "runner"
	}
	return "project " + p.ID()
}

// OpenRouterKeyed says whether a project of projects has an OpenRouter
// key, its own or the runner's (modelCredential): OpenCode has no sign-in.
// One that could not be read counts: the list needs no key, and only a
// project whose key is usable reports it (Models.Get).
func OpenRouterKeyed(sec *secrets.Secrets, projects []config.Project) bool {
	if len(projects) == 0 {
		return false
	}
	return slices.ContainsFunc(append([]config.Project{secrets.Runner}, projects...), func(p config.Project) bool {
		_, _, err := sec.Get(p, secrets.OpenRouterKey)
		return !errors.Is(err, secrets.ErrNotFound)
	})
}

// PausedDir is the folder of a project's session notes, one <REF>.json per
// issue, in the host state folder. The URL is part of the name because two
// instances may have projects with the same ID.
func PausedDir(state string, p config.Project) string {
	return filepath.Join(state, "paused", url.QueryEscape(p.StoredAt()+" "+p.ID()))
}

// OutboxFile is the file of a project's outbox (cinderline.Client.Outbox), named as PausedDir.
func OutboxFile(state string, p config.Project) string {
	return filepath.Join(state, "outbox", url.QueryEscape(p.StoredAt()+" "+p.ID())+".json")
}

// Project is one configured project: what its runs need, and what its loop
// knows now.
type Project struct {
	Config config.Project
	// Providers are the runner's model providers, the same for every project
	// (decision 2026-11-17-local-model-providers).
	Providers []config.Provider
	Secrets   *secrets.Secrets
	State     string                  // the host state folder (config.Paths.State)
	Env       environment.Environment // where the project's turns run
	Log       *slog.Logger
	// Models are the providers' models, fetched once for the runner; nil: none.
	Models *Models

	Clients   map[string]client.Client // by agent client name
	Workspace workspace.Workspace
	Forge     func(kind string) (forge.Forge, error)
	// Unbuilt are the clients NewProject left out of Clients, as their
	// sign-in could not be checked, such as while Docker was not fine.
	Unbuilt []string

	// Others are all the projects added on this runner, for the code of linked projects.
	Others []config.Project

	// The local limits on kept sessions, from config's keep_sessions_for
	// and min_free_disk; 0 turns each off.
	KeepFor time.Duration
	MinFree int64

	// MaxParallelRuns is config's runner-wide max_parallel_runs, which
	// Config's own wins over (decision 2026-11-25-parallel-runs-default).
	MaxParallelRuns int

	// HostPolicy is config's runner-wide host_policy; "": none. A step
	// takes the strictest of it, the project's and its agent's provider's
	// (hostPolicy). Under strict, a step's allow_hosts are ignored, and so
	// are a job's skill packages that AllowSkills leaves out.
	HostPolicy string
	// AllowSkills are config's runner-wide and the project's allow_skills.
	AllowSkills []config.AllowedSkill
	// ProxyHosts are the proxy's local entries every run of the project
	// gets (environment.Docker's Allow), which the gateway trusts with a
	// connection's host under every host policy (runConnections).
	ProxyHosts []string

	// Budget is the runner's memory budget, which every project's runs
	// share (decision 2026-11-24-agent-memory-limit); nil: none.
	Budget *Budget
	// Turns are the agent turns in flight on each of the runner's providers,
	// which every project's runs share, for their max_agents (CLR-243); nil: no limit.
	Turns *ProviderTurns
	// Subscriptions keep, by client, what was seen of each subscription's
	// windows, and the limits that hold back runs with an agent of that
	// client, which every project shares: Claude's (CLR-362) and Codex's
	// (decision 2026-12-08-codex-usage-limits); nil: none.
	Subscriptions map[string]*Subscription
	// Transcripts keeps each run's steps on disk (decision
	// 2026-11-26-local-web-page); nil: none.
	Transcripts *transcript.Store
	// DiscardTranscripts removes each run's transcript once the run ended:
	// the project's transcript_days is 0.
	DiscardTranscripts bool
	// Docker says whether the runner's Docker is fine and, when it is not,
	// why, with its code; why is nil before the first check. While it is not
	// fine the project takes no work and does no Docker work (decision
	// 2026-12-04-docker-watched). Nil: fine.
	Docker func() (fine bool, why error)
	// Failures are the agent CLIs' failed updates in a row, which the report
	// names for a CLI that is ready here (decision
	// 2026-12-22-cli-updates-per-vendor); nil: none.
	Failures *tools.Failures
	// UpgradeRequired is called on a 426: the runner checks its latest
	// release at once (decision 2026-12-05-auto-update). Nil: nothing.
	UpgradeRequired func()
	// TakeForge saves kind as the project's forge in config.json, unless
	// it has one by now: the one-time takeover of the forge the app names
	// (decision 2026-12-08-runner-owns-repository). Nil: not saved.
	TakeForge func(kind string) error
	// SaveConnections saves the project block's connections in config.json
	// when they changed: the names secrets.Kinds removes and the address
	// `key set` binds a credential to. Nil: not saved.
	SaveConnections func([]config.Connection) error
	// SaveMove makes the address, which passed the checks (checkMove), the
	// project's in config.json and has the daemon take it, which drains this
	// loop and starts one there (decision 2026-12-27-follow-moved-workspace).
	// Nil: a moved workspace is not followed.
	SaveMove func(to string) error
	// Update is the report's update, asked at every poll so a changed
	// setting or a new check is in the next one. Nil: left out.
	Update func() cinderline.ReportUpdate
	// Restarted is closed once no loop of the process has anything in
	// flight during a drain for an update. Until then a drained loop whose
	// Update says restarting keeps polling, idle, so the app sees the runner
	// updating, not offline (CLR-438). Nil: it ends at once.
	Restarted <-chan struct{}

	// Set only by NewProject; nil in tests.
	// serverKeys are the keys of every server of the providers, read once
	// where the project is built, by provider and base URL (CLR-457): a run
	// in flight keeps the keys of the config version it started with, so
	// removing a server cannot send another server's key to a turn, nor
	// leave one without a key the keychain holds under another name
	// (decision 2026-12-09-reload-in-place).
	serverKeys    map[serverID]string
	deleteSession func(ctx context.Context, ref, session string) error                                                                      // a session's files on the state volume
	emptyOutbox   func(ctx context.Context, ref, dir string) error                                                                          // deletes all in ref's outbox folder dir as the agent's user
	prepare       func(ctx context.Context, compose *environment.Compose, onLine func(string)) (memory int64, mount tools.Mount, err error) // the environment and the run's tools mount; memory and onLine as environment.Docker.AgentImage
	fetchExtras   func(ctx context.Context, ref, path string, repos []workspace.Extra) map[string]error
	removeExtras  func(ctx context.Context, ref string) error
	fillSkill     func(ctx context.Context, url, commit, path string, downloads []cinderline.SkillDownload) (volume string, contents tools.SkillContents, err error) // a skill package's shared volume, as tools.Skills.Fill
	fillBundle    func(ctx context.Context, sha256 string, unpack func(dir string) error) (volume string, contents tools.SkillContents, err error)                   // a bundled skill package's shared volume, as tools.Skills.FillBundle
	tidySkills    func(ctx context.Context)                                                                                                                          // removes the skill package volumes unused for long, as tools.Skills.Tidy
	detect        func(ctx context.Context) (clients []cinderline.ReportClient, openRouter bool, err error)                                                          // err: it could not look at any client
	listModels    func(ctx context.Context, clients []string) map[string][]string                                                                                    // each client's models; none for one that failed
	checkTools    func(ctx context.Context, v tools.Versions, listed []string) ([]string, error)                                                                     // as checkTools, in the default image
	// codexWindows are the usage windows of cl, a Codex client on a sign-in,
	// asked for now; nil: Codex gave no answer.
	codexWindows func(ctx context.Context, cl client.Client) (*client.Windows, error)
	// listTools is listModels with v's CLIs.
	listTools func(ctx context.Context, v tools.Versions, clients []string) (map[string][]string, error)
	// accounts are, by client, the subscription sign-in of the project's
	// agents (claudeAccount, codexAccount); "" or none: nothing is held
	// back for it.
	accounts map[string]string
	// credKinds are, by client, which of the four places its turns'
	// credential comes from (modelCredential), as the runner API names them
	// for the signed_out outcome (LastStep.Credential); "" or none: no
	// credential (CLR-424).
	credKinds map[string]string
	// accesses are, by client that has bothKinds and then by access
	// (AccessSignin, AccessKey), the client on that access only, for a step
	// that names it (decision 2026-12-14-key-and-sign-in-at-once); none:
	// the runner does not have it.
	accesses map[string]map[string]onAccess

	// shared is what every version of the project knows now: the loop's
	// state, which a reload's successor (Renew) keeps.
	*shared
}

// onAccess is a client on one access: its turns' credential place and
// subscription account, as credKinds and accounts name them.
type onAccess struct {
	cl             client.Client
	place, account string
}

// shared is the state of a project's loop and runs, which outlives a
// reload: every version of the project (Renew) points to one.
type shared struct {
	// newest is the project as the newest config has it (Renew); nil: the first.
	newest  atomic.Pointer[Project]
	renewed chan struct{} // room for one: Renew wakes the loop, which polls at once; nil in tests

	// reviewChecks are, by Review issue ref, the failed checks of its pull
	// request's head, read once per head; only upkeep passes touch it, one at a time.
	reviewChecks map[string]headChecks
	// unreadable is, by Review issue ref, the permanent error its last
	// merge status read got, so it is warned about once; as reviewChecks.
	unreadable map[string]string
	// owed are the issues whose merge the forge has not taken because their
	// pull request was not mergeable (forge.NotMergeable), so an upkeep pass
	// asks again (CLR-552); guarded by mu.
	// shortcut: in memory, so a restart forgets one whose pull request
	// became mergeable before the next pass, until the base moves; keep it
	// on disk if that happens.
	owed map[string]bool
	// uncancelled is, by ref of the last answer's cancel_merges, the error
	// its last try got, so it is warned about once; only the loop touches it.
	uncancelled map[string]string

	detectMu sync.Mutex    // one detection at a time
	detected chan struct{} // closed by the first detection, so the loop polls at once; nil in tests
	prepMu   sync.Mutex    // one run prepares at a time: every slot's run shares the environment and the bare repository

	mu        sync.Mutex
	clients   []cinderline.ReportClient           // the last detection; nil before the first
	refused   int                                 // connections the egress proxy refused since start
	hosts     map[string][]cinderline.RefusedHost // by run's issue ref: the hosts it refused since takeRefused, as AddRefused keeps them
	opened    map[string][]string                 // by run's issue ref: the hosts log mode let it reach since takeOpened, as AddOpened keeps them
	status    localapi.ProjectStatus
	upkeeping bool                               // an upkeep pass is in flight, which status does not show
	stopRuns  map[string]context.CancelCauseFunc // by run's issue ref: ends its step in flight
	waits     map[string]string                  // by run's issue ref: the provider its turn waits for a place on
	// diverged are by issue ref the branch_diverged facts the project
	// holds now (app decision 2026-12-02-diverged-branch-choices).
	diverged map[string]*workspace.DivergedError
	// memory is a run's share of the budget as the last run's prepare
	// measured it; 0: none measured yet, so the project's memory setting.
	memory int64
	// forgeTaken is the forge kind the loop took over from the app and saved
	// in config.json (SetForgeTaken); the loop's own Config.Forge stays "";
	// guarded by mu.
	forgeTaken string

	// The renewals of the connections' sign-ins (accessToken).
	renewMu    sync.Mutex                     // held to look at a sign-in and start a renewal, never during its request
	renewals   map[config.Connection]*renewal // in flight, by name and url
	renewedFor map[config.Connection]string   // by name and url: the token last renewed because its server refused it
	renewing   sync.WaitGroup                 // the renewals in flight, which the loop waits for at its end

	openRouter bool // the last detection found OpenCode's OpenRouter key usable; guarded by mu
	undetected bool // the last detection could not look at the clients (RetryDetect); guarded by mu
	// models are by client its last good list (decision 2026-11-24-model-lists); guarded by mu.
	models map[string]modelList
}

// NewProject builds a project's dependencies; providers are the runner's
// model providers, which every project's OpenCode agents can use. The end of
// ctx ends its sign-in checks.
func NewProject(ctx context.Context, cfg config.Project, providers []config.Provider, sec *secrets.Secrets, state string, env *environment.Docker, log *slog.Logger) (*Project, error) {
	gitToken := "" // none without a repository (decision 2026-12-20-no-repository)
	if cfg.HasRepository() {
		var err error
		if gitToken, _, err = sec.Get(cfg, secrets.GitToken); err != nil {
			return nil, err
		}
	}
	// One Exec for all the project's docker and git commands, set here.
	exec := workspace.OnceVolumes(env.Exec)
	ws := &workspace.Docker{Project: cfg.ID(), Repository: cfg.Repository, Token: gitToken, Exec: exec, Logger: log}
	// The keys of every server, read once here: a run in flight keeps them
	// also when a server is removed (CLR-457).
	serverKeys, err := providerServerKeys(providers, sec)
	if err != nil {
		return nil, err
	}
	p := &Project{
		shared:     &shared{detected: make(chan struct{}), renewed: make(chan struct{}, 1)},
		accounts:   map[string]string{},
		credKinds:  map[string]string{},
		accesses:   map[string]map[string]onAccess{},
		Config:     cfg,
		Providers:  providers,
		Secrets:    sec,
		State:      state,
		Env:        env,
		Log:        log,
		Clients:    map[string]client.Client{},
		Workspace:  ws,
		serverKeys: serverKeys,
	}
	mcpURL := strings.TrimRight(cfg.URL, "/") + "/mcp"
	clientProviders := modelProviders(providers, serverKeys)
	var clis []*client.CLI // the real clients
	// Bounds the sign-in checks of modelCredential; a login reloads the
	// runner, so what they find holds until the next NewProject.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, name := range clientNames {
		cred, runnerLogin, place, err := modelCredential(ctx, exec, sec, cfg, name)
		if err != nil {
			// shortcut: a failed keychain read or sign-in check leaves the client
			// unbuilt until the daemon builds the project again (fill, rebuild),
			// never on the runner's key; retry it per turn if logs show it.
			log.Warn("model credential not read, client not built", "project", cfg.Key, "client", name, "err", err)
			p.Unbuilt = append(p.Unbuilt, name)
			continue
		}
		p.credKinds[name] = place
		// Without a key, Claude Code, Codex and Antigravity CLI use the login
		// that `login` stored on the state volume, or the runner's, and OpenCode the
		// runner's providers. Gemini CLI (decision 2026-12-08-no-gemini-sign-in)
		// and Mistral Vibe have only their key.
		if cred == "" && (name == "opencode" && len(providers) == 0 || name == "vibe" || name == "gemini") {
			continue
		}
		switch name {
		case "claude":
			p.accounts[name] = claudeAccount(sec, cfg, cred, runnerLogin)
		case "codex":
			p.accounts[name] = codexAccount(cfg, cred, runnerLogin)
		}
		newCLI := func(cred string, runnerLogin bool) *client.CLI {
			return &client.CLI{Name: name, Project: cfg.ID(), Env: env, Exec: exec, Credential: cred, RunnerLogin: runnerLogin, BaseURL: cfg.OpenAIBaseURL, Vertex: cfg.GeminiVertex, MCPURL: mcpURL}
		}
		cl := newCLI(cred, runnerLogin)
		if name == "opencode" {
			cl.Providers = clientProviders
		}
		p.Clients[name], clis = cl, append(clis, cl)
		if !bothKinds(name) {
			continue
		}
		p.accesses[name] = map[string]onAccess{}
		for _, access := range []string{cinderline.AccessSignin, cinderline.AccessKey} {
			key, runnerLogin, place, err := accessCredential(ctx, exec, sec, cfg, name, access)
			if err != nil {
				log.Warn("access credential not read, steps that name it do not start", "project", cfg.Key, "client", name, "access", access, "err", err)
			}
			if place == "" {
				continue
			}
			a := onAccess{cl: cl, place: place}
			if place != p.credKinds[name] {
				a.cl = newCLI(key, runnerLogin)
			}
			if access == cinderline.AccessSignin {
				a.account = signInSlot(config.Project{})
				if place == cinderline.CredentialProjectSignin {
					a.account = signInSlot(cfg)
				}
			}
			p.accesses[name][access] = a
		}
	}
	p.Forge = func(kind string) (forge.Forge, error) {
		if !cfg.HasRepository() {
			return nil, errNoRepository
		}
		return forge.New(kind, cfg.Repository, gitToken)
	}
	p.prepare = func(ctx context.Context, compose *environment.Compose, onLine func(string)) (int64, tools.Mount, error) {
		if compose != nil {
			onLine("fetching the repository for its compose file on " + compose.Base)
			// The file is read from the repo volume's base branch: fetch it first.
			// p's, not ws: a successor (Renew) fetches with the first's lock.
			if err := p.Workspace.(*workspace.Docker).Fetch(ctx); err != nil {
				return 0, tools.Mount{}, err
			}
		}
		image, memory, err := env.AgentImage(ctx, compose, onLine)
		if err != nil {
			return 0, tools.Mount{}, err
		}
		// Every run, as new agent CLIs may have gone live since the last (CLR-317).
		mount, err := (&tools.Tools{State: state, Exec: exec}).Mount(ctx, image)
		if err != nil {
			return 0, tools.Mount{}, err
		}
		// Attachments are a bind per run, added by the client when a turn has
		// them: the runner downloads to the host.
		return memory, mount, nil
	}
	p.fetchExtras = func(ctx context.Context, ref, path string, repos []workspace.Extra) map[string]error {
		return workspace.FetchExtras(ctx, exec, log, cfg.ID(), ref, path, repos)
	}
	p.removeExtras = func(ctx context.Context, ref string) error {
		return workspace.RemoveExtras(ctx, exec, cfg.ID(), ref)
	}
	skills := &tools.Skills{State: state, Exec: exec, Log: log, Project: cfg.ID()}
	p.fillSkill, p.fillBundle, p.tidySkills = skills.Fill, skills.FillBundle, skills.Tidy
	p.deleteSession = func(ctx context.Context, ref, session string) error {
		return client.DeleteSession(ctx, exec, cfg.ID(), ref, session)
	}
	p.emptyOutbox = func(ctx context.Context, ref, dir string) error {
		return emptyOutbox(ctx, exec, cfg.ID(), ref, dir)
	}
	// toolsMount is the default image and its tools mount, which detection
	// and listing use, of v; nil: the live versions.
	toolsMount := func(ctx context.Context, v *tools.Versions) (string, tools.Mount, error) {
		image, err := env.Image(ctx)
		if err != nil {
			return "", tools.Mount{}, fmt.Errorf("no image: %w", err)
		}
		mount, err := (&tools.Tools{State: state, Exec: exec, Versions: v}).Mount(ctx, image)
		if err != nil {
			return "", tools.Mount{}, fmt.Errorf("no tools mount: %w", err)
		}
		return image, mount, nil
	}
	p.detect = func(ctx context.Context) ([]cinderline.ReportClient, bool, error) {
		image, mount, err := toolsMount(ctx, nil)
		if err != nil {
			return nil, false, err
		}
		got, openRouter := detectClients(ctx, exec, cfg, len(providers) > 0, sec, image, mount, p.Log)
		return got, openRouter, nil
	}
	// list asks the named clients of clis for their models with mount.
	list := func(ctx context.Context, image string, mount tools.Mount, names []string) map[string][]string {
		got := map[string][]string{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, cl := range clis {
			if !slices.Contains(names, cl.Name) {
				continue
			}
			// A new CLI with the mount, not a copy: a CLI holds locks.
			c := client.CLI{Name: cl.Name, Project: cl.Project, Env: cl.Env, Exec: cl.Exec, Credential: cl.Credential, RunnerLogin: cl.RunnerLogin, BaseURL: cl.BaseURL, Vertex: cl.Vertex, Tools: mount}
			wg.Go(func() {
				started := time.Now()
				ids, w, err := c.Models(ctx, image, cfg.MemoryLimit())
				if err != nil {
					if ctx.Err() == nil {
						p.Log.Info("models of a client not listed", "project", cfg.Key, "client", c.Name, "err", err)
					}
					return
				}
				if w != nil {
					p.sawWindows(c.Name, p.accounts[c.Name], w, started)
				}
				mu.Lock()
				got[c.Name] = ids
				mu.Unlock()
			})
		}
		wg.Wait()
		return got
	}
	p.codexWindows = func(ctx context.Context, cl client.Client) (*client.Windows, error) {
		image, mount, err := toolsMount(ctx, nil)
		if err != nil {
			return nil, err
		}
		on := cl.(*client.CLI) // NewProject builds no other
		c := client.CLI{Name: on.Name, Project: on.Project, Env: on.Env, Exec: on.Exec, RunnerLogin: on.RunnerLogin, BaseURL: on.BaseURL, Tools: mount}
		_, w, err := c.Models(ctx, image, cfg.MemoryLimit())
		return w, err
	}
	p.listModels = func(ctx context.Context, names []string) map[string][]string {
		image, mount, err := toolsMount(ctx, nil)
		if err != nil {
			p.Log.Warn("models of the clients not listed", "project", cfg.Key, "err", err)
			return nil
		}
		got := list(ctx, image, mount, names)
		// A Codex sign-in that its default credential is not: asked for its
		// windows only, so the limits hold it back (decision
		// 2026-12-14-key-and-sign-in-at-once).
		if a, ok := p.accesses["codex"][cinderline.AccessSignin]; ok && a.account != p.accounts["codex"] && slices.Contains(names, "codex") {
			started := time.Now()
			if w, err := p.codexWindows(ctx, a.cl); err != nil {
				p.Log.Info("windows of the codex sign-in not read", "project", cfg.Key, "err", err)
			} else {
				p.sawWindows("codex", a.account, w, started)
			}
		}
		return got
	}
	p.listTools = func(ctx context.Context, v tools.Versions, names []string) (map[string][]string, error) {
		image, mount, err := toolsMount(ctx, &v)
		if err != nil {
			return nil, err
		}
		return list(ctx, image, mount, names), nil
	}
	p.checkTools = func(ctx context.Context, v tools.Versions, listed []string) ([]string, error) {
		image, mount, err := toolsMount(ctx, &v)
		if err != nil {
			return nil, err
		}
		return checkTools(ctx, exec, image, mount, listed, func(names []string) map[string][]string {
			return list(ctx, image, mount, names)
		}), nil
	}
	return p, nil
}

// composeOf is the compose file proj's runs take from base; nil: the
// default environment, which any environment other than docker is.
func composeOf(proj cinderline.Project, base string) *environment.Compose {
	if proj.Environment != "docker" {
		return nil
	}
	return &environment.Compose{
		Base:    base,
		File:    cmp.Or(proj.ComposeFile, environment.DefaultComposeFile),
		Service: cmp.Or(proj.AgentService, environment.DefaultAgentService),
	}
}

// Renew makes next, built for the same project from a newer config, the
// project's newest version: the loop takes it at its next poll for the runs
// and passes it starts from then on, while a run in flight keeps the version
// it started with (decision 2026-12-09-reload-in-place). next takes over p's
// state and its workspace, whose lock guards the one bare clone of every
// version. A changed memory setting drops the measured run size, so the next
// offer reserves the new one. Called before next is used, by one goroutine.
func (p *Project) Renew(next *Project) {
	next.shared, next.Workspace = p.shared, p.Workspace
	if next.Config.MemoryLimit() != p.Current().Config.MemoryLimit() {
		p.mu.Lock()
		p.memory = 0
		p.mu.Unlock()
	}
	p.newest.Store(next)
	select {
	case p.renewed <- struct{}{}:
	default: // a wake is pending already
	}
}

// Current is the project's newest version (Renew), or p itself.
func (p *Project) Current() *Project {
	if n := p.newest.Load(); n != nil {
		return n
	}
	return p
}

// modelProviders are the runner's providers with their optional runner-wide
// keys (decision 2026-11-17-local-model-providers), from the keys read once
// where the project is built.
func modelProviders(providers []config.Provider, keys map[serverID]string) map[string]client.Provider {
	m := map[string]client.Provider{}
	for _, p := range providers {
		m[p.Name] = client.Provider{BaseURL: p.BaseURL, Key: keys[serverID{p.Name, p.BaseURL}]}
	}
	return m
}

// providerServerKeys are the keys of every server of the providers, by
// provider and base URL, read once where the project is built (CLR-457), so
// a run in flight keeps the keys of its own config version.
func providerServerKeys(providers []config.Provider, sec *secrets.Secrets) (map[serverID]string, error) {
	m := map[serverID]string{}
	for _, pr := range providers {
		for _, s := range pr.Servers() {
			key, err := serverKey(sec, pr, s.BaseURL)
			if err != nil {
				return nil, err
			}
			m[serverID{pr.Name, s.BaseURL}] = key
		}
	}
	return m, nil
}

// ListModels asks each ready client for its models and keeps the lists for
// the report. A client that fails keeps its last good list, whose age grows
// (decision 2026-11-24-model-lists). OpenCode is not asked: its models are
// its providers'.
func (p *Project) ListModels(ctx context.Context) {
	p = p.Current()
	if p.listModels == nil || !p.dockerFine() {
		return
	}
	p.mu.Lock()
	var ready []string
	for _, c := range p.clients {
		if c.State == "ready" && c.Name != "opencode" {
			ready = append(ready, c.Name)
		}
	}
	p.mu.Unlock()
	if len(ready) == 0 {
		return
	}
	got := p.listModels(ctx, ready)
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.models == nil {
		p.models = map[string]modelList{}
	}
	for name, ids := range got {
		if ids != nil {
			p.models[name] = modelList{name, "", ids, now}
		}
	}
}

// Detect reruns client detection and keeps the result for the report.
// While Docker is not fine, or when the detection could not look, it keeps
// the last result, as every client would seem missing. A first detection that
// could not look does report them missing, so a start does not wait forever.
func (p *Project) Detect(ctx context.Context) {
	p = p.Current()
	if p.detect == nil || !p.dockerFine() {
		return
	}
	p.detectMu.Lock()
	defer p.detectMu.Unlock()
	got, openRouter, err := p.detect(ctx)
	if err != nil {
		p.Log.Warn("detection failed", "project", p.Config.Key, "err", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.undetected = err != nil
	if err != nil {
		if p.clients != nil {
			return
		}
		got = allMissingBinary()
	}
	if p.clients == nil && p.detected != nil {
		close(p.detected)
	}
	p.clients = append([]cinderline.ReportClient{}, got...) // never nil: detection has a result
	p.openRouter = openRouter
}

// RetryDetect detects again when the last detection could not look (CLR-609).
func (p *Project) RetryDetect(ctx context.Context) {
	p.mu.Lock()
	again := p.undetected
	p.mu.Unlock()
	if again {
		p.Detect(ctx)
	}
}

// dockerFine says whether the runner's Docker is fine.
func (p *Project) dockerFine() bool {
	if p.Docker == nil {
		return true
	}
	fine, _ := p.Docker()
	return fine
}

// hasClients reports whether client detection has had a result.
func (p *Project) hasClients() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clients != nil
}

// AddRefused counts one connection the egress proxy refused, for the
// report, and keeps its host for the step's facts of run ref: the first
// MaxRefused hosts, each once by host:port in lower case as the allowlist
// writes it, and only a well-formed one, with its reason and the first
// request the proxy read there (app decision 2026-11-25-blocked-host-urls).
// Two runs may refuse at once, so the hosts are per run (CLR-194).
func (p *Project) AddRefused(ref string, r environment.Refusal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused++
	hp := strings.ToLower(r.Host)
	if !config.ValidHostPort(hp) {
		return
	}
	hosts := p.hosts[ref]
	i := slices.IndexFunc(hosts, func(h cinderline.RefusedHost) bool { return h.Host == hp })
	switch {
	case i < 0 && len(hosts) < cinderline.MaxRefused:
		if p.hosts == nil {
			p.hosts = map[string][]cinderline.RefusedHost{}
		}
		h := cinderline.RefusedHost{Host: hp, Reason: r.Reason}
		if r.URL != "" {
			h.Method, h.URL = &r.Method, &r.URL
		}
		p.hosts[ref] = append(hosts, h)
	case i >= 0 && hosts[i].URL == nil && r.URL != "":
		// An earlier connection's handshake failed: this is the first request.
		hosts[i].Method, hosts[i].URL = &r.Method, &r.URL
	}
}

// hostPolicy is the host policy of a step or job whose turns use agents:
// the strictest of the runner's, the project's and each agent's runner
// provider's (CLR-446). Without agents, as for a check or the poll's
// report, it is the runner's and the project's.
func (p *Project) hostPolicy(agents ...cinderline.TeamAgent) config.HostLevel {
	levels := []config.HostLevel{{Policy: p.HostPolicy, From: "runner"}, {Policy: p.Config.HostPolicy, From: "project " + p.Config.Key}}
	for _, a := range agents {
		if pr, ok := p.turnProvider(a); ok {
			levels = append(levels, config.HostLevel{Policy: pr.HostPolicy, From: "provider " + pr.Name})
		}
	}
	return config.StrictestHosts(levels...)
}

// AddOpened keeps a host on no allowlist that the log-only host policy let
// run ref reach (CLR-341), as AddRefused keeps a refused one: the first
// MaxOpened, each once, in lower case, and only one that parses as a host
// and port. host and port come apart because the proxy logs them apart
// (CLR-461): joined with a colon an IPv6 host would not parse back, and
// the allowlist's hostChars would refuse a trailing dot or an underscore
// though the proxy reached the host anyway. One trailing dot is trimmed
// and an IPv6 address is bracketed, so the value fits the app's host:port
// pattern (its ProjectRules::HOST_PORT_PATTERN).
func (p *Project) AddOpened(ref, host, port string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	n, err := strconv.Atoi(port)
	if host == "" || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return
	}
	hp := net.JoinHostPort(host, port)
	if _, _, err := net.SplitHostPort(hp); err != nil {
		return
	}
	if len(p.opened[ref]) >= cinderline.MaxOpened || slices.Contains(p.opened[ref], hp) {
		return
	}
	if p.opened == nil {
		p.opened = map[string][]string{}
	}
	p.opened[ref] = append(p.opened[ref], hp)
}

// takeOpened returns the hosts run ref was let reach since its last call
// and forgets them.
func (p *Project) takeOpened(ref string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	hosts := p.opened[ref]
	delete(p.opened, ref)
	return hosts
}

// takeRefused returns the hosts run ref refused since its last call and
// forgets them. A host the step's allowHosts named that the proxy found on
// no allowlist was dropped by the runner: under a strict policy as strict,
// otherwise as the private address allowHosts drops (decision
// 2026-11-19-app-host-addresses).
func (p *Project) takeRefused(ref string, allowHosts []string, strict bool) []cinderline.RefusedHost {
	p.mu.Lock()
	defer p.mu.Unlock()
	hosts := p.hosts[ref]
	delete(p.hosts, ref)
	for i, h := range hosts {
		if h.Reason == cinderline.RefusedNotAllowed && slices.ContainsFunc(allowHosts, func(a string) bool { return strings.EqualFold(a, h.Host) }) {
			hosts[i].Reason = cinderline.RefusedPrivateAddress
			if strict {
				hosts[i].Reason = cinderline.RefusedStrict
			}
		}
	}
	return hosts
}

// allowHosts are the hosts a person allowed in Cinderline for issue's runs,
// for a step's allowlist: none under the step's host policy strict, and
// only those that pass as an allow_hosts entry and do not name a private
// network address.
func (p *Project) allowHosts(issue string, hosts []string, policy config.HostLevel) []string {
	if len(hosts) == 0 {
		return nil
	}
	log := p.Log.With("project", p.Config.Key, "issue", issue)
	if policy.Policy == config.HostsStrict {
		log.Info("hosts allowed in Cinderline ignored: the host policy is strict", "hosts", hosts, "host_policy", policy.String())
		return nil
	}
	var out []string
	for _, hp := range hosts {
		host, _, _ := net.SplitHostPort(hp)
		ip := net.ParseIP(host)
		// Local config keeps private access; app approvals do not (decision 2026-11-19-app-host-addresses).
		if !config.AllowedHost(hp) || ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
			log.Warn("host allowed in Cinderline dropped: not host:port, or a private network address or the runner's own machine", "host", hp)
			continue
		}
		out = append(out, strings.ToLower(hp))
	}
	if out != nil {
		log.Info("hosts allowed in Cinderline opened for this step", "hosts", out)
	}
	return out
}

// Status is what the CLI shows of the project.
func (p *Project) Status() localapi.ProjectStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.status
	st.Project, st.ID, st.NoRepository = p.Config.Label(), p.Config.ID(), p.Config.NoRepository
	return st
}

// SetForgeTaken records kind as the forge the project took over from the
// app once and saved in config.json (decision
// 2026-12-08-runner-owns-repository): the project's own Config.Forge stays
// "", so a reload counts the taken kind as the project's forge
// (drainChanged, CLR-469).
func (p *Project) SetForgeTaken(kind string) {
	p.mu.Lock()
	p.forgeTaken = kind
	p.mu.Unlock()
}

// ForgeTaken is the kind the project took over from the app and saved in
// config.json; "": never.
func (p *Project) ForgeTaken() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.forgeTaken
}

// InFlight says whether the project has a run or an upkeep pass in flight,
// which the daemon's automatic update waits for (CLR-371).
func (p *Project) InFlight() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.status.Issues) > 0 || len(p.status.Managers) > 0 || p.upkeeping
}

// managerSlot is the Project Manager's first slot, the others count down
// from it; the team's are 0 up to the project's Parallel (decision
// 2026-11-30-one-queue in the app repository). The app decides how many of
// the maxManagers, the contract's limit, get a run (decision
// 2026-12-28-parallel-manager-slots).
const (
	managerSlot = -1
	maxManagers = 10
)

// slot names one of the project's slots in the budget and the provider
// places, each its own name.
func (p *Project) slot(n int) string {
	switch {
	case n == managerSlot:
		return p.Config.ID() + " manager"
	case n < managerSlot:
		return p.Config.ID() + " manager " + strconv.Itoa(-n)
	case n == 0:
		return p.Config.ID()
	}
	return p.Config.ID() + " " + strconv.Itoa(n+1)
}

// runMemory is a run's share of the budget: as the last run measured it,
// else the project's memory setting, which a project without a compose file
// takes, until a run has read the compose file.
func (p *Project) runMemory() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cmp.Or(p.memory, p.Config.MemoryLimit())
}

// errNoMemory: the run, measured, no longer fits in the budget.
var errNoMemory = errors.New("not enough memory")

// fit makes memory, as the run's prepare measured it from the base's
// compose file, its slot's reservation and the project's run size. It
// fails with errNoMemory when that no longer fits: the base's compose file
// has grown since the last run measured it.
func (p *Project) fit(ctx context.Context, slot int, memory int64) error {
	p.mu.Lock()
	p.memory = memory
	p.status.RunMemory = memory
	p.mu.Unlock()
	if p.Budget == nil {
		return nil
	}
	if ok, _ := p.Budget.reserve(ctx, p.slot(slot), memory); !ok {
		return fmt.Errorf("the run needs %s, more than the memory budget has left: %w", config.GiB(memory), errNoMemory)
	}
	return nil
}

func (p *Project) setStatus(change func(*localapi.ProjectStatus)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(&p.status)
}

func (p *Project) setUpkeep(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.upkeeping = on
}

// stripURL removes user info from a URL string, as one the app sends may
// hold it. A string that is not a valid URL is returned unchanged.
func stripURL(s string) string {
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.User != nil {
			u.User = nil
			return u.String()
		}
	}
	return s
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptr[T any](v T) *T { return &v }
