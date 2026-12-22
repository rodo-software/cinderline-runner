package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/client"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
	"github.com/rodo-software/cinderline-runner/internal/tools"
	"github.com/rodo-software/cinderline-runner/internal/workspace"
)

var clientNames = tools.Clients

var versionPat = regexp.MustCompile(`[0-9]+\.[0-9]+(?:\.[0-9]+)+`)

func allMissingBinary() []cinderline.ReportClient {
	var r []cinderline.ReportClient
	for _, n := range clientNames {
		r = append(r, cinderline.ReportClient{Name: n, State: "missing_binary"})
	}
	return r
}

// detectClients is each client's state and whether OpenCode can use
// OpenRouter: its key, the project's or the runner's (modelCredential), is
// set and not known to be invalid. A client is checked with the credential
// its turns get from modelCredential. OpenCode is ready
// when its binary is there and OpenRouter or one of the runner's providers
// (providers says it has one) is usable; the app checks each agent's provider by name (decision
// 2026-11-17-local-model-providers). Configured providers are not checked.
func detectClients(ctx context.Context, exec workspace.Exec, cfg config.Project, providers bool, sec *secrets.Secrets, image string, mount tools.Mount, log *slog.Logger) (res []cinderline.ReportClient, openRouter bool) {
	log = log.With("project", cfg.Key)
	for _, name := range clientNames {
		v, ok := checkBinary(ctx, exec, mount, image, name)
		if !ok {
			res = append(res, cinderline.ReportClient{Name: name, State: "missing_binary"})
			continue
		}
		cred, runnerLogin, _, err := modelCredential(ctx, exec, sec, cfg, name)
		if err != nil {
			log.Warn("model credential not read", "client", name, "err", err)
		}
		rc := cinderline.ReportClient{Name: name, State: "missing_credential", Version: v}
		if cred != "" {
			rc.State = checkKey(ctx, exec, mount, image, name, cred, cfg, log)
			if name == "opencode" {
				openRouter = rc.State == "ready"
				if providers {
					rc.State = "ready"
				}
			}
		} else {
			// By ID, as every run and login names the volume; by key, a project
			// outside the default workspace never found its login (CLR-199).
			login := runnerLogin
			if !login {
				login, _ = client.LoginExists(ctx, exec, cfg.ID(), name)
			}
			if name == "opencode" && providers || login {
				rc.State = "ready"
			}
		}
		if bothKinds(name) {
			rc.Accesses = detectAccesses(ctx, exec, cfg, sec, image, mount, name, cred, rc.State, log)
		}
		res = append(res, rc)
	}
	return res, openRouter
}

// detectAccesses is each access client name has, which has bothKinds, with
// its state: a key checked as the client's own, unless it is cred, whose
// state the client has already; a sign-in ready, as it is never checked
// (decision 2026-12-14-key-and-sign-in-at-once).
func detectAccesses(ctx context.Context, exec workspace.Exec, cfg config.Project, sec *secrets.Secrets, image string, mount tools.Mount, name, cred, state string, log *slog.Logger) *cinderline.ClientAccesses {
	var a cinderline.ClientAccesses
	for access, to := range map[string]**cinderline.AccessState{cinderline.AccessSignin: &a.Signin, cinderline.AccessKey: &a.Key} {
		key, _, place, err := accessCredential(ctx, exec, sec, cfg, name, access)
		switch {
		case err != nil:
			log.Warn("access credential not read", "client", name, "access", access, "err", err)
		case place == "":
		case key == "":
			*to = &cinderline.AccessState{State: "ready"}
		case key == cred:
			*to = &cinderline.AccessState{State: state}
		default:
			*to = &cinderline.AccessState{State: checkKey(ctx, exec, mount, image, name, key, cfg, log)}
		}
	}
	return &a
}

// checkBinary runs --version and returns the version string and whether the
// binary exists.
func checkBinary(ctx context.Context, exec workspace.Exec, mount tools.Mount, image, name string) (*string, bool) {
	argv := binaryArgv(mount, image, name)
	if argv == nil {
		return nil, false
	}
	out, err := exec(ctx, nil, argv...)
	if err != nil {
		return nil, false
	}
	s := strings.TrimSpace(out)
	if m := versionPat.FindString(s); m != "" {
		return &m, true
	}
	return nil, true
}

// binaryArgv returns the docker run argv for the client's --version command.
func binaryArgv(mount tools.Mount, image, name string) []string {
	argv := []string{"docker", "run", "--rm"}
	argv = append(argv, mount.Args...)
	for _, e := range mount.Env {
		argv = append(argv, "-e", e)
	}
	argv = append(argv, "--user", workspace.AgentUser)

	switch name {
	case "claude":
		return append(argv, image, tools.Path+"/bin/claude", "--version")
	case "codex":
		return append(argv, image, tools.Path+"/bin/codex", "--version")
	case "gemini":
		for _, e := range mount.OpenCodeEnv {
			argv = append(argv, "-e", e)
		}
		return append(argv, image, tools.Path+"/bin/node", tools.Path+"/gemini/bundle/gemini.js", "--version")
	case "opencode":
		return append(argv, image, tools.Path+"/bin/opencode", "--version")
	case "vibe":
		// Only a glibc set has it; elsewhere this fails, as missing_binary.
		return append(argv, image, tools.VibeBin+"/vibe", "--version")
	case "agy":
		return append(argv, image, tools.Path+"/bin/agy", "--version")
	}
	return nil
}

