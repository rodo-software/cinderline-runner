package cinderline

import (
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// contractSHA256 is the SHA-256 of docs/runner-api/openapi.yaml, the contract
// these types follow, as copied from the app repository. A test fails when the
// file differs, so a contract change brings the file, this constant and the
// types in one commit; compare it with `sha256sum` of the app's file to see
// drift (decision 2026-11-26-contract-hash).
const contractSHA256 = "58e2b3d1ebf88d0f852d47366ec711d7ac30b25749984843be33325fd650970c"

// ProofRequest is the body of POST /proof, which carries no token: the id of
// the runner token and a random value (app decision 2026-12-27-workspace-moves).
type ProofRequest struct {
	TokenID int64  `json:"token_id"`
	Nonce   string `json:"nonce"`
}

// ProofResponse is a server's proof that it has the runner token of the id:
// 64 lower-case hex characters.
type ProofResponse struct {
	Proof string `json:"proof"`
}

// PollRequest is the body of POST /poll: the runner's report and what it
// holds now.
type PollRequest struct {
	Report  Report   `json:"report"`
	Running []string `json:"running"` // never null
	Idle    bool     `json:"idle"`
	// ManagerIdle says ManagerSlots is above 0, for an app that does not
	// read it. False is sent too, as sending the field claims the slot
	// (decision 2026-11-17-project-manager).
	ManagerIdle bool `json:"manager_idle"`
	// ManagerSlots is how many more Project Manager runs can start now, next
	// to the team slots offered. 0 is sent too, as sending the field asks for
	// ManagerJobs (decision 2026-12-28-parallel-project-managers in the app
	// repository).
	ManagerSlots int `json:"manager_slots"`
	// MaxParallel is the most team runs at once; only a runner with more
	// than one team slot sends it, and then gets Jobs (decision
	// 2026-11-30-one-queue in the app repository).
	MaxParallel int `json:"max_parallel,omitempty"`
	// Held, when set, asks what to do with these issues' sessions and clones.
	Held []string `json:"held,omitzero"`
	// Review, when not nil, asks for the Review list; an empty list asks too.
	Review []ReviewFact `json:"review,omitzero"`
	// MergeChecks, when not nil, asks for the refs to check; an empty list
	// asks too (app decision 2026-12-10-check-merge-status).
	MergeChecks []MergeCheckFact `json:"merge_checks,omitzero"`
	// CancelMerges, when not nil, are the refs of an earlier answer's
	// CancelMerges with no merge scheduled any more, and asks for the list;
	// an empty list asks too (app decision 2026-12-22-cancel-scheduled-merges).
	CancelMerges []string `json:"cancel_merges,omitzero"`
	// ProviderPlaces are the runs the app may start now on each of the
	// runner's providers with a limit; left out when none has one (decision
	// 2026-11-25-provider-places in the app repository).
	ProviderPlaces []ProviderPlace `json:"provider_places,omitempty"`
	// Waiting are the runs of Running whose turn waits now for a place on a
	// model provider; left out when none does (decision
	// 2026-11-25-provider-places in the app repository).
	Waiting []WaitingRun `json:"waiting,omitempty"`
	// Diverged are the branch_diverged facts the runner holds now, whole
	// on every poll, so the app clears those it no longer lists; never nil
	// (app decision 2026-12-02-diverged-branch-choices).
	Diverged []BranchDiverged `json:"diverged"`
	// HighestTicketNumber answers an earlier answer's question of the same
	// name; left out while there is nothing to answer (app decision
	// 2026-12-31-restore-hold).
	HighestTicketNumber *HighestTicketNumber `json:"highest_ticket_number,omitempty"`
}

// HighestTicketNumber is the highest ticket number with work in the
// repository, for the question ID; a nil Number is sent as null: none.
type HighestTicketNumber struct {
	ID     string `json:"id"`
	Number *int64 `json:"number"`
}

// BranchDiverged is an issue whose branch the forge refused as
// non-fast-forward: both heads, the commits each side lacks, and the files
// of the runner's head with conflict markers. Untrusted: the subjects and
// paths come from the agents' commits.
type BranchDiverged struct {
	Issue           string           `json:"issue"`
	Branch          string           `json:"branch"`
	Local           string           `json:"local"`
	Forge           string           `json:"forge"`
	LocalOnly       []DivergedCommit `json:"local_only"` // never nil
	ForgeOnly       []DivergedCommit `json:"forge_only"` // never nil
	ConflictMarkers []string         `json:"conflict_markers,omitempty"`
}

// DivergedCommit is one commit the other side lacks; Same says the other
// side has the same change.
type DivergedCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Same    bool   `json:"same"`
}

// DivergedChoice is what a person chose for an issue's diverged branch
// (keep_runner, keep_forge or combine), for the forge commit they saw.
// Untrusted: Forge is checked before git sees it.
type DivergedChoice struct {
	Choice string `json:"choice"`
	Forge  string `json:"forge"`
}

// WaitingRun is a run, by its issue, whose turn waits for a place on Provider.
type WaitingRun struct {
	Ref      string `json:"ref"`
	Provider string `json:"provider"`
}

// ProviderPlace is a provider's free admission places in one poll.
type ProviderPlace struct {
	Provider string `json:"provider"`
	Free     int    `json:"free"`
}

