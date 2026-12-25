//go:build !windows

package cli

import (
	"os/exec"
	"runtime"
)

func windowsBuild() uint32 {
	return 0
}

// browser opens file, an HTML file, in the default browser: open on macOS, xdg-open elsewhere.
func browser(file string) *exec.Cmd {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", file)
	}
	return exec.Command("xdg-open", file)
}
