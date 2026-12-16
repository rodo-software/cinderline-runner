package run

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
)

// refusingClient has the proxy refuse hosts during each turn, as Docker's
// OnRefused does when the turn ends.
type refusingClient struct {
	*client.Fake
	refuse func()
}

func (r refusingClient) Run(ctx context.Context, t client.Turn) (client.Result, error) {
	r.refuse()
	return r.Fake.Run(ctx, t)
}

// refusingEnv does the same during a check.
type refusingEnv struct {
	*environment.Fake
	refuse func()
}

func (r refusingEnv) Run(ctx context.Context, s environment.Spec) (string, error) {
	r.refuse()
	return r.Fake.Run(ctx, s)
}

const checkStep = `{"kind":"check","issue":{"ref":"CSR-1","title":"Fix it"}}`

// CLR-193: each run, resolve and check step reports the hosts the proxy
// refused during it, once each, in lower case, and only well-formed ones;
// what came before the step is not its own. The report still counts every
// refused connection.
func TestEachStepReportsItsRefusedHosts(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "Done.")}
	f.p.Clients["claude"] = refusingClient{f.cl, func() {
		for _, hp := range []string{"Evil.Example:443", "pypi.org:443", "evil.example:443", "garbage:"} {
			f.p.AddRefused("CSR-1", notAllowed(hp))
		}
	}}
	f.env.Runs = []environment.RunReply{{}}
	f.p.Env = refusingEnv{f.env, func() { f.p.AddRefused("CSR-1", notAllowed("files.pythonhosted.org:443")) }}
	f.p.AddRefused("CSR-1", notAllowed("before.example:443"))
	app := &fakeApp{onNext: stepsOf(runNew, checkStep, `{"kind":"stop"}`)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 3 {
		t.Fatalf("lasts = %+v", lasts)
	}
	if got := hostsOf(lasts[0].Refused); !slices.Equal(got, []string{"evil.example:443", "pypi.org:443"}) {
		t.Errorf("run step refused %q", got)
	}
	if got := hostsOf(lasts[1].Refused); lasts[1].Step != "check" || !slices.Equal(got, []string{"files.pythonhosted.org:443"}) {
		t.Errorf("check step %s refused %q", lasts[1].Step, got)
	}
	if got := lasts[2].Refused; got != nil {
		t.Errorf("stop step refused %v, want none", got)
	}
	if f.p.refused != 6 {
		t.Errorf("refused count %d, want 6", f.p.refused)
	}
}

// CLR-193: the hosts a person allowed for the issue join the step's
// allowlist, each checked as an allow_hosts entry; an invalid one is
// dropped, not the step. On a strict runner none joins.
func TestAStepOpensTheHostsAPersonAllowed(t *testing.T) {
	allow := `"allow_hosts":["PyPI.org:443","localhost:8080","host.docker.internal:11434","127.0.0.1:1","*.evil.example:443","evil.example","files.pythonhosted.org:443","93.184.216.34:443","172.17.0.1:80","192.168.1.1:80","10.0.0.5:443","169.254.169.254:80","0.0.0.0:80"],`
	for _, strict := range []bool{false, true} {
		f := newFixture(t)
		var logs bytes.Buffer
		f.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
		if strict {
			f.p.HostPolicy = config.HostsStrict
		}
		f.cl.Runs = []client.RunReply{ok("s", "Done.")}
		f.env.Runs = []environment.RunReply{{}}
		run := strings.Replace(runNew, `"prompt"`, allow+`"prompt"`, 1)
		check := strings.Replace(checkStep, `"issue"`, allow+`"issue"`, 1)
		app := &fakeApp{onNext: stepsOf(run, check)}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		var want []string
		if !strict {
			want = []string{"pypi.org:443", "files.pythonhosted.org:443", "93.184.216.34:443"}
		}
		if lasts := app.lasts(); len(lasts) != 2 || lasts[0].Outcome != "finished" || lasts[1].Outcome != "passed" {
			t.Errorf("strict %v: lasts = %+v", strict, lasts)
		}
		if got := turns(f.cl)[0].Allow; !slices.Equal(got, want) {
			t.Errorf("strict %v: turn allows %q, want %q", strict, got, want)
		}
		if got := f.env.Calls()[0].Args[0].(environment.Spec).AppAllow; !slices.Equal(got, want) {
			t.Errorf("strict %v: check allows %q, want %q", strict, got, want)
		}
		if !strict {
			for _, hp := range []string{"172.17.0.1:80", "192.168.1.1:80", "10.0.0.5:443", "169.254.169.254:80", "0.0.0.0:80"} {
				if !strings.Contains(logs.String(), `msg="host allowed in Cinderline dropped:`) || !strings.Contains(logs.String(), "host="+hp) {
					t.Errorf("missing drop log for %s: %s", hp, logs.String())
				}
			}
		}
	}
}

