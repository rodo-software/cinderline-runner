// Package environment defines Environment, where an agent turn runs, and
// Fake, its in-memory stand-in for tests.
package environment

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Environment runs agent turns, each in a fresh container with its own
// private services, so nothing one turn started outlives it (Willem's
// decision on CSR-31: a process left behind could read a later turn's
// token). Only data carries over: the issue's clone, and its services'
// named volumes until Drop (decision 2026-12-09-compose-volumes-per-issue).
type Environment interface {
	// Run runs s.Cmd and returns its whole output, standard output and error
	// interleaved. A command that ran and failed returns an error with an
	// ExitCode method; one stopped at s.Timeout returns ErrTimeout, one
	// killed at its memory limit an *OutOfMemoryError.
	Run(ctx context.Context, s Spec) (string, error)
	// Cleanup removes what an earlier process left, at start, while no run
	// is in progress.
	Cleanup(ctx context.Context) error
	// Drop removes what the issue's turns kept for its next ones: its
	// services' named volumes. It is called when its clone is removed.
	Drop(ctx context.Context, issue string) error
}

// ErrTimeout is a run stopped at its Timeout, the team's max_minutes.
var ErrTimeout = errors.New("stopped at the time limit")

// ErrIdle is a run stopped because it printed nothing for its Idle limit:
// stalled, as an agent that waits inside its session (CSR-159).
var ErrIdle = errors.New("stopped as idle")

// OutOfMemoryError is a run whose container went over its memory limit and
// was killed (CLR-217).
type OutOfMemoryError struct {
	Limit int64 // the container's memory limit, in bytes
}

func (e *OutOfMemoryError) Error() string {
	return fmt.Sprintf("killed at the memory limit of %d bytes", e.Limit)
}

// Spec is one agent turn.
type Spec struct {
	Issue  string   // the issue's ref, in names and labels
	Dir    string   // the working directory: the issue's clone
	Mounts []string // docker run flags that mount the clone, the tools and the state
	// Compose is the compose file the turn runs in, its run's from prepare
	// to end, so another run's prepare cannot switch it (CLR-525); nil: the
	// default environment.
	Compose *Compose
	// Env is all the container gets besides the proxy settings: the
	// turn's model credential, its scoped token and the client's settings,
	// or what the branch changed for a check, as KEY=value.
	Env     []string
	Cmd     []string
	Stdin   string
	Timeout time.Duration // 0: none
	// Idle stops the run once its output was silent this long; 0: never.
	Idle time.Duration
	// Allow is the client's provider hosts, as host:port, for the run's
	// network allowlist next to the project's (CSR-63).
	Allow []string
	// AppAllow holds app-approved host:port pairs. Unlike local config and
	// provider hosts, these may connect only to public addresses.
	AppAllow []string
	// OpenHosts is the log-only host policy: the run's proxy lets the agent
	// reach any public host (CLR-341). It is per run, as a provider's own
	// policy may make a run stricter than its project (CLR-446).
	OpenHosts bool
	// Gateway is the turn's connections, which the run's proxy serves at
	// GatewayURL with their credentials (decision 2026-12-19-connection-gateway);
	// nil: no gateway, as before.
	Gateway *Gateway
	// OnLine is called with each line of the output as it comes, the last
	// one without its newline too; nil: none.
	OnLine func(line string)
	// OnStart is called once, in Run's goroutine, when everything the
	// container needs is up and Timeout begins; nil: none.
	OnStart func()
}

// Gateway is the configuration of the proxy's gateway, $PROXY_GATEWAY
// (images/proxy/cmd): Strict is the turn's strict host policy. It holds
// credentials: it goes to the proxy's container only, never an agent's.
type Gateway struct {
	Strict      bool         `json:"strict"`
	Connections []Connection `json:"connections"`
	// Token gives a SignIn connection's current access token, which the
	// gateway asks for at each request (serveTokens). refused is the last one
	// its server answered 401 to, "" for none, which is then renewed. A
	// sign-in that is over is ErrSignedOut. nil: no connection has a sign-in.
	Token func(ctx context.Context, c Connection, refused string) (string, error) `json:"-"`
}

// Connection is a connection the gateway serves at GatewayURL/<Name>.
type Connection struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	Header     string `json:"header"`     // "": Authorization, with "Bearer "
	Credential string `json:"credential"` // "": none, no header added
	// SignIn: no token is here, the gateway asks for it (Gateway.Token).
	SignIn bool `json:"sign_in,omitempty"`
}

// GatewayURL is where an agent reaches its turn's connections, each at
// GatewayURL/<name>: the gateway's port beside the egress proxy's on the
// run's network. A plain http address: the network is the run's own.
const GatewayURL = "http://" + gatewayHost

// gatewayHost is the gateway's host:port, on the proxy's allowlist when a
// turn has one, so a client that sends its http requests through the
// proxy reaches it as one that does not.
const gatewayHost = "proxy:3129"

// Tail is the end of a turn's output kept for comments: the last 40 lines,
// at most 4,000 characters, as today.
func Tail(output string) string { return tail(output, 40, 4000) }
