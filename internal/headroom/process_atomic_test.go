package headroom

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWritePid_AtomicReplace pins the persistence contract of the headroom PID
// file: it is replaced through a temp file, keeps an existing mode, and leaves
// no temp behind. A truncated PID file would make a later stop target nothing.
func TestWritePid_AtomicReplace(t *testing.T) {
	dataDir := t.TempDir()
	if err := writePid(dataDir, 111); err != nil {
		t.Fatalf("writePid: %v", err)
	}
	path := pidFile(dataDir)
	if got := readPid(dataDir); got != 111 {
		t.Fatalf("readPid = %d, want 111", got)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := writePid(dataDir, 222); err != nil {
		t.Fatalf("writePid (second): %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
	}
	if got := readPid(dataDir); got != 222 {
		t.Errorf("readPid = %d, want 222", got)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}
