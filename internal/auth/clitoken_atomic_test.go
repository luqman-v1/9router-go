package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCLIToken_SecretFilesAreOwnerOnlyNoTemp pins how the machine-id and
// cli-secret files are persisted: both 0600, both replaced through a temp file
// that never survives, because a half-written secret would change every CLI
// token derived from it.
func TestCLIToken_SecretFilesAreOwnerOnlyNoTemp(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	if CLIToken() == "" {
		t.Fatal("CLI token must derive")
	}
	for _, rel := range []string{"machine-id", filepath.Join("auth", "cli-secret")} {
		path := filepath.Join(dataDir, rel)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s mode = %o, want 600", rel, perm)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "auth"))
	if err != nil {
		t.Fatalf("readdir auth: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}
