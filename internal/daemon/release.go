package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// releaseURL is the latest release of the repository scripts/install.sh
// downloads from (decision 2026-12-05-auto-update); a variable so tests serve it.
var releaseURL = "https://api.github.com/repos/rodo-software/" + name.Name + "-runner/releases/latest"

// firstRelease and releaseEvery are when the runner looks for its latest
// release: 5 minutes after start and then every hour, as the agent CLIs'
// check (decision 2026-11-27-agent-cli-updates); variables so tests are quick.
var (
	firstRelease = 5 * time.Minute
	releaseEvery = time.Hour
)

// releaseVersion is the only version the runner takes, its own or a
// release's: digits and dots.
var releaseVersion = regexp.MustCompile(`^[0-9]{1,9}(\.[0-9]{1,9}){0,9}$`)

// releases finds out which release of the runner is the latest and keeps
// the last successful answer in memory.
type releases struct {
	version string // the running build's
	log     *slog.Logger
	url     string
	http    *http.Client
	now     chan struct{} // a 426: check at once

	first, every time.Duration // firstRelease and releaseEvery

	mu   sync.Mutex
	last *localapi.Release
}

func newReleases(version string, log *slog.Logger) *releases {
	return &releases{version: version, log: log, url: releaseURL, http: &http.Client{Timeout: time.Minute}, now: make(chan struct{}, 1), first: firstRelease, every: releaseEvery}
}

// Run checks firstRelease after start, then every releaseEvery and at once
// after a 426, until ctx is done. A build whose version is not digits and
// dots (dev), or one whose install script downloads from elsewhere
// (CINDERLINE_DOWNLOAD_URL), never checks.
func (r *releases) Run(ctx context.Context) {
	if !releaseVersion.MatchString(r.version) || os.Getenv(strings.ToUpper(name.Name)+"_DOWNLOAD_URL") != "" {
		return
	}
	wait := time.NewTimer(r.first)
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		case <-r.now:
		}
		r.check(ctx)
		wait.Reset(r.every)
	}
}

// UpgradeRequired asks for a check at once; one already asked for is enough.
func (r *releases) UpgradeRequired() {
	select {
	case r.now <- struct{}{}:
	default:
	}
}

// Latest is the last successful check's result; nil before the first.
func (r *releases) Latest() *localapi.Release {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// check asks GitHub for the latest release. A failure keeps the last result
// and logs one warning.
func (r *releases) check(ctx context.Context) {
	rel, err := r.fetch(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("latest runner release not checked, keeping the last answer", "err", err)
		}
		return
	}
	r.mu.Lock()
	r.last = rel
	r.mu.Unlock()
}

func (r *releases) fetch(ctx context.Context) (*localapi.Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", r.url, resp.Status)
	}
	var rel struct {
		Tag       string    `json:"tag_name"`
		Published time.Time `json:"published_at"`
	}
	// A release lists its assets: a few dozen, well under a MiB.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("%s: %w", r.url, err)
	}
	v := strings.TrimPrefix(rel.Tag, "v")
	if !releaseVersion.MatchString(v) {
		return nil, fmt.Errorf("unexpected release %q", rel.Tag)
	}
	if rel.Published.IsZero() {
		return nil, fmt.Errorf("release %s has no publication time", rel.Tag)
	}
	return &localapi.Release{Latest: v, Published: rel.Published, Behind: lower(r.version, v)}, nil
}

// lower says whether version a is lower than b, both releaseVersion's,
// part by part as numbers, a missing part 0.
func lower(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(pa), len(pb)) {
		x, y := 0, 0
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}
