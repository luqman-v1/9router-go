package headroom

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWritePid_AtomicReplace pins the persistence contract of the headroom PID
// file: it is replaced through a temp file, keeps an existing mode, and leaves
// no temp behind. A truncated PID file would make a later stop target nothing,
// and a truncated claim could no longer name the proxy's image, so stop would
// refuse a proxy that really is running.
func TestWritePid_AtomicReplace(t *testing.T) {
	dataDir := t.TempDir()
	exe := "/usr/local/bin/headroom"
	if err := writePid(dataDir, 111, exe); err != nil {
		t.Fatalf("writePid: %v", err)
	}
	path := pidFile(dataDir)
	if got := parseProxyClaim(string(readFileOrDie(t, path))); got.pid != 111 || got.exePath != exe {
		t.Fatalf("claim = %+v, want {111 %s}", got, exe)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := writePid(dataDir, 222, exe); err != nil {
		t.Fatalf("writePid (second): %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
	}
	if got := parseProxyClaim(string(readFileOrDie(t, path))); got.pid != 222 || got.exePath != exe {
		t.Errorf("claim = %+v, want {222 %s}", got, exe)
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

func readFileOrDie(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