// Report is what the runner tells the app about itself, always whole.
type Report struct {
	RunnerVersion      string         `json:"runner_version"`
	Clients            []ReportClient `json:"clients"`
	Environments       []string       `json:"environments"`
	Errors             []ReportError  `json:"errors"`
	RefusedConnections int            `json:"refused_connections"`
	// ModelProviders are the providers OpenCode agents can use here:
	// openrouter, then the runner's own (decision 2026-11-17-local-model-providers).
	ModelProviders []string `json:"model_providers"`
	// ProviderModels are the model ids each of the runner's providers served
	// at its last good fetch, openrouter's first when the project's key is
	// set (decisions 2026-11-17-provider-models, 2026-11-24-model-lists).
	ProviderModels []ProviderModels `json:"provider_models"`
	// FreeProviders are the runner's own providers marked free, never
	// openrouter, each also in ModelProviders; left out when none is
	// (decision 2026-11-19-free-model-providers).
	FreeProviders []string `json:"free_providers,omitempty"`
	// StrictHosts says the runner ignores the allow_hosts of a step, so the
	// app does not ask a person to open a host (decision 2026-11-17-hosts-from-cinderline).
	StrictHosts bool `json:"strict_hosts"`
	// HostPolicy is config's host policy, log, consent or strict, which
	// the app reads ahead of StrictHosts (decision 2026-12-08-host-policy,
	// CL-646); "": left out, read by the app as consent.
	HostPolicy string `json:"host_policy,omitempty"`
	// Update is the auto-update setting and the latest release the runner
	// saw, facts only: whether it is behind is the app's to say (decision
	// 2026-12-05-auto-update; app decision 2026-12-05-runner-update-report).
	// Nil: left out, as by a runner before it.
	Update *ReportUpdate `json:"update,omitempty"`
	// Forge is the forge kind the runner works with for the project: its
	// own setting, else told from the repository's host; "": left out, as
	// when the repository does not tell (decision 2026-12-08-runner-owns-repository).
	Forge string `json:"forge,omitempty"`
	// Repository is false for a project added without a repository (decision
	// 2026-12-19-projects-without-a-repository); nil: left out, it has one,
	// so every other project's report is as before.
	Repository *bool `json:"repository,omitempty"`
	// McpServers are the connections the runner can serve now: those of
	// the last project block it knows at that address, with their
	// credential stored where one is expected, and each with a sign-in,
	// whose Credential says whether it is held. Never nil: sent, even
	// empty, it says the runner speaks connections (CL-874).
	McpServers []McpServer `json:"mcp_servers"`
	// McpServerSignIns are how the sign-ins the app asked for stand. Never
	// nil: sent, even empty, it says the runner speaks sign-in (CL-1075).
	McpServerSignIns []McpServerSignIn `json:"mcp_server_sign_ins"`
	// McpServerCredentialsStored are the ids of the hand-overs of the last
	// answer the runner stored; left out: none.
	McpServerCredentialsStored []string `json:"mcp_server_credentials_stored,omitempty"`
}

// McpServer is a connection, as the project block lists it and the report
// says the runner serves it: Header "" is the app's null, Authorization
// with Bearer, and is left out of the report so the app reads it as null.
// Its fields are config.Connection's, which it converts to.
type McpServer struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	Header     string `json:"header,omitempty"`
	Credential bool   `json:"credential"`
	// SignIn is the project block's only: the report says a held sign-in
	// with Credential.
	SignIn bool `json:"sign_in,omitempty"`
}

