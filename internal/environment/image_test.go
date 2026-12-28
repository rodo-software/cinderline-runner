package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	defaultimage "github.com/rodo-software/cinderline-runner/images/default"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// The clean-up finds the image older runners pulled by this name (CSR-49).
func TestPublishedImageName(t *testing.T) {
	if want := "ghcr.io/rodo-software/" + name.Name + "-runner-default"; PublishedImage != want {
		t.Errorf("PublishedImage = %q, want %q", PublishedImage, want)
	}
}

// Without its fixed name a compose file could find an old image or none, so
// a failed tag is an error; a failed build leaves the name alone.
func TestImageFailures(t *testing.T) {
	boom := errors.New("boom")
	for _, tt := range []struct {
		step  string
		fail  map[int]error
		calls int
	}{
		{"build", map[int]error{0: errors.New("no such image"), 1: boom}, 2},
		{"tag", map[int]error{1: boom}, 2},
	} {
		d, calls := scripted(nil, tt.fail)
		if ref, err := d.Image(context.Background()); ref != "" || !errors.Is(err, boom) {
			t.Errorf("%s fails: Image = %q, %v; want its error", tt.step, ref, err)
		}
		if len(*calls) != tt.calls || (*calls)[1].Argv[1] != tt.step {
			t.Errorf("%s fails: calls = %q", tt.step, *calls)
		}
	}
}

// Decision 2026-12-27-off-github: a compose file finds the default image
// under its fixed name, also where it was never built, and it is not pulled.
func TestComposeFindsTheFixedName(t *testing.T) {
	d, calls, _ := composeRunner(t, `{"services": {"agent": {"image": "`+LocalImage+`"}, "worker": {"image": "`+LocalImage+`"}}}`)
	record := d.Exec
	have := map[string]bool{} // the images Docker has
	d.Exec = func(ctx context.Context, env []string, argv ...string) (string, error) {
		out, err := record(ctx, env, argv...)
		switch {
		case argv[1] == "image" && argv[2] == "inspect" && !have[argv[len(argv)-1]]:
			return "", errors.New("no such image")
		case argv[1] == "build":
			have[argv[slices.Index(argv, "--tag")+1]] = true
		case argv[1] == "tag":
			if !have[argv[2]] {
				t.Errorf("%q before %s is built", argv, argv[2])
			}
			have[argv[3]] = true
		case argv[1] == "compose" && slices.Contains(argv, "up") && !have[LocalImage]:
			t.Error("compose up before the fixed name exists")
		}
		return out, err
	}
	if _, err := d.Run(context.Background(), composeTurn()); err != nil {
		t.Fatal(err)
	}
	up := false
	for _, c := range calls() {
		up = up || slices.Contains(c.Argv, "up")
		if c.Argv[1] == "pull" {
			t.Errorf("pulled: %q", c.Argv)
		}
		if strings.Contains(strings.Join(c.Argv, " "), "<stdin:") && !slices.Contains(c.Argv, LocalImage) {
			t.Errorf("agent %q, want it in %s", c.Argv, LocalImage)
		}
	}
	if !up || !have[LocalImage] {
		t.Errorf("up %v, images %v; want the services started on %s", up, have, LocalImage)
	}
}

// The README's compose example names the image under its fixed name.
func TestReadmeNamesTheFixedImage(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "image: "+LocalImage+"\n") || strings.Contains(string(b), "image: "+PublishedImage) {
		t.Errorf("README's compose example must use image: %s, not %s", LocalImage, PublishedImage)
	}
}

var (
	imageNames = regexp.MustCompile(`(?im)^\s*FROM\s+(?:--\S+\s+)*(\S+)|\bfrom=([^\s,]+)|^\s*#\s*syntax\s*=\s*(\S+)`)
	stageNames = regexp.MustCompile(`(?im)^\s*FROM\s.*\sAS\s+(\S+)`)
	digested   = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	// Into a shell by a pipe or a substitution, or ADD of a URL.
	netScript = regexp.MustCompile(`(?im)\|\s*(?:sudo\s+(?:-\S+\s+)*)?(?:\S*/)?(?:ba|da|z|k)?sh\b|\b(?:ba|da|z|k)?sh\b.*(?:<\(|\$\(|` + "`" + `)\s*(?:curl|wget)\b|^\s*ADD\s.*https?://`)
)

// unpinned lists the sources in a Dockerfile that can change unseen: images
// named without a digest and scripts run straight from the network.
func unpinned(dockerfile string) []string {
	var code []string
	for l := range strings.Lines(dockerfile) {
		// A comment is dropped also inside a continued RUN; # syntax= names an image.
		if s := strings.TrimSpace(l); !strings.HasPrefix(s, "#") || strings.Contains(s, "syntax") && imageNames.MatchString(s) {
			code = append(code, l)
		}
	}
	s := strings.ReplaceAll(strings.Join(code, ""), "\\\n", " ")
	var stages, bad []string
	for _, m := range stageNames.FindAllStringSubmatch(s, -1) {
		stages = append(stages, m[1])
	}
	for _, m := range imageNames.FindAllStringSubmatch(s, -1) {
		if image := m[1] + m[2] + m[3]; !slices.Contains(stages, image) && !digested.MatchString(image) {
			bad = append(bad, image)
		}
	}
	return append(bad, netScript.FindAllString(s, -1)...)
}

// Decision 2026-12-27-off-github: every machine builds the default image, so
// what it is built from is fixed.
func TestDefaultDockerfileSourcesAreFixed(t *testing.T) {
	if bad := unpinned(string(defaultimage.Dockerfile)); len(bad) > 0 {
		t.Errorf("images/default/Dockerfile has sources that are not fixed: %q. Name each image as <image>:<version>@sha256:<digest of the multi-platform list>, "+
			"and copy a tool from such an image instead of running a script from the network (its header says how; decision 2026-12-27-off-github)", bad)
	}
}

func TestUnpinned(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("0", 64)
	for _, tt := range []struct {
		dockerfile string
		want       []string
	}{
		{"FROM php:8.4" + digest + " AS php\nFROM php\nCOPY --from=php /a /b\n# FROM php:8.4, curl x | sh\nRUN curl -o a b && ls | sort\n", nil},
		{"FROM php:8.4-cli-bookworm\n", []string{"php:8.4-cli-bookworm"}},
		{"from --platform=linux/amd64 php:8.4 as php\n", []string{"php:8.4"}},
		{"FROM php@sha256:abc\n", []string{"php@sha256:abc"}},
		{"COPY --chown=1:1 --from=composer:2 /a /b\n", []string{"composer:2"}},
		{"RUN --mount=type=bind,from=node:22,target=/n ls\n", []string{"node:22"}},
		{"# syntax=docker/dockerfile:1\n", []string{"docker/dockerfile:1"}},
		{"RUN true \\\n    && curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \\\n    && true\n", []string{"| bash"}},
		{"RUN curl x \\\n # why\n | sudo -E /bin/sh\n", []string{"| sudo -E /bin/sh"}},
		{"RUN bash <(curl x)\n", []string{"bash <(curl"}},
		{`RUN sh -c "$(wget -qO- x)"` + "\n", []string{`sh -c "$(wget`}},
		{"ADD https://example.com/a /a\n", []string{"ADD https://"}},
	} {
		if got := unpinned(tt.dockerfile); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("unpinned(%q) = %q, want %q", tt.dockerfile, got, tt.want)
		}
	}
}
