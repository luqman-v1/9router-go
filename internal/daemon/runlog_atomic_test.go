package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTrimIfOversized_ReplacesLogWhole pins the persistence contract of the
// trimmed log: the kept tail lands through a temp file in the run directory, the
// file keeps the mode it had, and no temp survives.
func TestTrimIfOversized_ReplacesLogWhole(t *testing.T) {
	isolate(t)
	writeLog(t, strings.Repeat("x\n", int(RunLogMaxBytes/2)+1024))
	path := LogPath()
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := trimIfOversized(); err != nil {
		t.Fatalf("trimIfOversized: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
	}
	if fi.Size() > RunLogMaxBytes {
		t.Errorf("size = %d, want <= %d", fi.Size(), RunLogMaxBytes)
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
