package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/config"
	"github.com/rodo-software/cinderline-runner/internal/localapi"
)

// The page's translations (decision 2026-12-10-page-language), one file per
// language but English, which is the keys themselves. "page" holds the texts
// of static/, with {name} for a value, for /i18n.js; "go" holds the sentences
// the runner's Go code makes for the page, with its fmt verbs for the values,
// which translate matches.
//
//go:embed lang/*.json
var langFiles embed.FS

type dictionary struct {
	page     json.RawMessage
	patterns []pattern
}

// pattern is one of a dictionary's Go sentences: re matches the English
// sentence, to is its translation with %s for each value, in the English
// order or, as %[n]s, in its own. wrapped lists the values that are an
// error's text (%v, %w), translated too.
type pattern struct {
	re      *regexp.Regexp
	to      string
	wrapped []bool
	literal int // the length of the key without its verbs: the longest wins
}

var dictionaries = func() map[string]dictionary {
	out := map[string]dictionary{}
	for _, lang := range config.PageLanguages[1:] {
		raw, err := langFiles.ReadFile("lang/" + lang + ".json")
		if err != nil {
			panic(err)
		}
		var file struct {
			Page json.RawMessage   `json:"page"`
			Go   map[string]string `json:"go"`
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			panic(lang + ".json: " + err.Error())
		}
		out[lang] = newDictionary(file.Page, file.Go)
	}
	return out
}()

// newDictionary is the dictionary of page's texts and the Go sentences of
// keys, translated to their values.
func newDictionary(page json.RawMessage, sentences map[string]string) dictionary {
	d := dictionary{page: page}
	for key, to := range sentences {
		d.patterns = append(d.patterns, compile(key, to))
	}
	slices.SortFunc(d.patterns, func(a, b pattern) int { return b.literal - a.literal })
	return d
}

// verb is a fmt verb in a Go sentence, %[n] for one the translation reorders.
var verb = regexp.MustCompile(`%(\[\d+\])?[sqdvw]`)

func compile(key, to string) pattern {
	p := pattern{to: verb.ReplaceAllString(to, "%${1}s")}
	var re strings.Builder
	re.WriteString("^")
	last := 0
	for _, m := range verb.FindAllStringIndex(key, -1) {
		re.WriteString(regexp.QuoteMeta(key[last:m[0]]))
		p.literal += m[0] - last
		v := key[m[1]-1]
		switch v {
		case 'q':
			re.WriteString(`("(?:[^"\\]|\\.)*")`)
		case 'd':
			re.WriteString(`(-?\d+)`)
		default:
			re.WriteString(`(.+?)`)
		}
		p.wrapped = append(p.wrapped, v == 'v' || v == 'w')
		last = m[1]
	}
	re.WriteString(regexp.QuoteMeta(key[last:]) + "$")
	p.literal += len(key) - last
	p.re = regexp.MustCompile(re.String())
	return p
}

// translate is s, a sentence the runner's Go code made, in lang: the
// translation of the longest key that matches it, else s as it is, in
// English.
func translate(lang, s string) string {
	d, ok := dictionaries[lang]
	if !ok || s == "" {
		return s
	}
	for _, p := range d.patterns {
		m := p.re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		args := make([]any, len(m)-1)
		for i, v := range m[1:] {
			if p.wrapped[i] {
				v = translate(lang, v)
			}
			args[i] = v
		}
		return fmt.Sprintf(p.to, args...)
	}
	return s
}

// language is the page's language now: the one Settings picked, else the
// first project's, in config order, whose poll named one the page has, else
// English (decision 2026-12-10-page-language). st is the daemon's status
// now; nil asks it.
func (h *Handlers) language(st *localapi.Status) string {
	if h.Config != nil {
		if l := h.Config().WebLanguage; l != "" {
			return l
		}
	}
	if st == nil && h.Status != nil {
		s := h.Status()
		st = &s
	}
	if st == nil {
		return "en"
	}
	for _, p := range st.Projects {
		if slices.Contains(config.PageLanguages, p.Locale) {
			return p.Locale
		}
	}
	return "en"
}

// status is the daemon's status with the runner's sentences in it in the
// page's language.
func (h *Handlers) status() localapi.Status {
	st := h.Status()
	lang := h.language(&st)
	if st.Docker != nil {
		d := *st.Docker
		d.Sentence = translate(lang, d.Sentence)
		st.Docker = &d
	}
	st.UpdateSentence = translate(lang, st.UpdateSentence)
	st.Projects = slices.Clone(st.Projects)
	for i := range st.Projects {
		p := &st.Projects[i]
		p.LastError, p.StandingBy = translate(lang, p.LastError), translate(lang, p.StandingBy)
	}
	return st
}

// i18n serves /i18n.js, which every page loads first: the page's language
// and its texts. Never cached, so a new language shows at the next load.
func (h *Handlers) i18n(w http.ResponseWriter, _ *http.Request) {
	lang := h.language(nil)
	page := json.RawMessage("{}")
	if d, ok := dictionaries[lang]; ok {
		page = d.page
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, "const LANG = %q;\nconst T = %s;\n", lang, page)
}
