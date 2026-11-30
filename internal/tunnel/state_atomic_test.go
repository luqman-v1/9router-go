package tunnel

import (
	"os"
	"strings"
	"testing"
)

// TestSaveState_KeepsModeAndLeavesNoTemp pins the persistence contract of
// state.json: it is replaced through a temp file in the tunnel directory, keeps
// the mode it already had, and leaves nothing behind.
func TestSaveState_KeepsModeAndLeavesNoTemp(t *testing.T) {
	isolateDataDir(t)
	if err := os.MkdirAll(tunnelDir(), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := stateFilePath()
	if err := os.WriteFile(path, []byte(`{"shortId":"old"}`), 0o640); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	want := &State{ShortID: "gwtest", TunnelURL: "https://abc.trycloudflare.com", Mode: ModeQuick}
	if err := SaveState(want); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got := LoadState()
	if got == nil || got.ShortID != want.ShortID || got.TunnelURL != want.TunnelURL {
		t.Fatalf("LoadState() = %+v, want %+v", got, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
	}
	entries, err := os.ReadDir(tunnelDir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestSavePID_WritesOwnerOnlyNoTemp: the PID file is replaced the same way, and
// a new one is 0600.
func TestSavePID_WritesOwnerOnlyNoTemp(t *testing.T) {
	isolateDataDir(t)
	if err := SavePID(4242); err != nil {
		t.Fatalf("SavePID: %v", err)
	}
	path := pidFilePath()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
	if got := LoadPID(); got != 4242 {
		t.Errorf("LoadPID() = %d, want 4242", got)
	}
	entries, err := os.ReadDir(tunnelDir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}
