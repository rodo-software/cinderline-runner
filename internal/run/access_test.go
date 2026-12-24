package run

// Decision 2026-12-14-key-and-sign-in-at-once: Claude Code and Codex hold a
// key and a sign-in at once, report each with its state, and run a step that
// names one on it, the project's own first, else the runner's.

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/environment"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// wantAccess is where client name's access comes from in c: the project's
// of that kind, else the runner's, as credCase.wantFor names them.
func (c credCase) wantAccess(name, access string) string {
	if access == cinderline.AccessKey {
		return map[string]string{"project-" + name + "-credential": "project key", "runner-" + name + "-credential": "runner key", "": ""}[c.wantKeyAccess(name)]
	}
	switch {
	case c.signIn:
		return "project sign-in"
	case c.runnerSignIn:
		return "runner sign-in"
	}
	return ""
}

func TestAccessCredential(t *testing.T) {
	for _, c := range credCases {
		for _, name := range []string{"claude", "codex"} {
			for _, access := range []string{cinderline.AccessSignin, cinderline.AccessKey} {
				t.Run(c.name+"/"+name+"/"+access, func(t *testing.T) {
					sec, x, _ := credSetup(t, c)
					key, runnerLogin, place, err := accessCredential(context.Background(), x.exec, sec, testCfg, name, access)
					if err != nil {
						t.Fatal(err)
					}
					want := c.wantAccess(name, access)
					if wantPlace := strings.NewReplacer(" ", "_", "-", "").Replace(want); place != wantPlace {
						t.Errorf("place %q, want %q", place, wantPlace)
					}
					if wantKey := map[string]string{"project key": "project-" + name + "-credential", "runner key": "runner-" + name + "-credential"}[want]; key != wantKey {
						t.Errorf("key %q, want %q", key, wantKey)
					}
					if runnerLogin != (want == "runner sign-in") {
						t.Errorf("runner's sign-in %v, want %v", runnerLogin, want == "runner sign-in")
					}
				})
			}
		}
	}
}

// A Claude setup-token token is a sign-in: the project's sits beside the
// runner's API key, each its own access.
func TestASetupTokenIsASignIn(t *testing.T) {
	sec, x, _ := credSetup(t, credCase{runnerSignIn: true})
	if _, err := sec.Set(testCfg, secrets.AnthropicCredential, "sk-ant-oat01-project"); err != nil {
		t.Fatal(err)
	}
	if _, err := sec.Set(secrets.Runner, secrets.AnthropicCredential, "sk-ant-api03-runner"); err != nil {
		t.Fatal(err)
	}
	for access, want := range map[string][2]string{
		cinderline.AccessSignin: {"sk-ant-oat01-project", cinderline.CredentialProjectSignin},
		cinderline.AccessKey:    {"sk-ant-api03-runner", cinderline.CredentialRunnerKey},
	} {
		key, runnerLogin, place, err := accessCredential(context.Background(), x.exec, sec, testCfg, "claude", access)
		if err != nil || key != want[0] || place != want[1] || runnerLogin {
			t.Errorf("%s: %q, %q, runner's sign-in %v, err %v; want %q", access, key, place, runnerLogin, err, want)
		}
	}
}

// A step that names no access reports a setup-token token as a sign-in too,
// and runs on the same client as one that names the sign-in (CLR-530).
func TestASetupTokenIsASignInWithoutAnAccess(t *testing.T) {
	for _, c := range []struct {
		owner          config.Project
		place, account string
	}{
		{testCfg, cinderline.CredentialProjectSignin, "project " + testCfg.ID()},
		{secrets.Runner, cinderline.CredentialRunnerSignin, "runner"},
	} {
		t.Run(c.place, func(t *testing.T) {
			sec, x, state := credSetup(t, credCase{})
			if _, err := sec.Set(c.owner, secrets.AnthropicCredential, "sk-ant-oat01-token"); err != nil {
				t.Fatal(err)
			}
			p, err := NewProject(t.Context(), testCfg, nil, sec, state, &environment.Docker{Project: testCfg.ID(), Exec: x.exec, Log: discard()}, discard())
			if err != nil {
				t.Fatal(err)
			}
			if got := p.credKinds["claude"]; got != c.place {
				t.Errorf("without an access: place %q, want %q", got, c.place)
			}
			if cl := p.Clients["claude"].(*client.CLI); cl.Credential != "sk-ant-oat01-token" || cl.RunnerLogin {
				t.Errorf("credential %q, runner's sign-in %v; want the token", cl.Credential, cl.RunnerLogin)
			}
			if got, want := p.accesses["claude"][cinderline.AccessSignin], (onAccess{p.Clients["claude"], c.place, c.account}); got != want {
				t.Errorf("sign-in access %+v, want the default client's %+v", got, want)
			}
		})
	}
}

