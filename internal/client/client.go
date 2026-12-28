// Package client defines Client, the agent CLI (Claude Code, Codex, OpenCode,
// Gemini CLI, Mistral Vibe or Antigravity CLI) that runs one agent turn, and Fake, its in-memory stand-in for
// tests. It is not the REST client of the issue tracker, which is its own package.
package client

import (
	"context"
	"path"
	"path/filepath"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

// Client runs agent turns.
type Client interface {
	// Run runs one turn. On failure it returns the parsed result it has, such
	// as the output tail, together with the error.
	Run(ctx context.Context, t Turn) (Result, error)
}

// Turn is one agent turn. An empty SessionID starts a new session; otherwise
// that session is resumed.
type Turn struct {
	Dir string
	// Isolated says Dir is a clone without alternates, whose container gets
	// no repo volume (decision 2026-12-15-comparison-entries point 7).
	Isolated bool
	// OwnState gives the container only the issue's own folder of the
	// client's state volume, so it cannot read another run's session
	// (decision 2026-12-22-own-client-state).
	OwnState  bool
	Prompt    string
	SessionID string
	MaxTurns  int
	// MaxMinutes is the team's time limit for the turn, at which the
	// Environment stops it; 0: none.
	MaxMinutes int
	// Idle is how long the turn may print nothing before the Environment
	// stops it as stalled (CSR-159); 0: never.
	Idle   time.Duration
	Model  string // the agent's model; empty: the client's default
	Effort string // the agent's effort level; empty: the client's default. Not for Gemini CLI or Mistral Vibe, which have no such option
	// Author is the agent's git identity, "<team> / <agent>", the name of its
	// Cinderline token; the clients set it with workspace.Identity (CSR-169).
	Author string
	// Token is the run's scoped Cinderline token for the MCP server; empty
	// gives the agent none, as workers and the Merge Resolver (0122). Never log it.
	Token string
	// RepositoryInstructions loads the repository's own instruction files
	// and project configuration although the turn has no Token; with one
	// they load anyway (decision 2026-12-22-bare-entries).
	RepositoryInstructions bool
	// Skills are the loaded skill packages of the run that the turn's agent
	// gets (app decision 2026-11-26-skill-packages).
	Skills []SkillMount
	// Library is the host folder of the run's library skills, each as
	// skills/<name>/SKILL.md, mounted read-only at
	// workspace.LibrarySkillsPath and loaded as plain skills; "": none.
	// LibrarySkills are their names (app decision 2026-12-01-library-skills).
	Library       string
	LibrarySkills []string
	// Allow is the host:port pairs a person allowed in Cinderline for the
	// turn's issue, which the caller has checked, for the run's allowlist
	// next to the provider's (decision 2026-11-17-hosts-from-cinderline).
	Allow []string
	// OpenHosts is the log-only host policy, as environment.Spec's.
	OpenHosts bool
	// Gateway is the run's connections for the turn, which each client
	// adds as MCP servers at environment.GatewayURL and the proxy serves
	// with their credentials; nil: none (CLR-479). Never log it: it holds
	// the credentials, which go to the proxy's container only.
	Gateway *environment.Gateway
	// Attachments is the host folder of the run's attachments, mounted
	// read-only at workspace.AttachmentsPath; "": the run has none.
	Attachments string
	// Outbox is the host folder mounted writable at workspace.OutboxPath,
	// for the files the agent attaches to the step's issue (CL-648); "":
	// none, as for a resolve step.
	Outbox string
	// Server is the base URL and key of the server the run took on the
	// runner's provider the turn's model names (decision
	// 2026-12-16-provider-servers); nil: the provider's in CLI.Providers.
	Server *Provider
	// Tools is the run's tools mount, taken when it started, so a run keeps
	// its CLIs while new ones go live (CLR-317); nil: the CLI's.
	Tools *tools.Mount
	// Compose is the run's compose file, as environment.Spec's; nil: the
	// default environment.
	Compose *environment.Compose
	// OnLine is called with each line the turn's container prints, as it
	// comes; nil: none.
	OnLine func(line string)
	// OnStart is called once the turn's container starts, as
	// environment.Spec's; nil: none.
	OnStart func()
}

// readsRepository says the CLI loads the repository's own instruction files
// and project configuration. Workers do not: they get what they need in the
// sub-issue (app repository decision 2026-11-05-workers-skip-project-files).
func (t Turn) readsRepository() bool { return t.Token != "" || t.RepositoryInstructions }

// connections are the names of the turn's connections, in the run's order.
func (t Turn) connections() []string {
	if t.Gateway == nil {
		return nil
	}
	names := make([]string, len(t.Gateway.Connections))
	for i, c := range t.Gateway.Connections {
		names[i] = c.Name
	}
	return names
}

// connectionURL is where a turn's container reaches its connection name:
// the gateway, which adds the credential, so the client sends no header.
func connectionURL(name string) string { return environment.GatewayURL + "/" + name }

// SkillMount is a skill package a run loaded: its name, its read-only volume
// with the repository in workspace.SkillRepo, the package's root in the
// repository (Path; "": the repository's root) and what that root holds.
// Every turn mounts the repository at workspace.SkillsPath/<Name>, and each
// client loads the package its own way (docs/skills/client-loading.md).
type SkillMount struct {
	Name, Volume, Path string
	tools.SkillContents
}

// root is where the turn's container sees the package's root.
func (s SkillMount) root() string { return path.Join(workspace.SkillsPath, s.Name, s.Path) }

// mount is the docker flags that mount folder sub of the package's volume
// read-only at dst.
func (s SkillMount) mount(sub, dst string) []string {
	return []string{"--mount", "type=volume,src=" + s.Volume + ",dst=" + dst + ",readonly,volume-subpath=" + sub}
}

// in is folder sub of the package's root ("": the root) as a folder of its volume.
func (s SkillMount) in(sub string) string { return path.Join(workspace.SkillRepo, s.Path, sub) }

// skillFolderMounts mounts each skill folder of the turn's packages (but
// those skip names; nil: none skipped) and each library skill read-only at
// dir/<skill>, for a CLI that looks one level deep. Skill folders are not
// namespaced there, so a skill whose name an earlier package's took is left
// out (the run logs it), and so is a library skill of a name a package's
// skill took. dir is a tmpfs, so the mount points stay out of the
// project's state volume.
func skillFolderMounts(t Turn, dir string, skip func(SkillMount) bool) []string {
	var m []string
	taken := map[string]bool{}
	for _, s := range t.Skills {
		if skip != nil && skip(s) {
			continue
		}
		for _, k := range s.Skills {
			if !taken[k] {
				taken[k] = true
				m = append(m, s.mount(s.in("skills/"+k), dir+"/"+k)...)
			}
		}
	}
	for _, k := range t.LibrarySkills {
		if !taken[k] {
			taken[k] = true
			m = append(m, "-v", filepath.Join(t.Library, "skills", k)+":"+dir+"/"+k+":ro")
		}
	}
	if m == nil {
		return nil
	}
	return append([]string{"--mount", "type=tmpfs,dst=" + dir}, m...)
}

// Result is the parsed outcome of a turn.
type Result struct {
	SessionID     string
	Report        string // the agent's final text
	HitUsageLimit bool
	ResetsAt      time.Time // zero when the client did not report a reset
	HitTurnLimit  bool
	Tail          string // the end of the output, for comments
	Usage         *Usage // nil when the CLI printed none
	// UsageTotal says Usage is the session's total so far, earlier turns
	// included, not the turn's: Codex's (CLR-232).
	UsageTotal bool
	// Tools is the turn's tool calls per tool name, as the CLI names the
	// tool; nil when it made none (decision 2026-11-24-tool-use-counts).
	Tools map[string]int
	// CommandSeconds is the turn's whole seconds inside its tool calls,
	// background shells included and overlapping calls counted once; nil
	// when it made none. Commands are its calls of at least 30 seconds, the
	// slowest first, at most 10 (app decision 2026-11-29-time-per-prompt).
	CommandSeconds *int
	Commands       []Command
	// Windows are the subscription's usage windows of the turn's last
	// rate-limit event (Claude Code's); nil: the turn printed none, as on an
	// API key. Both windows nil: the event had none to read (CLR-362).
	Windows *Windows
	// RateLimit is what decided a Claude turn's usage limit; nil: no
	// usage limit, or another client's (CLR-386).
	RateLimit *RateLimit
	// ServedModel is the model the turn's own output names as the one that
	// answered; of several, the one with the most output tokens. "": the
	// output names none, never Turn.Model (decision 2026-12-10-served-model).
	ServedModel string
	// SignedOut says the client's output shows its sign-in or key was
	// refused before the agent did any work: the turn's credential is dead
	// and the same turn would fail again (CLR-424). Each CLI reads it from
	// its own output: Claude Code's error events (claude.go), and the HTTP
	// 401 or 403 Codex's and Antigravity CLI's error texts name, only where
	// those clients put the status, never a bare number or word elsewhere
	// in a message (codex.go, agy.go; decision
	// 2026-12-16-signed-out-status-position).
	SignedOut bool
}

// mostOutput is the model of the most output tokens, of a turn's output
// tokens per model; a tie goes to the first name in order, "" for none.
func mostOutput(out map[string]int) string {
	best := ""
	for m, n := range out {
		if m != "" && (best == "" || n > out[best] || n == out[best] && m < best) {
			best = m
		}
	}
	return best
}

// Windows are a subscription's 5-hour and weekly usage windows: a Claude
// turn's, or a Codex sign-in's as Models reads them.
type Windows struct {
	FiveHour *Window `json:"five_hour,omitempty"`
	SevenDay *Window `json:"seven_day,omitempty"`
}

// Window is one usage window: the share used, 0 to 1, and when it resets.
type Window struct {
	Utilization float64   `json:"utilization"`
	ResetsAt    time.Time `json:"resets_at"`
}

// resetTime is a client's reset at sec, Unix seconds, in UTC; zero for none
// or one past the year 9999, which RFC3339, and so JSON, cannot hold.
func resetTime(sec int64) time.Time {
	if sec <= 0 || sec > 253402300799 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// countTool counts one call of the tool name; a call without a name is not counted.
func (r *Result) countTool(name string) {
	if name == "" {
		return
	}
	if r.Tools == nil {
		r.Tools = map[string]int{}
	}
	r.Tools[name]++
}

// Usage is the tokens and cost of one turn (EMBER-112), or a session's total
// so far (Result.UsageTotal). Its JSON is a session note's.
type Usage struct {
	InputTokens      int      `json:"input_tokens"`
	OutputTokens     int      `json:"output_tokens"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	CostUSD          *float64 `json:"cost_usd,omitempty"` // nil: the CLI printed none, so Cinderline estimates it
}

// Since is the usage a session total u added to the earlier total prev,
// each count at least 0. Its cost is u's: only Codex reports totals, and it
// prints none.
func (u Usage) Since(prev Usage) Usage {
	return Usage{
		InputTokens:      max(u.InputTokens-prev.InputTokens, 0),
		OutputTokens:     max(u.OutputTokens-prev.OutputTokens, 0),
		CacheReadTokens:  max(u.CacheReadTokens-prev.CacheReadTokens, 0),
		CacheWriteTokens: max(u.CacheWriteTokens-prev.CacheWriteTokens, 0),
		CostUSD:          u.CostUSD,
	}
}
