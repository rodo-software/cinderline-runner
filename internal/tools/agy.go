package tools

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Antigravity CLI (agy) is one static or glibc Go binary per platform,
// named antigravity in a tarball on Google's bucket. Google's release
// manifests name only the latest release, its tarball and the tarball's
// SHA-512, per platform; the tarball's path holds a build number besides
// the version (checked with 1.5.26, as Google's install.sh reads them).
var (
	agyManifests = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	agyDownloads = "https://storage.googleapis.com/antigravity-public/antigravity-cli"
)

// agyBinary is the binary's name in each tarball.
const agyBinary = "antigravity"

// agyPlatforms are Google's names of each of platforms: its manifest, and
// the folder and file of its tarball.
var agyPlatforms = map[string]struct{ manifest, dir, file string }{
	"linux-x64":        {"linux_amd64", "linux-x64", "cli_linux_x64"},
	"linux-arm64":      {"linux_arm64", "linux-arm", "cli_linux_arm64"},
	"linux-x64-musl":   {"linux_amd64_musl", "linux-x64-musl", "cli_linux_x64_musl"},
	"linux-arm64-musl": {"linux_arm64_musl", "linux-arm-musl", "cli_linux_arm64_musl"},
}

// agyBuildPat is a build number of a release's path: part of a URL.
var agyBuildPat = regexp.MustCompile(`^[0-9]{1,20}$`)

// agyURL is the tarball of release version, build build for platform p.
func agyURL(version, build, p string) string {
	g := agyPlatforms[p]
	return agyDownloads + "/" + version + "-" + build + "/" + g.dir + "/" + g.file + ".tar.gz"
}

// resolveAgy is the latest release in Google's manifests, its build and its
// tarballs' SHA-512 per platform as npm-style integrities, which Download
// checks. Every platform's manifest must name the same release, and its URL
// must be the one agyURL makes of it, so nothing of the answer but the
// version and the build number reaches a download.
func resolveAgy(ctx context.Context, hc *http.Client) (version, build string, sri map[string]string, err error) {
	sri = map[string]string{}
	for _, p := range platforms {
		var m struct {
			Version string `json:"version"`
			URL     string `json:"url"`
			SHA512  string `json:"sha512"`
		}
		if err := getJSON(ctx, hc, agyManifests+"/"+agyPlatforms[p].manifest+".json", &m); err != nil {
			return "", "", nil, err
		}
		if version == "" { // the first platform names the release of all four
			version = m.Version
			rest, _ := strings.CutPrefix(m.URL, agyDownloads+"/"+version+"-")
			build, _, _ = strings.Cut(rest, "/")
		}
		if !VersionPat.MatchString(version) || !agyBuildPat.MatchString(build) || m.Version != version || m.URL != agyURL(version, build, p) {
			return "", "", nil, fmt.Errorf("manifest of %s: unexpected release %q at %q", p, m.Version, m.URL)
		}
		sum, err := hex.DecodeString(m.SHA512)
		if err != nil || len(sum) != 64 {
			return "", "", nil, fmt.Errorf("manifest of %s: bad sha512 %q", p, m.SHA512)
		}
		sri[p] = "sha512-" + base64.StdEncoding.EncodeToString(sum)
	}
	return version, build, sri, nil
}
