package run

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rodo-software/cinderline-runner/internal/config"
)

// CLR-566: an id the config allows but that is no folder name deletes
// nothing: its folders would be the state folder, or every project's.
func TestDropFilesUnsafeID(t *testing.T) {
	for _, id := range []string{"..", ".", "../..", "WEB/..", "x/WEB", "/"} {
		state := filepath.Join(t.TempDir(), "state")
		kept := filepath.Join(state, "attachments", "WEB", "WEB-1")
		if err := os.MkdirAll(kept, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := DropFiles(state, config.Project{LocalID: id, Key: "WEB"}); err == nil {
			t.Errorf("%q: no error", id)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%q: another project's files are gone: %v", id, err)
		}
	}
}