// notAllowed is a refusal of hp as on no allowlist, without its request.
func notAllowed(hp string) environment.Refusal {
	return environment.Refusal{Host: hp, Reason: cinderline.RefusedNotAllowed}
}

// hostsOf is the host:port of each refused host.
func hostsOf(rs []cinderline.RefusedHost) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Host)
	}
	return out
}

// CLR-248: a step reports each refused host once, with the proxy's reason
// and the first request the proxy read there, also when an earlier
// connection to it had none; at most 20 hosts.
func TestAStepReportsEachHostsReasonAndFirstRequest(t *testing.T) {
	f := newFixture(t)
	refuse := func(hp, reason, method, url string) {
		f.p.AddRefused("CSR-1", environment.Refusal{Host: hp, Reason: reason, Method: method, URL: url})
	}
	refuse("pinned.example:443", cinderline.RefusedNotAllowed, "", "")
	refuse("pinned.example:443", cinderline.RefusedNotAllowed, "GET", "https://pinned.example/first")
	refuse("pinned.example:443", cinderline.RefusedNotAllowed, "POST", "https://pinned.example/second")
	refuse("localhost:8080", cinderline.RefusedRunnerMachine, "", "")
	refuse("internal.example:443", cinderline.RefusedPrivateAddress, "GET", "https://internal.example/")
	for i := range 30 {
		refuse(fmt.Sprintf("h%d.example:443", i), cinderline.RefusedNotAllowed, "", "")
	}
	got := f.p.takeRefused("CSR-1", nil, false)
	if len(got) != cinderline.MaxRefused || got[19].Host != "h16.example:443" {
		t.Fatalf("refused %q, want the first 20 hosts", hostsOf(got))
	}
	if r := got[0]; r.Reason != "not_allowed" || r.Method == nil || *r.Method != "GET" || *r.URL != "https://pinned.example/first" {
		t.Errorf("pinned.example = %+v, want its first request", r)
	}
	if r := got[1]; r.Host != "localhost:8080" || r.Reason != "runner_machine" || r.URL != nil {
		t.Errorf("localhost = %+v", r)
	}
	if r := got[2]; r.Reason != "private_address" || *r.URL != "https://internal.example/" {
		t.Errorf("internal.example = %+v", r)
	}
	if f.p.refused != 35 {
		t.Errorf("refused count %d, want every connection", f.p.refused)
	}
}

// CLR-248: a host a person allowed in Cinderline that the proxy still
// found on no allowlist was dropped by the runner: on a strict runner it is
// reported as strict, otherwise as a private address. The proxy's own
// reasons and the hosts the step did not allow stay.
func TestAStepReportsWhyItDroppedAnAllowedHost(t *testing.T) {
	allow := `"allow_hosts":["PyPI.org:443","10.0.0.5:443","localhost:8080"],`
	for _, strict := range []bool{false, true} {
		f := newFixture(t)
		if strict {
			f.p.HostPolicy = config.HostsStrict
		}
		f.cl.Runs = []client.RunReply{ok("s", "Done.")}
		f.p.Clients["claude"] = refusingClient{f.cl, func() {
			f.p.AddRefused("CSR-1", notAllowed("pypi.org:443"))
			f.p.AddRefused("CSR-1", notAllowed("10.0.0.5:443"))
			f.p.AddRefused("CSR-1", environment.Refusal{Host: "localhost:8080", Reason: cinderline.RefusedRunnerMachine})
			f.p.AddRefused("CSR-1", notAllowed("other.example:443"))
			f.p.AddRefused("CSR-1", environment.Refusal{Host: "app.example:443", Reason: cinderline.RefusedPrivateAddress})
		}}
		app := &fakeApp{onNext: stepsOf(strings.Replace(runNew, `"prompt"`, allow+`"prompt"`, 1))}
		if _, err := f.run(t, app); err != nil {
			t.Fatal(err)
		}
		dropped := map[bool]string{false: "private_address", true: "strict"}[strict]
		var got []string
		for _, r := range app.lasts()[0].Refused {
			got = append(got, r.Host+" "+r.Reason)
		}
		want := []string{"pypi.org:443 " + dropped, "10.0.0.5:443 " + dropped, "localhost:8080 runner_machine", "other.example:443 not_allowed", "app.example:443 private_address"}
		if !slices.Equal(got, want) {
			t.Errorf("strict %v: refused %q, want %q", strict, got, want)
		}
	}
}

