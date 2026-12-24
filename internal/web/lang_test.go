package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/cinderline"
	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
	"github.com/rodo-software/cinderline-runner/internal/manage"
)

// The page's language: Settings' pick, else the first project in config
// order whose poll named a language the page has, else English (decision
// 2026-12-10-page-language).
func TestThePagesLanguage(t *testing.T) {
	projects := func(locales ...string) []localapi.ProjectStatus {
		var out []localapi.ProjectStatus
		for _, l := range locales {
			out = append(out, localapi.ProjectStatus{Locale: l})
		}
		return out
	}
	for _, c := range []struct {
		name, picked string
		projects     []localapi.ProjectStatus
		want         string
	}{
		{"no poll answered yet", "", projects(""), "en"},
		{"no project", "", nil, "en"},
		{"the first project's", "", projects("de", "fr"), "de"},
		{"one not answered yet is skipped", "", projects("", "fr"), "fr"},
		{"an unknown one is skipped", "", projects("pt", "es"), "es"},
		{"only unknown ones", "", projects("pt"), "en"},
		{"Settings' pick wins", "nl", projects("de"), "nl"},
	} {
		h := &Handlers{
			Config: func() *config.Config { return &config.Config{WebLanguage: c.picked} },
			Status: func() localapi.Status { return localapi.Status{Projects: c.projects} },
		}
		if got := h.language(nil); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := (&Handlers{}).language(nil); got != "en" {
		t.Errorf("without config or status: %q, want en", got)
	}
}

// /i18n.js names the language and holds its texts; English has none, as
// its keys are its texts. It is never cached.
func TestI18nJS(t *testing.T) {
	dir := t.TempDir()
	tok := token(t, dir)
	for lang, want := range map[string]string{"en": "const T = {};", "nl": `"Overview": "Overzicht"`} {
		h := Handler(dir, port, Handlers{Config: func() *config.Config { return &config.Config{WebLanguage: lang} }})
		w := doTo(t, h, "GET", "/i18n.js", tok, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(body, `const LANG = "`+lang+`";`) || !strings.Contains(body, want) ||
			w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: %d %v\n%.300s", lang, w.Code, w.Header(), body)
		}
	}
}

// PUT /api/settings/language writes web_language through manage and
// reloads; "" clears it, a language the page does not have is refused,
// and that refusal is in the page's language.
func TestAPILanguage(t *testing.T) {
	_, tok, paths, _ := configHandler(t, nil)
	reloads := 0
	h := Handler(paths.State, port, Handlers{Paths: paths, Reload: func() error { reloads++; return nil },
		Config: func() *config.Config { c, _ := config.Load(paths.File); return c }})
	language := func() string {
		w := doTo(t, h, "GET", "/i18n.js", tok, nil)
		lang, _, _ := strings.Cut(strings.TrimPrefix(w.Body.String(), `const LANG = "`), `"`)
		return lang
	}
	for _, v := range []string{"de", ""} {
		if w := put(t, h, tok, "/api/settings/language", fmt.Sprintf(`{"value": %q}`, v)); w.Code != http.StatusNoContent {
			t.Fatalf("PUT %q = %d %s", v, w.Code, w.Body)
		}
		if cfg, err := config.Load(paths.File); err != nil || cfg.WebLanguage != v || len(cfg.Projects) != 1 {
			t.Errorf("PUT %q: config %+v, %v", v, cfg, err)
		}
	}
	if got := language(); got != "en" {
		t.Errorf("cleared: page in %q, want en", got)
	}
	put(t, h, tok, "/api/settings/language", `{"value": "fr"}`)
	w := put(t, h, tok, "/api/settings/language", `{"value": "pt"}`)
	var e struct{ Error string }
	json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != http.StatusBadRequest || !strings.HasPrefix(e.Error, `web_language "pt" `) || strings.Contains(e.Error, "must be") {
		t.Errorf("PUT pt = %d %s, want 400 in French", w.Code, w.Body)
	}
	if got := language(); got != "fr" || reloads != 3 {
		t.Errorf("page in %q after %d reloads, want fr after 3", got, reloads)
	}
}

// translate matches a sentence against its English key's values: %q a
// quoted string, %d a number, %s anything, %v and %w an error's text,
// translated too; the translation may reorder them. A sentence it has no
// key for stays English.
func TestTranslate(t *testing.T) {
	dictionaries["xx"] = newDictionary(nil, map[string]string{
		"%q must be 1 to %d":     "%q moet 1 tot %d zijn",
		"project %s: %w":         "%[2]s (project %[1]s)",
		"disk full":              "schijf vol",
		"no project %s":          "geen project %s",
		"no project %s at %s":    "geen project %s op %s",
		"the start failed: %v":   "de start mislukte: %v",
		"%s is running %s; wait": "%[2]s draait in %[1]s; wacht",
	})
	defer delete(dictionaries, "xx")
	for in, want := range map[string]string{
		`"0" must be 1 to 10`:            `"0" moet 1 tot 10 zijn`,
		`"a \"b\"" must be 1 to 10`:      `"a \"b\"" moet 1 tot 10 zijn`,
		"project CL: disk full":          "schijf vol (project CL)",
		"no project CL at https://x":     "geen project CL op https://x",
		"no project CL":                  "geen project CL",
		"the start failed: disk full":    "de start mislukte: schijf vol",
		"the start failed: boom":         "de start mislukte: boom",
		"CL is running CL-1, CL-2; wait": "CL-1, CL-2 draait in CL; wacht",
		"something else":                 "something else",
		`"x" must be 1 to ten`:           `"x" must be 1 to ten`,
		"":                               "",
	} {
		if got := translate("xx", in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	if got := translate("en", "disk full"); got != "disk full" {
		t.Errorf("English: %q", got)
	}
}

// The status's runner sentences reach the page in its language, and the
// daemon's own status is left as it was.
func TestStatusInThePagesLanguage(t *testing.T) {
	dictionaries["xx"] = newDictionary(nil, map[string]string{"Docker is down": "Docker ligt eruit"})
	defer delete(dictionaries, "xx")
	docker := &localapi.Docker{State: "down", Sentence: "Docker is down"}
	projects := []localapi.ProjectStatus{{StandingBy: "Docker is down"}}
	h := &Handlers{Config: func() *config.Config { return &config.Config{WebLanguage: "xx"} },
		Status: func() localapi.Status { return localapi.Status{Docker: docker, Projects: projects} }}
	st := h.status()
	if st.Docker.Sentence != "Docker ligt eruit" || st.Projects[0].StandingBy != "Docker ligt eruit" ||
		docker.Sentence != "Docker is down" || projects[0].StandingBy != "Docker is down" {
		t.Errorf("status %+v %+v; daemon's %+v %+v", st.Docker, st.Projects, docker, projects)
	}
}

// writeError translates a refusal, wrapped or not, and keeps its status.
func TestWriteErrorInThePagesLanguage(t *testing.T) {
	dictionaries["xx"] = newDictionary(nil, map[string]string{"max_parallel_runs %q must be 1 to %d": "max_parallel_runs %q moet 1 tot %d zijn"})
	defer delete(dictionaries, "xx")
	h := &Handlers{Config: func() *config.Config { return &config.Config{WebLanguage: "xx"} }}
	w := httptest.NewRecorder()
	h.writeError(w, manage.Field{Name: "value", Err: manage.Refused{Err: errors.New(`max_parallel_runs "0" must be 1 to 10`)}})
	var e struct{ Error, Field string }
	json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != http.StatusBadRequest || e.Error != `max_parallel_runs "0" moet 1 tot 10 zijn` || e.Field != "value" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// pageTexts are the texts of static/ a translation must have: each t("…")
// literal of its scripts, and each text and aria-label, placeholder and
// title of its HTML, with its runs of white space made one space, as the
// page looks them up (app.js). Code is not text.
func pageTexts(t *testing.T) map[string]bool {
	t.Helper()
	call := regexp.MustCompile(`\bt\("((?:[^"\\]|\\.)*)"`)
	skip := regexp.MustCompile(`(?s)<!--.*?-->|<(script|style|code|pre)\b.*?</(script|style|code|pre)>`)
	between := regexp.MustCompile(`>([^<>]+)<`)
	attr := regexp.MustCompile(`\b(?:aria-label|placeholder|title)="([^"]*)"`)
	letter := regexp.MustCompile(`\pL`)
	out := map[string]bool{}
	add := func(s string) {
		if s = strings.Join(strings.Fields(html.UnescapeString(s)), " "); letter.MatchString(s) {
			out[s] = true
		}
	}
	files, _ := fs.Glob(static, "*")
	for _, f := range files {
		b, err := fs.ReadFile(static, f)
		if err != nil {
			t.Fatal(err)
		}
		switch path.Ext(f) {
		case ".js":
			for _, m := range call.FindAllStringSubmatch(string(b), -1) {
				var s string
				if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &s); err != nil {
					t.Fatalf("%s: t(%q): %v", f, m[1], err)
				}
				out[s] = true
			}
		case ".html":
			s := skip.ReplaceAllString(string(b), "<x>") // the texts around code stay apart, as in the page
			for _, m := range between.FindAllStringSubmatch(s, -1) {
				add(m[1])
			}
			for _, m := range attr.FindAllStringSubmatch(s, -1) {
				add(m[1])
			}
		}
	}
	return out
}

// Every language has every text of the page, and no text the page no
// longer has, with the same {values}; and the same Go sentences, with as
// many values as their English keys (decision 2026-12-10-page-language).
func TestEveryLanguageHasEveryText(t *testing.T) {
	want := pageTexts(t)
	braces := regexp.MustCompile(`\{\w+\}`)
	values := func(s string) []string {
		v := braces.FindAllString(s, -1)
		slices.Sort(v)
		return v
	}
	var goKeys []string
	for _, lang := range config.PageLanguages[1:] {
		raw, _ := langFiles.ReadFile("lang/" + lang + ".json")
		var file struct {
			Page map[string]string `json:"page"`
			Go   map[string]string `json:"go"`
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		for s := range want {
			if to, ok := file.Page[s]; !ok || to == "" {
				t.Errorf("%s: no text for %q", lang, s)
			} else if !slices.Equal(values(s), values(to)) {
				t.Errorf("%s: %q has values %v, its text %q has %v", lang, s, values(s), to, values(to))
			}
		}
		for s := range file.Page {
			if !want[s] {
				t.Errorf("%s: %q is not a text of the page", lang, s)
			}
		}
		keys := slices.Sorted(maps.Keys(file.Go))
		if goKeys == nil {
			goKeys = keys
		} else if !slices.Equal(keys, goKeys) {
			t.Errorf("%s: its Go sentences differ from %s's", lang, config.PageLanguages[1])
		}
		for key, to := range file.Go {
			n := len(verb.FindAllString(key, -1))
			vs := verb.FindAllStringSubmatch(to, -1)
			if len(vs) != n || to == "" {
				t.Errorf("%s: %q has %d values, its text %q has %d", lang, key, n, to, len(vs))
			}
			for _, v := range vs {
				if v[1] != "" {
					if i, _ := strconv.Atoi(strings.Trim(v[1], "[]")); i < 1 || i > n {
						t.Errorf("%s: %q: %s is not one of its %d values", lang, to, v[0], n)
					}
				}
			}
		}
	}
}

// Real refusals, as the config and manage code make them, match their
// keys in every language: a key that no longer matches its sentence is
// caught here, not on the page.
func TestRealSentencesAreTranslated(t *testing.T) {
	var errs []error
	for _, c := range []config.Config{
		{WebLanguage: "pt"},
		{WebPort: 80},
		{AutoUpdate: "maybe"},
		{MaxParallelRuns: 99},
		{Projects: []config.Project{{Workspace: "default", URL: "ftp://x", Key: "WEB", Repository: "https://git.example.com/o/web"}}},
	} {
		errs = append(errs, c.Validate())
	}
	_, err := manage.CheckInstanceURL("http://cinderline.example.com")
	errs = append(errs, err, manage.ErrTokenInUse, manage.CheckSetupHours(2), errUpdateRuns, errNoPolicy, errStopping, portTaken("127.0.0.1:8080"))
	_, err = manage.Entry(&config.Config{}, "https://cinderline.example.com", cinderline.Project{Key: "A:b"})
	errs = append(errs, err)
	for _, words := range stepWords {
		errs = append(errs, errors.New(words))
	}
	for _, lang := range config.PageLanguages[1:] {
		for _, err := range errs {
			if err == nil {
				t.Fatal("a refusal passed")
			}
			if got := translate(lang, err.Error()); got == err.Error() || strings.Contains(got, "must be") {
				t.Errorf("%s: %q stays %q", lang, err, got)
			}
		}
	}
}