// A sign-in check that fails is an error, never the runner's sign-in.
func TestAccessCredentialSignInCheckFails(t *testing.T) {
	sec, _, _ := credSetup(t, credCase{runnerKey: true})
	fail := func(context.Context, []string, ...string) (string, error) { return "", errNotScripted }
	if _, runnerLogin, place, err := accessCredential(context.Background(), fail, sec, testCfg, "codex", cinderline.AccessSignin); err == nil || place != "" || runnerLogin {
		t.Errorf("place %q, runner's sign-in %v, err %v; want none and an error", place, runnerLogin, err)
	}
}

// NewProject builds Claude Code and Codex on each access they have, the
// default client where it is that access, and nothing more for the others
// or a client with one credential.
func TestNewProjectAccesses(t *testing.T) {
	for _, c := range []credCase{
		{name: "project key and sign-in", projectKey: true, signIn: true, want: "project key"},
		{name: "project sign-in, runner's key", signIn: true, runnerKey: true, want: "project sign-in"},
		{name: "runner's key only", runnerKey: true, want: "runner key"},
		{name: "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sec, x, state := credSetup(t, c)
			p, err := NewProject(t.Context(), testCfg, nil, sec, state, &environment.Docker{Project: testCfg.ID(), Exec: x.exec, Log: discard()}, discard())
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range clientNames {
				if !bothKinds(name) {
					if p.accesses[name] != nil {
						t.Errorf("%s has accesses %+v", name, p.accesses[name])
					}
					continue
				}
				for _, access := range []string{cinderline.AccessSignin, cinderline.AccessKey} {
					a, ok := p.accesses[name][access]
					want := c.wantAccess(name, access)
					if ok != (want != "") {
						t.Fatalf("%s %s: built %v, want %q", name, access, ok, want)
					}
					if !ok {
						continue
					}
					if wantPlace := strings.NewReplacer(" ", "_", "-", "").Replace(want); a.place != wantPlace {
						t.Errorf("%s %s: place %q, want %q", name, access, a.place, wantPlace)
					}
					if same := a.cl == p.Clients[name]; same != (want == c.wantFor(name)) {
						t.Errorf("%s %s: the default client %v, want %v", name, access, same, !same)
					}
					cl := a.cl.(*client.CLI)
					if wantKey := c.wantKeyAccess(name); access == cinderline.AccessKey && cl.Credential != wantKey || access == cinderline.AccessSignin && cl.Credential != "" {
						t.Errorf("%s %s: credential %q", name, access, cl.Credential)
					}
					wantAccount := map[string]string{"project sign-in": "project " + testCfg.ID(), "runner sign-in": "runner"}[want]
					if a.account != wantAccount {
						t.Errorf("%s %s: account %q, want %q", name, access, a.account, wantAccount)
					}
				}
			}
		})
	}
}

// Detection reports each access Claude Code and Codex have, a key checked
// and a sign-in ready, and none for the clients with one kind.
func TestDetectAccesses(t *testing.T) {
	for _, c := range []credCase{
		{name: "project sign-in, runner's key", signIn: true, runnerKey: true},
		{name: "project key only", projectKey: true},
		{name: "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sec, x, _ := credSetup(t, c)
			got, _ := detectClients(context.Background(), x.exec, testCfg, false, sec, "test-image", testMount, discard())
			for _, rc := range got {
				if !bothKinds(rc.Name) {
					if rc.Accesses != nil {
						t.Errorf("%s has accesses %+v", rc.Name, rc.Accesses)
					}
					continue
				}
				if rc.Accesses == nil {
					t.Fatalf("%s has no accesses", rc.Name)
				}
				for access, s := range map[string]*cinderline.AccessState{cinderline.AccessSignin: rc.Accesses.Signin, cinderline.AccessKey: rc.Accesses.Key} {
					if has := c.wantAccess(rc.Name, access) != ""; (s != nil) != has || has && s.State != "ready" {
						t.Errorf("%s %s = %+v, want it: %v", rc.Name, access, s, has)
					}
				}
			}
		})
	}
}

// onEntry is a run step of Coder on Claude Code's entry with access,
// resuming when resume.
func onEntry(access string, resume bool) string {
	s := strings.Replace(runNew, `"agent":"Coder"`, `"agent":"Coder","client":"claude","model":"opus","effort":null,"access":`+access, 1)
	if resume {
		s = strings.Replace(s, `"new"`, `"resume"`, 1)
	}
	return s
}

// accessFixture is a project whose Claude Code has a sign-in and a key, each
// its own fake, the project's; the default client is the key's, by the order.
func accessFixture(t *testing.T) (f *fixture, signin, key *client.Fake) {
	f = newFixture(t)
	signin, key = &client.Fake{}, f.cl
	f.p.credKinds = map[string]string{"claude": cinderline.CredentialProjectKey}
	f.p.accesses = map[string]map[string]onAccess{"claude": {
		cinderline.AccessSignin: {signin, cinderline.CredentialProjectSignin, "project " + cfg.ID()},
		cinderline.AccessKey:    {key, cinderline.CredentialProjectKey, ""},
	}}
	return f, signin, key
}