// CLR-398: a step reports the hosts the log host policy opened during it
// as last.opened, once each in lower case; an earlier step's are not its
// own, and a step that opened none reports none. CLR-461: a host with an
// underscore or a trailing dot is reported too, the dot trimmed.
func TestAStepReportsTheHostsItOpened(t *testing.T) {
	f := newFixture(t)
	f.cl.Runs = []client.RunReply{ok("s", "Done."), ok("s", "Done.")}
	f.p.AddOpened("CSR-1", "before.example", "443")
	first := true
	f.p.Clients["claude"] = refusingClient{f.cl, func() {
		if first {
			for _, hp := range [][2]string{{"Any.Example", "443"}, {"any.example", "443"}, {"other.example", "8080"}, {"odd_host.example.", "443"}} {
				f.p.AddOpened("CSR-1", hp[0], hp[1])
			}
		}
		first = false
	}}
	resume := strings.Replace(runNew, `"session":"new"`, `"session":"resume"`, 1)
	app := &fakeApp{onNext: stepsOf(runNew, resume)}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if want := []string{"any.example:443", "other.example:8080", "odd_host.example:443"}; !slices.Equal(lasts[0].Opened, want) {
		t.Errorf("first step opened %q, want %q", lasts[0].Opened, want)
	}
	if lasts[1].Opened != nil {
		t.Errorf("second step opened %q, want none", lasts[1].Opened)
	}
}

// CLR-461: AddOpened keeps a host the proxy logged with a spelling the
// allowlist pattern refuses: one trailing dot is trimmed, an underscore is
// kept, an IPv6 address is reported bracketed, and only a value that does
// not parse as a host and port is dropped. Each host is still reported
// once, at most MaxOpened.
func TestAddOpenedKeepsOddHostSpellings(t *testing.T) {
	f := newFixture(t)
	f.p.AddOpened("CSR-1", "Attacker.Example.", "443")
	f.p.AddOpened("CSR-1", "attacker.example", "443") // the same once the dot is trimmed: reported once
	f.p.AddOpened("CSR-1", "a_b.attacker.example", "443")
	f.p.AddOpened("CSR-1", "2001:DB8::1", "443")
	f.p.AddOpened("CSR-1", "", "443")        // no host
	f.p.AddOpened("CSR-1", "x.example", "")  // no port
	f.p.AddOpened("CSR-1", "x.example", "0") // port not in 1-65535
	f.p.AddOpened("CSR-1", "x.example", "65536")
	f.p.AddOpened("CSR-1", "x.example", "44x")
	f.p.AddOpened("CSR-1", "x.example", "0443") // the app's port pattern refuses a leading zero
	for i := range 30 {
		f.p.AddOpened("CSR-1", fmt.Sprintf("h%d.example", i), "443")
	}
	want := []string{"attacker.example:443", "a_b.attacker.example:443", "[2001:db8::1]:443"}
	want = append(want, []string{"h0.example:443", "h1.example:443", "h2.example:443", "h3.example:443", "h4.example:443",
		"h5.example:443", "h6.example:443", "h7.example:443", "h8.example:443", "h9.example:443",
		"h10.example:443", "h11.example:443", "h12.example:443", "h13.example:443", "h14.example:443",
		"h15.example:443", "h16.example:443"}...) // the first MaxOpened, odd spellings included
	if got := f.p.takeOpened("CSR-1"); !slices.Equal(got, want) {
		t.Errorf("opened %q, want %q", got, want)
	}
}

// CLR-273: an app approval of the web page's port on the runner's own
// machine never joins a step's allowlist.
func TestAnAppApprovalNeverOpensTheWebPort(t *testing.T) {
	f := newFixture(t)
	web := strconv.Itoa(config.DefaultWebPort)
	hosts := []string{"host.docker.internal:" + web, "127.0.0.1:" + web, "localhost:" + web, "[::1]:" + web}
	if got := f.p.allowHosts("CSR-1", hosts, f.p.hostPolicy()); got != nil {
		t.Errorf("allowHosts(%q) = %q, want none", hosts, got)
	}
}

