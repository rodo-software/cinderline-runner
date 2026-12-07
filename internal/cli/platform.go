package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rodo-software/cinderline-runner/internal/name"
)

// Docker Desktop's minimum, plan M2 "Local socket on Windows"
const minWindowsBuild = 19045

func checkWindowsBuild(build uint32) error {
	if build == 0 || build >= minWindowsBuild {
		return nil
	}
	return fmt.Errorf("%s needs Windows 10 22H2 (build 19045) or Windows 11 23H2 or later, for Docker Desktop with WSL2; this is Windows build %d", name.Name, build)
}

// darwinPath appends to path the folders where Docker Desktop and Homebrew put
// docker on macOS, those missing from it. A launchd service keeps the PATH of
// the shell that installed it, so Docker Desktop installed afterwards stays
// out of reach until this adds them (CLR-390). Other systems keep path as is.
func darwinPath(path, home, goos string) string {
	if goos != "darwin" {
		return path
	}
	dirs := filepath.SplitList(path)
	extra := []string{"/usr/local/bin", "/opt/homebrew/bin", "/Applications/Docker.app/Contents/Resources/bin"}
	if home != "" {
		extra = append([]string{filepath.Join(home, ".docker", "bin")}, extra...)
	}
	for _, d := range extra {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, string(filepath.ListSeparator))
}