// McpServerSignIn is how one sign-in the app asked for stands: State ready,
// with the AuthorizationURL, done, or failed, with the contract's Reason.
type McpServerSignIn struct {
	ID               string `json:"id"`
	State            string `json:"state"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// McpServerSignInItem asks for a step of a sign-in to the connection Name at
// URL. Step start: to find its sign-in server and report the address the
// admin's browser goes to; ID is also that address's state, RedirectURI the
// app's return address and ClientID the address of its client document. Step
// finish, with the same ID: to swap the one-time Code the browser brought back
// for tokens and store them. Code is a secret, which the loop registers with
// redact as it arrives; Iss is the issuer the browser brought, nil for none.
type McpServerSignInItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Step        string `json:"step"`
	RedirectURI string `json:"redirect_uri"`
	ClientID    string `json:"client_id"`

	Code string  `json:"code"`
	Iss  *string `json:"iss"`
}

// McpServerCredential is a connection's credential the app hands over to
// store (CL-874). Value is a secret: the loop registers it with redact as
// it arrives and never logs, reports or keeps it outside the keychain.
type McpServerCredential struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Header string `json:"header"` // "": the app's null, Authorization with Bearer
	Value  string `json:"value"`
}

// ReportUpdate is the report's update; the release is null before the
// runner's first successful check, and always for a build that does not
// check (dev, or CINDERLINE_DOWNLOAD_URL set).
type ReportUpdate struct {
	AutoUpdate    bool       `json:"auto_update"`
	LatestVersion *string    `json:"latest_version"`
	PublishedAt   *time.Time `json:"published_at"`
	// Restarting: the runner installed a new release and drains to restart
	// with it; false is left out (CL-794).
	Restarting bool `json:"restarting,omitempty"`
}

// ProviderModels is the model ids one provider served at its last good
// fetch; empty, with no age, when there was none.
type ProviderModels struct {
	Provider string   `json:"provider"`
	Models   []string `json:"models"`
	// ModelsAge is the seconds since Models was fetched; nil: never.
	ModelsAge *int `json:"models_age,omitempty"`
}

// ReportClient is the state of one agent CLI on this machine: ready,
// missing_binary, missing_credential, invalid_credential or usage_held.
type ReportClient struct {
	Name    string  `json:"name"`
	Version *string `json:"version"`
	State   string  `json:"state"`
	// Models are the models the client can run with its credential, its
	// default first, from its last good fetch; nil: no list yet, and never
	// for opencode (decision 2026-11-24-model-lists). ModelsAge is the
	// seconds since that fetch, set with Models.
	Models    []string `json:"models,omitzero"`
	ModelsAge *int     `json:"models_age,omitempty"`
	// Held is the window that holds a usage_held client back; nil otherwise
	// (CL-604).
	Held *ClientHeld `json:"held,omitempty"`
	// HeldModels are the models held at their own weekly limit, whatever
	// State is; at most MaxHeldModels (CL-1179).
	HeldModels []HeldModel `json:"held_models,omitempty"`
	// Accesses are the client's sign-in and key, for a client that can run
	// on either (CL-768); nil: the client has `any` only, as before, and
	// State, Held and HeldModels stay the client's in the runner's own order.
	Accesses *ClientAccesses `json:"accesses,omitempty"`
}

// ClientAccesses are each access a client has, with its state; nil: one
// the runner does not have.
type ClientAccesses struct {
	Signin *AccessState `json:"signin,omitempty"`
	Key    *AccessState `json:"key,omitempty"`
}

// AccessState is one access's state: ready, invalid_credential, or for
// the sign-in usage_held with its Held window. HeldModels are the
// sign-in's, as ReportClient's.
type AccessState struct {
	State      string      `json:"state"`
	Held       *ClientHeld `json:"held,omitempty"`
	HeldModels []HeldModel `json:"held_models,omitempty"`
}

// HeldModel is a model no new run starts on until its weekly limit resets
// (RFC 3339).
type HeldModel struct {
	Model    string `json:"model"`
	ResetsAt string `json:"resets_at"`
}

// The accesses a step's entry and a usage entry name (CL-768): the
// client's sign-in or its API key.
const (
	AccessSignin = "signin"
	AccessKey    = "key"
)

// ClientHeld is a subscription window at or over the runner's limit:
// five_hour or seven_day, its use and the limit in percent, and its reset
// (RFC 3339). A limit hold is at 100 of 100 (decision 2026-12-24-limit-hold).
type ClientHeld struct {
	Window      string `json:"window"`
	Utilization int    `json:"utilization"`
	Limit       int    `json:"limit"`
	ResetsAt    string `json:"resets_at"`
}

// ReportError is one error the runner holds. Message is the English
// fallback of MessageCode with MessageValues, from which the app makes the
// sentence in the reader's language (CL-521).
type ReportError struct {
	Kind          string         `json:"kind"`
	Issue         string         `json:"issue,omitempty"`
	Message       string         `json:"message"`
	MessageCode   string         `json:"message_code,omitempty"`
	MessageValues map[string]any `json:"message_values,omitempty"`
}

// NoteCode is a workspace note's code and values (TextCode, TextValues), of
// which the note is the English fallback (CL-521).
type NoteCode struct {
	Code   string         `json:"code"`
	Values map[string]any `json:"values,omitempty"`
}

// The kinds of ReportError.
const (
	KindNotStarted = "not_started" // with the issue
	KindDocker     = "docker"      // no issue: the runner's Docker is not fine, so it takes no work
	KindCLIUpdate  = "cli_update"  // no issue: an agent CLI's updates keep failing; an app before CL-1080 answers 422 to it
)

// ReviewFact is what the last upkeep pass found of one Review issue.
// PullRequest is open, merged, closed, failed or none.
type ReviewFact struct {
	Ref         string   `json:"ref"`
	PullRequest string   `json:"pull_request"`
	Conflicts   []string `json:"conflicts"`
	// PullRequestURL is the page of the pull request PullRequest names; ""
	// with none, or when the forge was not read (CLR-421). The app links it
	// to the issue, as the publish step's pull_request.
	PullRequestURL string `json:"pull_request_url,omitempty"`
	// Checks are, with failed, the CI checks that failed on the head.
	Checks []FailedCheck `json:"checks,omitempty"`
	// Reason is why the pull request could not be merged, in the forge's own
	// words, or the files of a conflict the runner could not resolve; nil
	// when there is none (CLR-245).
	Reason *string `json:"reason,omitempty"`
	// ReasonCode and ReasonValues are the code and values of a Reason the
	// runner composed (TextCode, decision 2026-12-01-runner-text-codes).
	ReasonCode   string         `json:"reason_code,omitempty"`
	ReasonValues map[string]any `json:"reason_values,omitempty"`
}

// MergeCheckFact is the state of one checked issue's pull request, named
// as a ReviewFact's PullRequest, or unknown: the runner could not read it.
type MergeCheckFact struct {
	Ref         string `json:"ref"`
	PullRequest string `json:"pull_request"`
	// Running is, with open or failed, that a check of the head has not
	// finished; Checks, with failed, the failed checks by name only (app
	// decision 2026-12-20-merge-check-notes).
	Running bool          `json:"running,omitempty"`
	Checks  []FailedCheck `json:"checks,omitempty"`
	// Conflicts are, for a ref of the answer's MergeWatches only, the files
	// of the base merge the runner tried (app decision
	// 2026-12-22-watched-merge-problems).
	Conflicts []string `json:"conflicts,omitempty"`
	// Reason is, with unknown, why the runner could not read the forge;
	// with open or failed, what the forge says about merging it, or the
	// base merge's Conflicts; nil when there is none (app decision
	// 2026-12-20-merge-check-notes).
	Reason *string `json:"reason,omitempty"`
	// ReasonCode and ReasonValues are the code and values of Reason
	// (TextCode, decision 2026-12-01-runner-text-codes).
	ReasonCode   string         `json:"reason_code,omitempty"`
	ReasonValues map[string]any `json:"reason_values,omitempty"`
}

// FailedCheck is a CI check that failed on a pull request's head. Its
// texts are the forge's and the CI's, untrusted; Log is the end of its log,
// else the forge's own text on it with why there is none (forge.Log).
type FailedCheck struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	Log         string `json:"log,omitempty"`
	// The codes and values of a Description or Log the runner composed
	// (TextCode, decision 2026-12-01-runner-text-codes).
	DescriptionCode   string         `json:"description_code,omitempty"`
	DescriptionValues map[string]any `json:"description_values,omitempty"`
	LogCode           string         `json:"log_code,omitempty"`
	LogValues         map[string]any `json:"log_values,omitempty"`
}

// PollAnswer is the app's answer to a poll.
type PollAnswer struct {
	PollAfter   int     `json:"poll_after"`   // seconds
	ReviewAfter int     `json:"review_after"` // seconds
	Project     Project `json:"project"`
	Job         *Job    `json:"job"` // nil: no work
	// ManagerJob is the one Project Manager job of an app that does not read
	// ManagerSlots; nil: none (decision 2026-11-17-project-manager).
	ManagerJob *Job `json:"manager_job"`
	// ManagerJobs are the Project Manager jobs to start, at most ManagerSlots;
	// nil: the app sent none, as one that does not read ManagerSlots does
	// (decision 2026-12-28-parallel-project-managers in the app repository).
	ManagerJobs []Job `json:"manager_jobs"`
	// manager_watched is left unread on purpose (decision 2026-12-10-no-manager-prepare-ahead).
	// Locale is the app language of the person who paired the runner token,
	// for the local page (decision 2026-12-10-page-language); "" from an app
	// before it.
	Locale string `json:"locale"`
	// Jobs are the jobs for free team slots, the first To do issues up to
	// the free slots and the project's own cap, when the poll had
	// MaxParallel; nil: the app sent none, as one before parallel runs does
	// (decisions 2026-11-30-one-queue and 2026-11-30-project-max-parallel
	// in the app repository).
	Jobs []Job    `json:"jobs"`
	Stop []string `json:"stop"`
	// Held, Review, MergeChecks and CancelMerges are nil when the poll did not ask for them.
	Held   []HeldItem   `json:"held"`
	Review []ReviewItem `json:"review"`
	// MergeChecks are the refs whose pull request the app asks the runner
	// to read; only read, never kept current.
	MergeChecks []string `json:"merge_checks"`
	// MergeWatches are the refs of MergeChecks no person asked about: for
	// these the runner also tries the base merge (app decision
	// 2026-12-22-watched-merge-problems); nil from an app before it.
	MergeWatches []string `json:"merge_watches"`
	// CancelMerges are the refs whose merge scheduled on the forge must go,
	// each at every poll until a request's CancelMerges names it.
	CancelMerges []string `json:"cancel_merges"`
	// McpServerCredentials are the credentials to store, until a report's
	// McpServerCredentialsStored names them (CL-874).
	McpServerCredentials []McpServerCredential `json:"mcp_server_credentials"`
	// McpServerSignIns are the pending sign-ins that wait for the runner,
	// each until a report's McpServerSignIns answers it (CL-1075).
	McpServerSignIns []McpServerSignInItem `json:"mcp_server_sign_ins"`
	// HighestTicketNumber asks, after a restore of the app, for the highest
	// ticket number in the repository, in every answer until the app can use
	// what a request's HighestTicketNumber says; nil: not asked (app decision
	// 2026-12-31-restore-hold).
	HighestTicketNumber *HighestTicketQuestion `json:"highest_ticket_number"`
}

// HighestTicketQuestion asks for the highest ticket number under any of
// Keys, the project's key and its earlier ones. ID goes back with the number.
type HighestTicketQuestion struct {
	ID   string   `json:"id"`
	Keys []string `json:"keys"`
}

// Project is the project's settings, whole in every poll answer. Empty
// strings stand for the app's nulls.
type Project struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	// Forge is the app's, read only for its one-time takeover into
	// config.json: the loop replaces it with the runner's own before any
	// use (decision 2026-12-08-runner-owns-repository). repository_url is
	// not read at all: the repository is config.json's.
	Forge        string `json:"forge"`
	BaseBranch   string `json:"base_branch"` // "": the forge's default branch
	Environment  string `json:"environment"`
	ComposeFile  string `json:"compose_file"`
	AgentService string `json:"agent_service"`
	CheckCommand string `json:"check_command"` // run through sh -c in the clone
	IdleMinutes  int    `json:"idle_minutes"`
	// MergeWaitMinutes is the publish step's wait for a merge it asked
	// for, from the push (app decision 2026-12-10-merge-wait-per-project);
	// 0, from an app before it: defaultMergeWait.
	MergeWaitMinutes int             `json:"merge_wait_minutes"`
	LinkedProjects   []LinkedProject `json:"linked_projects"`
	// McpServers are the project's active connections; nil, from an app
	// before them, lists none.
	McpServers []McpServer `json:"mcp_servers"`
}

// WorkspaceSlug is the project's workspace, config.DefaultWorkspace when the app names none.
func (p Project) WorkspaceSlug() string {
	if p.Workspace == "" {
		return config.DefaultWorkspace
	}
	return p.Workspace
}

// LinkedProject is a project this project's agents may read.
type LinkedProject struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	BaseBranch string `json:"base_branch"`
}

// Job is an issue the app offers to run; nothing is claimed yet.
type Job struct {
	Issue JobIssue `json:"issue"`
	Team  Team     `json:"team"`
	// Provider is the provider of the poll's ProviderPlaces the run takes a
	// place on from now until it ends; "": none, or an app before provider
	// places (decision 2026-11-25-provider-places in the app repository).
	Provider string `json:"provider"`
	// Skills are the skill packages of the run (decision
	// 2026-11-26-skill-packages in the app repository), for the turns of
	// each agent whose TeamAgent.Skills names them.
	// Untrusted: each is checked before any of it is used (run.checkSkill).
	Skills []Skill `json:"skills"`
	// LibrarySkills are the library skills set on the issue, each one
	// SKILL.md sent inline, for every turn of the run (app decision
	// 2026-12-01-library-skills). Untrusted: each is checked before its name
	// is used (run.checkLibrarySkill); its text is never read.
	LibrarySkills []LibrarySkill `json:"library_skills"`
	// McpServers are the connections the run carries, for every agent turn
	// but the check (CL-877). Untrusted: each is served only as the
	// project block lists it (run.runConnections).
	McpServers []JobMcpServer `json:"mcp_servers"`
	// CIFilesAllowed is the commit whose CI files a person allowed the
	// runner to push for the issue's branch; "": none (app decision
	// 2026-11-29-ci-files-push-guard). Untrusted: checked before git sees it.
	CIFilesAllowed string `json:"ci_files_allowed"`
	// DivergedChoice is what a person chose for the issue's diverged
	// branch; nil: no choice is open (app decision
	// 2026-12-02-diverged-branch-choices).
	DivergedChoice *DivergedChoice `json:"diverged_choice"`
	// StartCommit is, on an entry of a comparison, the commit a branch the
	// runner creates starts from, a full or abbreviated hash; "": the
	// base's tip (app decision 2026-12-13-agent-comparisons). With it the
	// base is never merged in. Untrusted: checked before git sees it.
	StartCommit string `json:"start_commit"`
	// IsolateBranches is true on an entry of a comparison: its agent's
	// container reads no other run's branch (decision
	// 2026-12-15-comparison-entries point 7).
	IsolateBranches bool `json:"isolate_branches"`
	// Entries are, on a judge of a comparison, the entries it reviews,
	// each under its neutral name; none: not a judge (decision
	// 2026-12-15-comparison-entries point 8). Untrusted: checked before git
	// sees them.
	Entries []JudgeEntry `json:"entries"`
}

// JobMcpServer is a connection a job names: never a credential.
type JobMcpServer struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Header string `json:"header"` // "": the app's null, Authorization with Bearer
}

// JudgeEntry is an entry a judge reviews: the neutral branch name it gets
// in the judge's checkout, and its real branch, cinderline/<REF>.
type JudgeEntry struct {
	Name   string `json:"name"`
	Branch string `json:"branch"`
}

// Skill is a skill package a job names: a public git repository, the commit
// the app resolved, and the package's root in it ("": the repository's root);
// or, with Bundle, a built-in package whose files the app holds, never
// fetched from URL (decision 2026-12-16-bundled-skill-packages).
type Skill struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
	Path   string `json:"path"` // the app's null decodes as ""
	// Downloads are files the package needs that are not in its
	// repository, fetched into its volume once (decision 2026-11-28-skill-downloads).
	Downloads []SkillDownload `json:"downloads"`
	// Bundle is the zip of a built-in package's files, its root; nil: a
	// catalog package, fetched from URL.
	Bundle *SkillBundle `json:"bundle"`
}

// LibrarySkill is a skill people wrote in Cinderline's library: its name,
// its complete SKILL.md, and the bundle of its other files; nil: text only.
type LibrarySkill struct {
	Name   string       `json:"name"`
	Text   string       `json:"text"`
	Bundle *SkillBundle `json:"bundle"`
}

// SkillBundle is a library skill's other files, a zip without SKILL.md, or a
// built-in skill package's files, which the runner downloads by its hash
// (DownloadSkillBundle). Untrusted: checked before the hash becomes a path or
// a URL (run.checkLibrarySkill, run.checkSkill).
type SkillBundle struct {
	SHA256 string `json:"sha256"` // hex, of the whole zip
	Size   int64  `json:"size"`   // bytes, at most MaxSkillBundleBytes
}

// SkillDownload is a file of a skill package for one Docker engine arch:
// fetched from URL, kept only if it has SHA256 (hex), and written at Path,
// relative to the package's root.
type SkillDownload struct {
	Arch       string `json:"arch"` // amd64 or arm64, as the engine names it
	Path       string `json:"path"`
	URL        string `json:"url"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

// JobIssue is the offered issue. Body is untrusted text.
type JobIssue struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Team is the job's team; Agents lists the lead first.
type Team struct {
	Name       string      `json:"name"`
	MaxMinutes int         `json:"max_minutes"`
	MaxTurns   int         `json:"max_turns"`
	Agents     []TeamAgent `json:"agents"`
}

// TeamAgent is one agent of a team.
type TeamAgent struct {
	Name   string  `json:"name"`
	Client string  `json:"client"`
	Model  *string `json:"model"`
	Effort *string `json:"effort"`
	// Skills are the names of the job's Skills this agent loads; nil: all of
	// them, empty: none (decision 2026-12-28-skill-packages-per-agent).
	Skills []string `json:"skills"`
}

// HeldItem says what to do with a held issue's session and clone: keep,
// expire (by the runner's own limits) or drop.
type HeldItem struct {
	Ref     string `json:"ref"`
	Session string `json:"session"`
}

// ReviewItem is a Review issue whose branch the runner keeps current. Merge
// says it may ask the forge to merge the pull request once it is current.
// CIFilesAllowed and DivergedChoice are as the job's, for the pushes that
// keep the branch current.
type ReviewItem struct {
	Ref            string          `json:"ref"`
	Title          string          `json:"title"`
	Merge          bool            `json:"merge"`
	CIFilesAllowed string          `json:"ci_files_allowed"`
	DivergedChoice *DivergedChoice `json:"diverged_choice"`
}

// NextRequest is the body of POST /runs/{ref}/next.
type NextRequest struct {
	ID        string       `json:"id"`    // new per request, the same on a retry
	State     *string      `json:"state"` // the last answer's; nil on the first call
	Last      *LastStep    `json:"last"`
	Sessions  []Session    `json:"sessions"` // never null
	Workspace RunWorkspace `json:"workspace"`
}

// Session is a client session the runner can resume now: on the run's issue
// one per agent that had a turn there, the lead's first; on a sub-issue the
// last turn's. Origin is paused, kept or turn.
type Session struct {
	Issue  string `json:"issue"`
	Agent  string `json:"agent"`
	Origin string `json:"origin"`
}

// RunWorkspace is the run's clone and mounts, and the lines about what the
// runner could not prepare.
type RunWorkspace struct {
	// Branch and Base are left out for a project without a repository,
	// which has neither (decision 2026-12-20-no-repository); always set
	// for one with a repository.
	Branch            string                `json:"branch,omitempty"`
	Base              string                `json:"base,omitempty"`
	ExtraRepositories []WorkspaceRepository `json:"extra_repositories"`
	LinkedProjects    []WorkspaceLink       `json:"linked_projects"`
	Notes             []string              `json:"notes"`
	// NoteCodes has one entry per note, in the order of Notes: its code and
	// values, or nil for a note without one; left out when there are none.
	NoteCodes []*NoteCode `json:"note_codes,omitempty"`
	// Skills are the state of each skill package the job named; left out
	// when it named none.
	Skills []SkillState `json:"skills,omitempty"`
	// LibrarySkills are the state of each library skill the job named,
	// SkillLoaded or SkillFailed; left out when it named none.
	LibrarySkills []SkillState `json:"library_skills,omitempty"`
	// McpServers are the state of each connection the job named,
	// SkillLoaded or SkillFailed; left out when it named none (CL-877).
	McpServers []SkillState `json:"mcp_servers,omitempty"`
	// SetupSeconds is, on the run's first request only, the whole seconds
	// from taking the job to that request (app decision 2026-11-29-time-per-prompt).
	SetupSeconds *int `json:"setup_seconds,omitempty"`
	// Start is, on the run's first request only and when the run created
	// the issue's branch, the full hash of the commit it started from.
	Start *string `json:"start,omitempty"`
	// Prepared is, on the run's first request only, false: the request only
	// claims the job, before the workspace is prepared, and is answered
	// `prepare` (CL-805); nil leaves it out.
	Prepared *bool `json:"prepared,omitempty"`
}

// SkillState is whether the run loaded a skill package the job named: one of
// SkillLoaded, SkillRefusedStrict or SkillFailed.
type SkillState struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// The states of a skill package (decision 2026-11-26-skill-packages in the
// app repository): loaded, refused by a strict runner without a local
// allowance, or failed its check, its fetch or its commit check.
const (
	SkillLoaded        = "loaded"
	SkillRefusedStrict = "refused_strict"
	SkillFailed        = "failed"
)

// WorkspaceRepository is an extra repository the run fetched; URL has no user info.
type WorkspaceRepository struct {
	Path string `json:"path"`
	URL  string `json:"url"`
}

// WorkspaceLink is a linked project with the folders under /linked the run fetched.
type WorkspaceLink struct {
	Key   string   `json:"key"`
	Paths []string `json:"paths"`
}

// LastStep is the step the runner just did and how it ended. Report, Tail,
// Error, Conflicts and Commits are untrusted.
type LastStep struct {
	Step        string  `json:"step"` // run, resolve, check, merge, publish, stop or prepare
	Issue       string  `json:"issue"`
	Agent       *string `json:"agent"`
	Outcome     string  `json:"outcome"`
	ResetsAt    *string `json:"resets_at,omitempty"`    // usage_limit only, UTC; nil when unknown
	Limit       *string `json:"limit,omitempty"`        // usage_limit only: session, week, model_week or credits; nil when unknown (CL-618)
	Held        bool    `json:"held,omitempty"`         // usage_limit only: no new run on this limit starts until ResetsAt (CL-1177)
	MemoryLimit *int64  `json:"memory_limit,omitempty"` // out_of_memory only: the killed container's limit, in bytes
	// Client is the agent client the turn ran in, with the outcome
	// signed_out; nil otherwise (CLR-424, app decision
	// 2026-12-11-signed-out-outcome).
	Client *string `json:"client,omitempty"`
	// Credential is which credential the turn used, with signed_out: one of
	// the Credential* values; nil otherwise.
	Credential *string `json:"credential,omitempty"`
	// Changed is, with a run step's turn, whether it left the clone
	// different: the head moved or the tree is not clean. nil: not known,
	// which the app counts as changed (CLR-475).
	Changed     *bool    `json:"changed,omitempty"`
	Error       *string  `json:"error"`
	Report      *string  `json:"report"`
	Tail        *string  `json:"tail"`
	Usage       *Usage   `json:"usage"`
	Conflicts   []string `json:"conflicts"`
	Commits     *string  `json:"commits"`
	PullRequest *string  `json:"pull_request"` // its URL
	Merge       *string  `json:"merge"`        // merged, closed, pending or failed; nil when not asked
	Commit      *string  `json:"commit"`
	// Merged is, with merge, the branch merged in when it is not the base:
	// the issue's own branch for a combine (CL-578); nil for the base.
	Merged *string `json:"merged,omitempty"`
	// CompareURL and Diff are, with a push_only publish that published, the
	// forge's page comparing the start commit with the branch and the
	// branch's size against it; nil: not known.
	CompareURL *string `json:"compare_url,omitempty"`
	Diff       *Diff   `json:"diff,omitempty"`
	// Checks are, with merge failed because of CI, the checks that failed.
	Checks []FailedCheck `json:"checks,omitempty"`
	// Reason is why the pull request could not be merged, in the forge's own
	// words, or the files of a conflict the runner could not resolve; nil
	// when there is none (CLR-245).
	Reason *string `json:"reason,omitempty"`

	// The codes and values of an Error and a Reason the runner composed
	// (TextCode, decision 2026-12-01-runner-text-codes); "" and nil: none.
	ErrorCode    string         `json:"error_code,omitempty"`
	ErrorValues  map[string]any `json:"error_values,omitempty"`
	ReasonCode   string         `json:"reason_code,omitempty"`
	ReasonValues map[string]any `json:"reason_values,omitempty"`

	// What the push scan found, at publish and stop: a known one comes with
	// the outcome secret, nothing pushed; the others are warnings.
	Secrets []StepSecret `json:"secrets,omitempty"`
	// CIFiles are, with the outcome ci_files at publish and stop, the CI
	// files the branch changes that no person allowed: nothing was pushed
	// (app decision 2026-11-29-ci-files-push-guard). Untrusted: the agent
	// chose them.
	CIFiles []string `json:"ci_files,omitempty"`
	// Refused are the hosts the egress proxy refused during a run, resolve
	// or check step, one per host:port with the first request it read
	// there (app decision 2026-11-25-blocked-host-urls). Untrusted: the
	// agent chose them.
	Refused []RefusedHost `json:"refused,omitempty"`
	// Opened are the hosts on no allowlist the proxy let the agent reach
	// during a run, resolve or check step under the log host policy, each a
	// host:port in lower case (decision 2026-12-08-host-policy). Untrusted:
	// the agent chose them.
	Opened []string `json:"opened,omitempty"`
	// Time is how long the step took; nil on a fact that is no step of its
	// own, as the base merge of the run's first request.
	Time *StepTime `json:"time,omitempty"`
}

// Which of the four places a turn's credential comes from
// (decision 2026-11-30-runner-wide-credentials), as LastStep.Credential
// names them with the outcome signed_out (app decision
// 2026-12-11-signed-out-outcome).
const (
	CredentialProjectKey    = "project_key"
	CredentialProjectSignin = "project_signin"
	CredentialRunnerKey     = "runner_key"
	CredentialRunnerSignin  = "runner_signin"
)

// StepTime is how long a step took on the runner's own clock, in whole
// seconds (app decision 2026-11-29-time-per-prompt). Every part is inside
// Seconds; a nil part is one the step did not have.
type StepTime struct {
	Seconds          int  `json:"seconds"`
	SetupSeconds     *int `json:"setup_seconds,omitempty"`      // run, resolve, check: the container and its services, and attachments
	WaitSeconds      *int `json:"wait_seconds,omitempty"`       // run, resolve: for a place on a model provider
	MergeWaitSeconds *int `json:"merge_wait_seconds,omitempty"` // publish: for the forge to merge
	// CommandSeconds is, on run and resolve, the time inside the agent's
	// tool calls, background shells included, overlapping calls once; nil:
	// the turn made none.
	CommandSeconds *int `json:"command_seconds,omitempty"`
	// Commands are the turn's tool calls of 30 seconds or more, the slowest
	// first, at most 10.
	Commands []StepCommand `json:"commands,omitempty"`
}

// StepCommand is one of a turn's slow tool calls: the tool as the CLI names
// it, and its command line or the nearest thing, after the runner's secret
// redaction. Untrusted: the agent chose it.
type StepCommand struct {
	Tool       string `json:"tool"`
	Text       string `json:"text"`
	Seconds    int    `json:"seconds"`
	Background bool   `json:"background"`
}

// RefusedHost is a host the step's egress proxy refused, why, and the first
// request it read there.
type RefusedHost struct {
	Host   string `json:"host"`   // host:port, in lower case as the allowlist writes it
	Reason string `json:"reason"` // one of the Refused* reasons
	// Method and URL are the first refused request's, the URL
	// scheme://host[:port]/path without query, fragment or user info; nil
	// when the proxy could not read it, as from a client that pins
	// certificates or ignores the runner's CA.
	Method *string `json:"method,omitempty"`
	URL    *string `json:"url,omitempty"`
}

// Why the proxy refused a host (RefusedHost.Reason).
const (
	RefusedNotAllowed     = "not_allowed"     // on no allowlist
	RefusedPrivateAddress = "private_address" // allowed from Cinderline, but a private address (decision 2026-11-19-app-host-addresses)
	RefusedStrict         = "strict"          // allowed from Cinderline, but strict host blocking is on
	RefusedRunnerMachine  = "runner_machine"  // localhost, a loopback address or host.docker.internal
)

// StepSecret is a secret the push scan found: its kind and place, never its
// value (decision 2026-11-17-open-questions-answered, point 2).
type StepSecret struct {
	Kind   string  `json:"kind"` // such as "anthropic key" or "private key block"
	Commit string  `json:"commit"`
	Path   *string `json:"path"` // nil: in the commit's message or author
	Known  bool    `json:"known"`
}

// Usage is the tokens and cost of one agent turn.
type Usage struct {
	Issue            string   `json:"issue"`
	Agent            string   `json:"agent"`
	Model            *string  `json:"model"`                  // nil: the client's default
	ServedModel      *string  `json:"served_model,omitempty"` // the model the turn's output named as the one that answered; nil: none (decision 2026-12-10-served-model)
	Access           *string  `json:"access,omitempty"`       // the access the turn ran on, when its step named one (CL-768); nil: the runner's own order
	InputTokens      int      `json:"input_tokens"`
	OutputTokens     int      `json:"output_tokens"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	CostUSD          *float64 `json:"cost_usd"` // nil: the app estimates it
	// Tools is the turn's tool calls per tool name, counts only (decision
	// 2026-11-24-tool-use-counts); none: the turn counted no tools.
	Tools []ToolCalls `json:"tools,omitempty"`
}

// ToolCalls is how often a turn called one tool, as the agent CLI names it.
type ToolCalls struct {
	Name  string `json:"name"`
	Calls int    `json:"calls"`
}

// NextAnswer is the next step, and the state to send back with the next call.
type NextAnswer struct {
	State string `json:"state"`
	Step  Step   `json:"step"`
}

// Step is one step of the closed set, flat: Kind says which fields it has.
// Nothing in it is ever run, or used as a path or argument, except Prompt
// as the agent's prompt, Token as its MCP token, an attachment's Name once
// it is one safe file name, AllowHosts once each is a valid host:port, and
// the entry's Model and Effort as a job's team agent's are.
type Step struct {
	Kind        string           `json:"kind"`
	Issue       *StepIssue       `json:"issue"`       // run and check
	Agent       string           `json:"agent"`       // run and resolve
	Session     string           `json:"session"`     // run and resolve: new or resume; done: paused or kept
	Token       *string          `json:"token"`       // run and resolve
	Prompt      string           `json:"prompt"`      // run and resolve
	Attachments []StepAttachment `json:"attachments"` // run; nil leaves the folder as it is
	// Client, Model and Effort are the lineup entry the turn runs on (run and
	// resolve, CL-766); Client "": the agent as the job's team names it.
	// Client is only looked up among the clients the runner runs.
	Client string  `json:"client"`
	Model  *string `json:"model"`
	Effort *string `json:"effort"`
	// Access is the entry's access, AccessSignin or AccessKey, compared only
	// (CL-768); nil: the runner's own order.
	Access *string `json:"access"`
	// AllowHosts are host:port pairs a person allowed for the issue's runs
	// (run, resolve and check): checked as allow_hosts entries, and ignored
	// on a strict runner, before they join the step's allowlist.
	AllowHosts []string `json:"allow_hosts"`
	// RepositoryInstructions (run) makes a turn without a token load the
	// repository's own instruction files as one with a token does (CL-1088).
	RepositoryInstructions bool `json:"repository_instructions"`
	// CheckCommand is the project's check command when the app sent the
	// step; an app from before it leaves it out (check).
	CheckCommand string `json:"check_command"`
	// publish
	ResolveConflicts bool   `json:"resolve_conflicts"`
	Merge            bool   `json:"merge"`
	Reason           string `json:"reason"` // only logged

	// PushOnly (publish): commit and push the branch, nothing else; an
	// entry of a comparison (app decision 2026-12-13-agent-comparisons).
	PushOnly bool `json:"push_only"`
	// Description (publish) is the body of the pull request, also of one
	// already open, untrusted markdown; "": the job's issue.body for a new
	// one, and an open one keeps its body (app decision
	// 2026-12-22-pull-request-descriptions).
	Description string `json:"description"`
}

// Diff is a pushed branch's size against its start commit: git diff
// --shortstat's counts and the commits since the start.
type Diff struct {
	Files      int `json:"files"`
	Insertions int `json:"insertions"`
	Deletions  int `json:"deletions"`
	Commits    int `json:"commits"`
}

// StepIssue is the issue or sub-issue of a step.
type StepIssue struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
}

// StepAttachment is a file a run step's agent gets under /attachments.
type StepAttachment struct {
	Issue string `json:"issue"`
	ID    int    `json:"id"`
	Name  string `json:"name"`
}

// SetupRequest is the body of POST /setup, which a runner that holds a setup
// code sends with the code as its bearer token (decision
// 2026-12-21-setup-window, app CL-948).
type SetupRequest struct {
	ExpiresAt time.Time `json:"expires_at"`        // the code's end on the runner
	Closing   bool      `json:"closing,omitempty"` // a person closed the window on the runner
	// Results are what the runner did with the items it got since a request
	// last succeeded, at most MaxSetupResults (CLR-486).
	Results []SetupResult `json:"results,omitempty"`
}

// MaxSetupResults is the most results a setup request carries, and
// MaxSetupItemID the longest item id a result names (the app's contract).
const (
	MaxSetupResults = 50
	MaxSetupItemID  = 64
)

// Outcomes of a SetupResult.
const (
	SetupAdded   = "added"
	SetupRefused = "refused" // the runner changed nothing; Code says why
)

// SetupResult is what the runner did with a setup window's item. A refusal
// is a code only, which takes no values (TextCode's results[].code): no word
// of the runner's, which could hold the repository, reaches the app.
type SetupResult struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Code    string `json:"code,omitempty"`
}

// Setup statuses.
const (
	SetupWaiting = "waiting" // no admin entered the code (yet)
	SetupOpen    = "open"
	SetupClosed  = "closed" // the runner stops asking and forgets the code
)

// SetupAnswer is the app's answer to a setup request.
type SetupAnswer struct {
	Status string `json:"status"`
	// Workspace is the workspace the code was entered in; only with open.
	Workspace *struct {
		Name string `json:"name"`
	} `json:"workspace,omitempty"`
	// Items are what an admin asked of the runner; only with open.
	Items []SetupItem `json:"items,omitempty"`
}

// SetupAddProject is the one kind of SetupItem so far.
const SetupAddProject = "add_project"

// SetupItem is one thing an admin asked through a setup window. An
// add_project item's fields are add's answers; null ones read as "". No
// field names an address: the runner adds at the window's own (CLR-486).
type SetupItem struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	ProjectKey   string `json:"project_key"` // for the runner's messages; the token decides the project
	RunnerToken  string `json:"runner_token"`
	NoRepository bool   `json:"no_repository"`
	Repository   string `json:"repository"`
	Forge        string `json:"forge"` // "": told from the repository's host
	GitToken     string `json:"git_token"`
}
