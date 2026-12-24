package forge

import (
	"context"
	"strings"
	"testing"
)

// targetForges are the four forges with their JSON of an open pull request
// of cinderline/EMB-3, its number and target as %N and %T, and of a list.
var targetForges = []struct {
	name, pull string
	list       func(pulls string) string
	// more are the replies MergeState needs after the lists.
	more []reply
	open func(t *testing.T, replies ...reply) Forge
}{
	{"GitHub", `{"number":%N,"html_url":"u%N","state":"open","head":{"ref":"cinderline/EMB-3","sha":"abc"},"base":{"ref":"%T"}}`, bareList,
		[]reply{{200, `{"check_runs":[]}`}, {200, `{"statuses":[]}`}, {200, `{"workflow_runs":[]}`}},
		func(t *testing.T, r ...reply) Forge {
			g, _ := recorded(t, "https://github.com/o/r", r...)
			return g
		}},
	{"GitLab", `{"iid":%N,"web_url":"u%N","state":"opened","sha":"abc","source_branch":"cinderline/EMB-3","target_branch":"%T","source_project_id":1,"target_project_id":1}`, bareList,
		[]reply{{200, `{"sha":"abc"}`}, {200, `[]`}},
		func(t *testing.T, r ...reply) Forge {
			g, _ := recordedGitLab(t, "https://gitlab.com/o/r", r...)
			return g
		}},
	{"Forgejo", `{"number":%N,"html_url":"u%N","state":"open","head":{"label":"cinderline/EMB-3","ref":"cinderline/EMB-3","sha":"abc"},"base":{"label":"%T","ref":"%T"}}`, bareList,
		[]reply{{200, `{"state":"success"}`}},
		func(t *testing.T, r ...reply) Forge {
			f, _, _ := recordedForgejo(t, "https://git.example/o/r", r...)
			return f
		}},
	{"Bitbucket", `{"id":%N,"state":"OPEN","source":{"branch":{"name":"cinderline/EMB-3"},"commit":{"hash":"abc"},"repository":{"full_name":"o/r"}},` +
		`"destination":{"branch":{"name":"%T"},"repository":{"full_name":"o/r"}},"links":{"html":{"href":"u%N"}}}`,
		func(pulls string) string { return `{"values":` + bareList(pulls) + `}` },
		[]reply{{200, `{"values":[]}`}},
		func(t *testing.T, r ...reply) Forge {
			b, _ := recordedBitbucket(t, r...)
			return b
		}},
}

func bareList(pulls string) string { return "[" + pulls + "]" }

// Decision 2026-12-24-pull-request-with-another-target: every forge names
// the branch a pull request targets, when finding it and when reading its
// state; of several open ones of a branch the one into the base goes first,
// wherever it is in the list, else the first listed.
func TestAPullRequestsTarget(t *testing.T) {
	ctx := context.Background()
	for _, f := range targetForges {
		pull := func(number, target string) string {
			return strings.NewReplacer("%N", number, "%T", target).Replace(f.pull)
		}
		old, into := pull("7", "main"), pull("8", "develop")
		for _, tc := range []struct{ name, pulls, url, target string }{
			{"another target", old, "u7", "main"},
			{"the base", into, "u8", "develop"},
			{"the base listed last", old + "," + into, "u8", "develop"},
			{"the base listed first", into + "," + old, "u8", "develop"},
			{"two other targets", old + "," + pull("9", "release"), "u7", "main"},
		} {
			t.Run(f.name+"/"+tc.name, func(t *testing.T) {
				list := reply{200, f.list(tc.pulls)}
				pr, found, err := f.open(t, list).FindPullRequest(ctx, "cinderline/EMB-3", "develop")
				if !found || err != nil || pr.URL != tc.url || pr.Target != tc.target {
					t.Errorf("FindPullRequest = %+v, %v, %v; want %s into %s", pr, found, err, tc.url, tc.target)
				}
				s, err := f.open(t, append([]reply{list}, f.more...)...).MergeState(ctx, "cinderline/EMB-3", "develop", false)
				if err != nil || s.State != MergePending || s.URL != tc.url || s.Target != tc.target {
					t.Errorf("MergeState = %+v, %v; want %s open into %s", s, err, tc.url, tc.target)
				}
			})
		}
	}
}