// keyScript makes a GET to URL with the key in header HEADER after PREFIX,
// plus an anthropic-version header when VERSION is set. 401 or 403 exits 3;
// any other answer and a network error count as ready.
const keyScript = `const h={[process.env.HEADER]:process.env.PREFIX+process.env.KEY};if(process.env.VERSION)h['anthropic-version']=process.env.VERSION;fetch(process.env.URL,{headers:h}).then(r=>process.exit(r.status==401||r.status==403?3:0)).catch(()=>process.exit(0))`

// checkKey checks whether the key works via a free HTTP GET.
func checkKey(ctx context.Context, exec workspace.Exec, mount tools.Mount, image, name, cred string, cfg config.Project, log *slog.Logger) string {
	var url, header, prefix, version string
	switch name {
	case "claude":
		if strings.HasPrefix(cred, "sk-ant-oat") {
			// shortcut: setup-token keys are not checked, add a check once
			// a free endpoint accepts OAuth tokens
			return "ready"
		}
		url, header, version = "https://api.anthropic.com/v1/models", "x-api-key", "2023-06-01"
	case "codex":
		base := strings.TrimRight(cfg.OpenAIBaseURL, "/")
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		url, header, prefix = base+"/models", "Authorization", "Bearer "
	case "opencode":
		url, header, prefix = "https://openrouter.ai/api/v1/key", "Authorization", "Bearer "
	case "gemini":
		if cfg.GeminiVertex {
			// shortcut: Vertex keys are not checked, add a check once
			// a free endpoint accepts Vertex tokens
			return "ready"
		}
		url, header = "https://generativelanguage.googleapis.com/v1beta/models", "x-goog-api-key"
	case "vibe":
		url, header, prefix = "https://api.mistral.ai/v1/models", "Authorization", "Bearer "
	default:
		return "ready"
	}
	// Every variable is set, even when empty: docker -e NAME takes an unset
	// one from the runner's own environment.
	env := []string{"KEY=" + cred, "URL=" + url, "HEADER=" + header, "PREFIX=" + prefix, "VERSION=" + version}
	return checkHTTP(ctx, exec, mount, image, env, name, log)
}

// checkHTTP runs keyScript in a node container. The variables, the key among
// them, go through the exec's env and only their names into argv.
func checkHTTP(ctx context.Context, exec workspace.Exec, mount tools.Mount, image string, env []string, name string, log *slog.Logger) string {
	argv := []string{"docker", "run", "--rm"}
	argv = append(argv, mount.Args...)
	for _, e := range mount.Env {
		argv = append(argv, "-e", e)
	}
	for _, e := range mount.OpenCodeEnv {
		argv = append(argv, "-e", e)
	}
	argv = append(argv, "--user", workspace.AgentUser)
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		argv = append(argv, "-e", k)
	}
	argv = append(argv, image, tools.Path+"/bin/node", "-e", keyScript)

	_, err := exec(ctx, env, argv...)
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return "invalid_credential"
	}
	if err != nil {
		log.Warn("key check failed", "client", name, "err", err)
	}
	return "ready"
}

// checkTools is the clients whose CLI in mount fails the check before it
// goes live (CLR-317): its --version prints no version, or, for a client
// in listed, the CLI lists no models with the project's credential.
func checkTools(ctx context.Context, exec workspace.Exec, image string, mount tools.Mount, listed []string, list func(names []string) map[string][]string) []string {
	var failed []string
	for _, name := range clientNames {
		if v, _ := checkBinary(ctx, exec, mount, image, name); v == nil {
			failed = append(failed, name)
		}
	}
	got := list(listed)
	for _, name := range listed {
		if got[name] == nil && !slices.Contains(failed, name) {
			failed = append(failed, name)
		}
	}
	return failed
}

// CheckTools is the clients whose CLI of v fails its check with this
// project's credentials. The model listing is tried for the clients whose
// live CLI listed well; an error means it could not check.
func (p *Project) CheckTools(ctx context.Context, v tools.Versions) ([]string, error) {
	p = p.Current()
	if p.checkTools == nil {
		return nil, nil
	}
	p.mu.Lock()
	var listed []string
	for _, c := range p.clients {
		if c.State == "ready" && p.models[c.Name].ids != nil {
			listed = append(listed, c.Name)
		}
	}
	p.mu.Unlock()
	return p.checkTools(ctx, v, listed)
}

// ErrNotAsked is NewModels' error for a project whose live Claude Code is not
// ready or has no model list yet: v's was not asked, so it may have new ones.
var ErrNotAsked = errors.New("the live Claude Code is not ready or has listed no models")

// NewModels is the models Claude Code of v lists with this project's
// credential that its live one does not (decision
// 2026-12-21-claude-ahead-of-stable). ErrNotAsked means v's was not asked;
// any other error that it could not list them.
func (p *Project) NewModels(ctx context.Context, v tools.Versions) ([]string, error) {
	p = p.Current()
	if p.listTools == nil {
		return nil, ErrNotAsked
	}
	p.mu.Lock()
	live := p.models["claude"].ids
	ready := slices.ContainsFunc(p.clients, func(c cinderline.ReportClient) bool { return c.Name == "claude" && c.State == "ready" })
	p.mu.Unlock()
	if !ready || live == nil {
		return nil, ErrNotAsked
	}
	got, err := p.listTools(ctx, v, []string{"claude"})
	if err != nil {
		return nil, err
	}
	if got["claude"] == nil {
		return nil, fmt.Errorf("claude %s listed no models", v.Claude)
	}
	return slices.DeleteFunc(got["claude"], func(m string) bool { return slices.Contains(live, m) }), nil
}
