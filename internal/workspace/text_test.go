package workspace

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/redact"
	"github.com/rodo-software/cinderline-runner/internal/text"
)

// CLR-344: a push the runner could not make has the code and values of its
// sentence; git's own words are a value, and the text stays as it was.
func TestDockerPushCodes(t *testing.T) {
	noWaits(t)
	redact.Add("git token", knownToken)
	found := describe(scan(scanLog)) // every known secret the scan names; other tests add some
	const rejected = "! [rejected] cinderline/CSR-29 -> cinderline/CSR-29 (fetch first)"
	for _, tc := range []struct {
		code   string
		exec   func(argv []string) (string, error)
		values text.Values
		text   string
	}{
		{"secret_in_branch", func([]string) (string, error) { return scanLog, nil },
			text.Values{"branch": "cinderline/CSR-29", "found": found},
			"push cinderline/CSR-29: " + ErrSecret.Error() + ": " + found},
		{"ci_files_in_branch", func(argv []string) (string, error) {
			if slices.Contains(argv, "--name-only") {
				return ".github/workflows/ci.yml\x00.gitlab-ci.yml\x00", nil
			}
			return strings.Repeat("c", 40), nil
		}, text.Values{"branch": "cinderline/CSR-29", "files": ".github/workflows/ci.yml, .gitlab-ci.yml"},
			"push cinderline/CSR-29: " + ErrCIFiles.Error() + ": .github/workflows/ci.yml, .gitlab-ci.yml"},
		{"push_failed", func(argv []string) (string, error) {
			if slices.Contains(argv, "push") {
				return "", gitFailure(rejected)
			}
			return "", nil
		}, text.Values{"branch": "cinderline/CSR-29", "error": gitFailure(rejected).Error()}, gitFailure(rejected).Error()},
	} {
		t.Run(tc.code, func(t *testing.T) {
			d, _ := recorder(nil)
			d.Exec = func(_ context.Context, _ []string, argv ...string) (string, error) {
				if at := atBranch(argv); at != "" {
					return at, nil
				}
				return tc.exec(argv)
			}
			_, err := d.Push(context.Background(), "/runs/CSR-29", "cinderline/CSR-29", "main", "")
			if err == nil || err.Error() != tc.text {
				t.Fatalf("Push = %v, want %q", err, tc.text)
			}
			if c, want := text.Of(err), (text.Coded{Code: tc.code, Values: tc.values}); !reflect.DeepEqual(c, want) {
				t.Errorf("Push's code = %+v, want %+v", c, want)
			}
		})
	}
}
