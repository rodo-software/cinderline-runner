package manage

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/secrets"
)

// findProvider is the index of cfg's provider name, or a refusal.
func findProvider(cfg *config.Config, name string) (int, error) {
	j := slices.IndexFunc(cfg.Providers, func(q config.Provider) bool { return q.Name == name })
	if j < 0 {
		return j, Refused{fmt.Errorf("this runner has no provider %s", name)}
	}
	return j, nil
}

// CheckProvider refuses p as a new provider of cfg: an invalid one, or a
// name cfg already has. The rest, such as the web page's port (CLR-273),
// is the config's Validate when it is saved.
func CheckProvider(cfg *config.Config, p config.Provider) error {
	if err := p.Validate(); err != nil {
		return Refused{err}
	}
	if _, err := findProvider(cfg, p.Name); err == nil {
		return Refused{fmt.Errorf("this runner already has a provider %s; remove it first", p.Name)}
	}
	return nil
}

// AddProvider adds p, a model provider for every project's OpenCode agents
// (decision 2026-11-17-local-model-providers), after CheckProvider, and
// stores key in sec, or deletes one left under its name when key is empty.
// It returns where the key went, "" for none. No error holds the key.
func AddProvider(paths config.Paths, sec *secrets.Secrets, p config.Provider, key string) (secrets.Store, error) {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := CheckProvider(cfg, p); err != nil {
		return "", err
	}
	// The config first, so a failed save stores no secret.
	old := cfg.Providers
	cfg.Providers = append(slices.Clone(old), p)
	if err := save(paths, cfg); err != nil {
		return "", err
	}
	var store secrets.Store
	kind := secrets.ProviderKey(p.Name)
	if key == "" {
		// A key left under this name must not go to the new URL.
		err = sec.Delete(secrets.Runner, kind)
	} else {
		store, err = sec.Set(secrets.Runner, kind, key)
	}
	if err != nil {
		cfg.Providers = old
		if serr := cfg.Save(paths.File); serr != nil {
			return "", fmt.Errorf("%w; restoring %s: %v", err, paths.File, serr)
		}
		return "", err
	}
	return store, nil
}

// SetProvider sets what is not nil of the provider name's free, max_agents
// and lookahead; its key stays. It says whether that changed the config:
// when not, it writes nothing, so the caller need not reload.
func SetProvider(paths config.Paths, name string, free *bool, maxAgents, lookahead *int) (bool, error) {
	if free == nil && maxAgents == nil && lookahead == nil {
		return false, Refused{errors.New("nothing to set: give free, max_agents or lookahead")}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return false, err
	}
	defer unlock()
	j, err := findProvider(cfg, name)
	if err != nil {
		return false, err
	}
	old, pr := cfg.Providers[j], &cfg.Providers[j]
	if free != nil {
		pr.Free = *free
	}
	if maxAgents != nil {
		pr.MaxAgents = *maxAgents
	}
	if lookahead != nil {
		pr.Lookahead = *lookahead
	}
	if err := pr.Validate(); err != nil {
		return false, Refused{err}
	}
	if reflect.DeepEqual(*pr, old) {
		return false, nil
	}
	if err := save(paths, cfg); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveProvider removes the provider name, then its key from sec.
func RemoveProvider(paths config.Paths, sec *secrets.Secrets, name string) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := findProvider(cfg, name)
	if err != nil {
		return err
	}
	pr := cfg.Providers[j]
	cfg.Providers = slices.Delete(slices.Clone(cfg.Providers), j, j+1)
	if err := save(paths, cfg); err != nil {
		return err
	}
	for _, k := range secrets.ServerKeys(pr) {
		if err := sec.Delete(secrets.Runner, k); err != nil {
			return err
		}
	}
	return nil
}

// findServer is the index of the server at url in cfg's provider j, or a refusal.
func findServer(cfg *config.Config, j int, url string) (int, error) {
	pr := cfg.Providers[j]
	i := slices.IndexFunc(pr.Servers(), func(s config.Server) bool { return s.BaseURL == url })
	if i < 0 {
		return i, Refused{fmt.Errorf("provider %s has no server %s", pr.Name, url)}
	}
	return i, nil
}