// A step that names signin runs on the sign-in, one that names key on the
// key, and one without an access in the runner's order; each usage entry
// names the access its step named, and none without.
func TestAStepRunsOnTheAccessItNames(t *testing.T) {
	f, signin, key := accessFixture(t)
	signin.Runs = []client.RunReply{ok("sess-1", "On the subscription.")}
	key.Runs = []client.RunReply{ok("sess-1", "On the key."), ok("sess-1", "Again.")}
	app := &fakeApp{onNext: stepsOf(onEntry(`"signin"`, false), onEntry(`"key"`, true), onEntry(`null`, true))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if got := turns(signin); len(got) != 1 || got[0].Model != "opus" {
		t.Fatalf("sign-in turns = %+v, want the first", got)
	}
	if got := turns(key); len(got) != 2 || got[0].SessionID != "sess-1" {
		t.Fatalf("key turns = %+v, want the second, resumed, and the third", got)
	}
	lasts := app.lasts()
	if len(lasts) != 3 {
		t.Fatalf("lasts = %+v", lasts)
	}
	for i, want := range []*string{ptr("signin"), ptr("key"), nil} {
		if u := lasts[i].Usage; lasts[i].Outcome != "finished" || u == nil || !reflect.DeepEqual(u.Access, want) {
			t.Errorf("step %d: %+v, usage %+v; want access %v", i, lasts[i], u, deref(want))
		}
	}
}

// A step that names an access the runner does not have is not started,
// never run on the other access.
func TestAStepOnAnAccessNotHeldIsNotStarted(t *testing.T) {
	f, signin, key := accessFixture(t)
	delete(f.p.accesses["claude"], cinderline.AccessSignin)
	app := &fakeApp{onNext: stepsOf(onEntry(`"signin"`, false))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	lasts := app.lasts()
	if len(lasts) != 1 || lasts[0].Outcome != "not_started" || !strings.Contains(deref(lasts[0].Error), "sign-in of claude") {
		t.Fatalf("lasts = %+v", lasts)
	}
	if n := len(turns(signin)) + len(turns(key)); n != 0 {
		t.Errorf("%d turns, want none", n)
	}
}

// A refused sign-in on a step that names it names the sign-in's place, not
// the one the runner's order would use.
func TestSignedOutOnANamedAccessNamesItsCredential(t *testing.T) {
	f, signin, _ := accessFixture(t)
	signin.Runs = []client.RunReply{{Result: client.Result{SignedOut: true}, Err: errNotScripted}}
	app := &fakeApp{onNext: stepsOf(onEntry(`"signin"`, false))}
	if _, err := f.run(t, app); err != nil {
		t.Fatal(err)
	}
	if lasts := app.lasts(); len(lasts) != 1 || lasts[0].Outcome != "signed_out" || deref(lasts[0].Credential) != cinderline.CredentialProjectSignin {
		t.Fatalf("lasts = %+v", lasts)
	}
}

// With the sign-in at claude_week_limit, the report holds back the sign-in
// only: the key stays ready, and so does the client, whose state is its
// key's by the runner's order. A turn on the sign-in records its windows
// as the sign-in's.
func TestTheLimitHoldsBackTheSignInOnly(t *testing.T) {
	f, signin, _ := accessFixture(t)
	f.p.accounts = map[string]string{"claude": ""} // the key, by the order
	f.p.clients = []cinderline.ReportClient{{Name: "claude", State: "ready", Accesses: &cinderline.ClientAccesses{
		Signin: &cinderline.AccessState{State: "ready"}, Key: &cinderline.AccessState{State: "ready"},
	}}}
	f.p.Subscriptions = map[string]*Subscription{"claude": NewSubscription(t.TempDir(), "claude", discard())}
	f.p.Subscriptions["claude"].SetLimits(0, 90)
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r := ok("sess-1", "Done.")
	r.Result.Windows = &client.Windows{SevenDay: &client.Window{Utilization: 0.95, ResetsAt: reset}}
	signin.Runs = []client.RunReply{r}
	if _, err := f.run(t, &fakeApp{onNext: stepsOf(onEntry(`"signin"`, false))}); err != nil {
		t.Fatal(err)
	}

	l := &loop{p: f.p, c: cinderline.New("http://x", "t", "0")}
	c := l.report().Clients[0]
	want := &cinderline.ClientHeld{Window: "seven_day", Utilization: 95, Limit: 90, ResetsAt: reset.UTC().Format(time.RFC3339)}
	if c.State != "ready" || c.Held != nil || c.Accesses.Key.State != "ready" ||
		c.Accesses.Signin.State != "usage_held" || !reflect.DeepEqual(c.Accesses.Signin.Held, want) {
		t.Fatalf("client %+v, sign-in %+v, key %+v", c, c.Accesses.Signin, c.Accesses.Key)
	}
	if f.p.clients[0].Accesses.Signin.State != "ready" {
		t.Error("the hold changed the detected state")
	}
	// `status` shows them as the report has them.
	if got, want := f.p.Status().Accesses, []localapi.ClientAccesses{{Client: "claude", Signin: "usage_held", Key: "ready"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("status accesses %+v, want %+v", got, want)
	}
}