// CLR-446: a step takes the strictest host policy of the runner, the
// project and, for a turn, its agent's runner provider. A provider strict
// under a runner and project on log holds the turns of its agent: no open
// proxy, no hosts from Cinderline, a dropped one reported as strict, and
// the transcript names it; the turn of another agent and the check stay on
// log. Skills are refused when any agent of the team is on it.
func TestAStrictProviderHoldsItsAgentsTurns(t *testing.T) {
	f := newFixture(t)
	s := withTranscripts(t, f)
	f.p.HostPolicy, f.p.Config.HostPolicy = config.HostsLog, config.HostsLog
	f.p.Providers = []config.Provider{{Name: "lan", BaseURL: "http://localhost:11434/v1", HostPolicy: config.HostsStrict}}
	f.cl.Runs = []client.RunReply{ok("s1", "Done."), ok("s2", "Done.")}
	f.env.Runs = []environment.RunReply{{}}
	fl := &fills{}
	f.p.fillSkill = fl.fill
	f.p.Clients["opencode"] = refusingClient{f.cl, func() { f.p.AddRefused("CSR-1", notAllowed("pypi.org:443")) }}
	allow := `"allow_hosts":["pypi.org:443"],`
	local := strings.Replace(runNew, `"prompt"`, allow+`"prompt"`, 1)
	other := strings.Replace(strings.Replace(runNew, `"Coder"`, `"Other"`, 1), `"prompt"`, allow+`"prompt"`, 1)
	check := strings.Replace(checkStep, `"issue"`, allow+`"issue"`, 1)
	app := &fakeApp{onNext: stepsOf(local, other, check)}
	model := "lan/qwen3"
	jb := soloJob()
	jb.Team.Agents = []cinderline.TeamAgent{{Name: "Coder", Client: "opencode", Model: &model}, {Name: "Other", Client: "claude"}}
	jb.Skills = []cinderline.Skill{{Name: "pony", URL: "https://github.com/o/pony", Commit: strings.Repeat("a", 40)}}
	if _, err := f.p.run(context.Background(), app.client(t), proj, jb, 0); err != nil {
		t.Fatal(err)
	}
	ts := turns(f.cl)
	if len(ts) != 2 || ts[0].OpenHosts || ts[0].Allow != nil || !ts[1].OpenHosts || !slices.Equal(ts[1].Allow, []string{"pypi.org:443"}) {
		t.Fatalf("turns open %v %v, allow %q %q; want the provider's held, the other open", ts[0].OpenHosts, ts[1].OpenHosts, ts[0].Allow, ts[1].Allow)
	}
	if spec := f.env.Calls()[0].Args[0].(environment.Spec); !spec.OpenHosts || len(spec.AppAllow) != 1 {
		t.Errorf("check open %v, allow %q; want log", spec.OpenHosts, spec.AppAllow)
	}
	lasts := app.lasts()
	if len(lasts) != 3 || len(lasts[0].Refused) != 1 || lasts[0].Refused[0].Reason != cinderline.RefusedStrict {
		t.Errorf("lasts = %+v; want the provider's turn to report pypi.org as strict", lasts)
	}
	if len(fl.calls) != 0 {
		t.Errorf("skills fetched %q; want them refused under the provider's strict", fl.calls)
	}
	_, lines := transcriptSteps(t, s)
	for i, want := range []string{"strict (provider lan)", "log (runner)", "log (runner)"} {
		if got := lines[i][0]["host_policy"]; got != want {
			t.Errorf("step %d host_policy %v, want %s", i+1, got, want)
		}
	}
}

// CLR-446: the poll reports the runner's and the project's policy merged,
// a project's strict over a runner's log; none set is consent.
func TestHostPolicyOfTheProject(t *testing.T) {
	f := newFixture(t)
	if got := f.p.hostPolicy(); got != (config.HostLevel{Policy: config.HostsConsent, From: "default"}) {
		t.Errorf("unset = %v, want consent (default)", got)
	}
	f.p.HostPolicy, f.p.Config.HostPolicy = config.HostsLog, config.HostsStrict
	if got := f.p.hostPolicy(); got.String() != "strict (project CSR)" {
		t.Errorf("project strict over runner log = %s", got)
	}
}