// AddServer adds s to the runner's provider name as its last server
// (decision 2026-12-16-provider-servers) and stores key as the server's,
// or deletes one left under its URL when key is empty. It returns where the
// key went, "" for none. No error holds the key.
func AddServer(paths config.Paths, sec *secrets.Secrets, name string, s config.Server, key string) (secrets.Store, error) {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return "", err
	}
	defer unlock()
	j, err := findProvider(cfg, name)
	if err != nil {
		return "", err
	}
	pr := &cfg.Providers[j]
	old := pr.More
	pr.More = append(slices.Clone(old), s)
	if err := pr.Validate(); err != nil {
		return "", Refused{err}
	}
	// The config first, so a failed save stores no secret.
	if err := save(paths, cfg); err != nil {
		return "", err
	}
	var store secrets.Store
	kind := secrets.ServerKey(*pr, s.BaseURL)
	if key == "" {
		err = sec.Delete(secrets.Runner, kind)
	} else {
		store, err = sec.Set(secrets.Runner, kind, key)
	}
	if err != nil {
		pr.More = old
		if serr := cfg.Save(paths.File); serr != nil {
			return "", fmt.Errorf("%w; restoring %s: %v", err, paths.File, serr)
		}
		return "", err
	}
	return store, nil
}

// SetServer sets what is not nil of the max_agents and lookahead of the
// provider name's server at url; its key stays. It says whether that
// changed the config.
func SetServer(paths config.Paths, name, url string, maxAgents, lookahead *int) (bool, error) {
	if maxAgents == nil && lookahead == nil {
		return false, Refused{errors.New("nothing to set: give max_agents or lookahead")}
	}
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return false, err
	}
	defer unlock()
	j, err := findProvider(cfg, name)
	if err != nil {
		return false, err
	}
	i, err := findServer(cfg, j, url)
	if err != nil {
		return false, err
	}
	pr := &cfg.Providers[j]
	s := pr.Servers()[i]
	if maxAgents != nil {
		s.MaxAgents = *maxAgents
	}
	if lookahead != nil {
		s.Lookahead = *lookahead
	}
	if s == pr.Servers()[i] {
		return false, nil
	}
	if i == 0 {
		pr.MaxAgents, pr.Lookahead = s.MaxAgents, s.Lookahead
	} else {
		pr.More = slices.Clone(pr.More)
		pr.More[i-1] = s
	}
	if err := pr.Validate(); err != nil {
		return false, Refused{err}
	}
	return true, save(paths, cfg)
}

// RemoveServer removes the provider name's server at url, then its key.
// Removing the first makes the next one the first, and moves its key to
// the provider's. The last server goes only with RemoveProvider.
func RemoveServer(paths config.Paths, sec *secrets.Secrets, name, url string) error {
	cfg, unlock, err := loadToChange(paths)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := findProvider(cfg, name)
	if err != nil {
		return err
	}
	i, err := findServer(cfg, j, url)
	if err != nil {
		return err
	}
	pr := &cfg.Providers[j]
	if len(pr.More) == 0 {
		return Refused{fmt.Errorf("%s is the only server of provider %s; remove the provider with remove-provider", url, name)}
	}
	old := *pr
	if i > 0 {
		pr.More = slices.Delete(slices.Clone(pr.More), i-1, i)
		if err := save(paths, cfg); err != nil {
			return err
		}
		return sec.Delete(secrets.Runner, secrets.ServerKey(old, url))
	}
	next := pr.More[0]
	nextKind := secrets.ServerKey(old, next.BaseURL)
	key, _, err := sec.Get(secrets.Runner, nextKind)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	pr.BaseURL, pr.MaxAgents, pr.Lookahead, pr.More = next.BaseURL, next.MaxAgents, next.Lookahead, slices.Clone(pr.More[1:])
	if err := save(paths, cfg); err != nil {
		return err
	}
	// The provider's key is now the next server's.
	if key == "" {
		err = sec.Delete(secrets.Runner, secrets.ProviderKey(name))
	} else {
		_, err = sec.Set(secrets.Runner, secrets.ProviderKey(name), key)
	}
	if err != nil {
		*pr = old
		if serr := cfg.Save(paths.File); serr != nil {
			return fmt.Errorf("%w; restoring %s: %v", err, paths.File, serr)
		}
		return err
	}
	return sec.Delete(secrets.Runner, nextKind)
}
