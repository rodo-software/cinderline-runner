package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/transcript"
)

// maxRuns is the most runs GET /api/runs answers.
const maxRuns = 500

// followEvery is how often the events of a step in flight read its file
// again for what was appended.
const followEvery = 300 * time.Millisecond

// runJSON is what the list and the detail of a run share.
type runJSON struct {
	Project  string    `json:"project"` // its ID, which names the run in links and requests
	Label    string    `json:"label"`   // the project as a person knows it
	Issue    string    `json:"issue"`
	Run      string    `json:"run"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"` // left out while the run is live, or when it died
	Live     bool      `json:"live"`
	Manager  bool      `json:"manager"`
	Outcome  string    `json:"outcome"`
	IssueURL string    `json:"issue_url"`
}

type stepJSON struct {
	N       int       `json:"n"`
	Kind    string    `json:"kind"`
	Agent   string    `json:"agent"`
	Client  string    `json:"client"`
	Model   string    `json:"model"`
	Served  string    `json:"served_model,omitempty"` // the model the turn's output named (CLR-417)
	Start   time.Time `json:"start"`
	End     time.Time `json:"end,omitzero"` // left out while the step runs, or when the runner died in it
	Outcome string    `json:"outcome"`
	Error   string    `json:"error"`
}

// inFlight is the issues the daemon has a run in flight for, each as
// project ID/ref: two projects with one key share refs. Read it before
// the transcripts: a run that ends in between then still counts as live, and
// the page asks again, where the other way round it would look like one that
// died and the page would stop.
func (h *Handlers) inFlight() []string {
	if h.Status == nil {
		return nil
	}
	var refs []string
	for _, p := range h.Status().Projects {
		for _, ref := range append(slices.Clone(p.Issues), p.Manager) {
			refs = append(refs, p.ID+"/"+ref)
		}
	}
	return refs
}

// live says whether ri is in flight: the newest run of an issue in inFlight.
// Its last step on disk does not tell: between two steps it has ended while
// the run goes on (CLR-521), and one the runner died in never ends (CLR-567).
func (h *Handlers) live(ri transcript.RunInfo, inFlight []string) bool {
	if h.Status == nil {
		return !ri.Ended
	}
	return slices.Contains(inFlight, ri.Project+"/"+ri.Issue) && h.Transcripts.Latest(ri.Project, ri.Issue) == ri.Run
}

// toRun is ri for the page. A run that died has no end and no outcome.
func toRun(h *Handlers, ri transcript.RunInfo, inFlight []string) runJSON {
	r := runJSON{Project: ri.Project, Label: label(h.Config(), ri.Project), Issue: ri.Issue, Run: ri.Run, Start: ri.Start, End: ri.End, Live: h.live(ri, inFlight),
		Manager: ri.Manager, Outcome: ri.Outcome, IssueURL: issueURL(h.Config(), ri.Project, ri.Issue)}
	if r.Live {
		r.End, r.Outcome = time.Time{}, "" // they are the last step's, not the run's
	}
	return r
}

// projectOf is the project with that ID; nil for one the config no longer has.
func projectOf(cfg *config.Config, id string) *config.Project {
	i := slices.IndexFunc(cfg.Projects, func(p config.Project) bool { return p.ID() == id })
	if i < 0 {
		return nil
	}
	return &cfg.Projects[i]
}

// label is the label of the project with that ID; the ID itself, the name of
// its folder, for a project the config no longer has.
func label(cfg *config.Config, id string) string {
	if p := projectOf(cfg, id); p != nil {
		return p.Label()
	}
	return id
}

// issueURL is the issue's page in Cinderline: the number after the key's
// dash (CLR-12.1 gives 12.1) under the url of the project with ID project;
// empty for a project the config no longer has.
func issueURL(cfg *config.Config, project, issue string) string {
	p := projectOf(cfg, project)
	_, num, ok := strings.Cut(issue, "-")
	if p == nil || !ok {
		return ""
	}
	u, err := url.JoinPath(p.URL, "projects", p.Key, "issues", num)
	if err != nil {
		return ""
	}
	return u
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// runRoutes adds the runs of the transcript store to mux.
func runRoutes(mux *http.ServeMux, h *Handlers) {
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		n := 100
		if v := q.Get("limit"); v != "" {
			var err error
			if n, err = strconv.Atoi(v); err != nil || n < 1 || n > maxRuns {
				http.Error(w, "limit must be a number of runs from 1 to "+strconv.Itoa(maxRuns), http.StatusBadRequest)
				return
			}
		}
		project := q.Get("project")
		if project != "" && !transcript.Plain(project) {
			http.Error(w, "project is not a plain name", http.StatusBadRequest)
			return
		}
		inFlight, lang := h.inFlight(), h.language(nil)
		runs := h.Transcripts.List()
		slices.SortStableFunc(runs, func(a, b transcript.RunName) int { return b.Start.Compare(a.Start) })
		out := []any{} // [] rather than null when there are none
		for _, rn := range runs {
			if len(out) == n {
				break
			}
			if project == "" || rn.Project == project {
				ri, _, _ := h.Transcripts.Info(rn.Project, rn.Issue, rn.Run) // List gives run IDs only
				run := toRun(h, ri, inFlight)
				var now string // left out of a finished run, which does nothing now
				if run.Live {
					now = activity(h.Transcripts, lang, ri.Project, ri.Issue, ri.Run)
				}
				out = append(out, struct {
					runJSON
					Steps    int    `json:"steps"`
					Activity string `json:"activity,omitempty"`
				}{run, ri.Steps, now})
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/runs/{project}/{issue}/{run}", func(w http.ResponseWriter, r *http.Request) {
		project, issue, run := r.PathValue("project"), r.PathValue("issue"), r.PathValue("run")
		if !transcript.Plain(project) || !transcript.Plain(issue) || !transcript.Plain(run) {
			http.Error(w, "not a plain name", http.StatusBadRequest)
			return
		}
		inFlight := h.inFlight()
		ri, steps, ok := h.Transcripts.Info(project, issue, run)
		if !ok || len(steps) == 0 {
			http.NotFound(w, r)
			return
		}
		out := make([]stepJSON, len(steps))
		for i, st := range steps {
			out[i] = stepJSON{N: st.N, Kind: st.Kind, Agent: st.Agent, Client: st.Client, Model: st.Model, Served: st.ServedModel,
				Start: st.Start, End: st.End, Outcome: st.Outcome, Error: st.Error}
		}
		writeJSON(w, struct {
			runJSON
			Steps []stepJSON `json:"steps"`
		}{toRun(h, ri, inFlight), out})
	})
	mux.HandleFunc("GET /api/runs/{project}/{issue}/{run}/steps/{n}/events", func(w http.ResponseWriter, r *http.Request) {
		project, issue, run := r.PathValue("project"), r.PathValue("issue"), r.PathValue("run")
		if !transcript.Plain(project) || !transcript.Plain(issue) || !transcript.Plain(run) {
			http.Error(w, "not a plain name", http.StatusBadRequest)
			return
		}
		n, err := strconv.Atoi(r.PathValue("n"))
		if err != nil || n < 1 {
			http.Error(w, "step must be a number from 1", http.StatusBadRequest)
			return
		}
		f, err := h.Transcripts.Open(project, issue, run, n)
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close()
		streamStep(r, newSSE(w), f, h.Tick*pingTicks)
	})
	// More specific than {run}, so it wins over a run named stats, which the
	// store's run names, made from a time, never are.
	mux.HandleFunc("GET /api/runs/{project}/{issue}/stats", func(w http.ResponseWriter, r *http.Request) {
		project, issue := r.PathValue("project"), r.PathValue("issue")
		if !transcript.Plain(project) || !transcript.Plain(issue) {
			http.Error(w, "not a plain name", http.StatusBadRequest)
			return
		}
		streamStats(r, newSSE(w), h, project, issue)
	})
}

// streamStats sends the run's containers now and every h.StatsEvery until
// the request ends: docker is asked only while a page watches (decision
// 2026-11-26-local-web-page), once per page. A docker error is an event
// with its text, and the stream goes on.
func streamStats(r *http.Request, s sse, h *Handlers, project, issue string) {
	t := time.NewTicker(h.StatsEvery)
	defer t.Stop()
	for {
		ev := struct {
			Time       time.Time                    `json:"time"`
			Containers []environment.ContainerStats `json:"containers"`
			Error      string                       `json:"error,omitempty"`
		}{Time: time.Now()}
		cs, err := h.Stats(r.Context(), project, issue)
		if r.Context().Err() != nil {
			return
		}
		if ev.Containers = cs; cs == nil {
			ev.Containers = []environment.ContainerStats{} // [] rather than null
		}
		if err != nil {
			ev.Error = err.Error()
		}
		b, _ := json.Marshal(ev) // cannot fail: strings, numbers, a time
		if s.send(b) != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

// streamStep sends each line of a step's file from the first on, an out
// line with the events parsed from it and, when it has escapes, its text as
// shown in front, so the stored line stays
// raw and parsing never slows the writing of a transcript, then
// follows the file until its end line or the request's end. A bufio.Reader
// tries its reader again after io.EOF, so reading on picks up what was
// appended.
func streamStep(r *http.Request, s sse, f io.Reader, pingEvery time.Duration) {
	if s.ping() != nil { // sends the headers when there is nothing to send yet
		return
	}
	rd := bufio.NewReader(f)
	var part []byte   // a line read up to the end of the file, without its newline yet
	var client string // of the start line: picks the parser of out lines
	poll := time.NewTicker(followEvery)
	defer poll.Stop()
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		b, err := rd.ReadBytes('\n')
		part = append(part, b...)
		if err == nil {
			line := part[:len(part)-1]
			part = nil
			var l struct{ Type, Client, Line string }
			// Every stored line is an object that starts with {"t":, so an out
			// line's events go in front of it without encoding it again. Any
			// other line, only in a damaged file, is skipped.
			ok := json.Unmarshal(line, &l) == nil && bytes.HasPrefix(line, []byte(`{"`))
			if l.Type == "start" {
				client = l.Client
			}
			if ok {
				head := []byte("{")
				if l.Type == "out" {
					events := parseOut(client, l.Line)
					for i := range events {
						if events[i].Kind == "tool_result" {
							events[i].Text = shown(events[i].Text)
						}
					}
					ev, _ := json.Marshal(events) // cannot fail: strings, numbers, bools
					head = fmt.Appendf(head, `"events":%s,`, ev)
					if text := shown(l.Line); text != l.Line { // a line with escapes or controls
						t, _ := json.Marshal(text)
						head = fmt.Appendf(head, `"text":%s,`, t)
					}
				}
				if s.send(append(head, line[1:]...)) != nil {
					return
				}
			}
			if l.Type == "end" { // a step writes nothing after it
				s.done()
				return
			}
			continue
		}
		if err != io.EOF {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		case <-ping.C:
			if s.ping() != nil {
				return
			}
		}
	}
}
