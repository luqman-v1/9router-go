//go:build !windows

package atomicfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A brand-new file gets the mode the caller asked for, and the caller's own
// choice is what the chmod on the handle has to survive umask to deliver.
func TestWriteFile_NewFileGetsRequestedMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cli-secret")
	old := syscall.Umask(0o277)
	t.Cleanup(func() { syscall.Umask(old) })
	if err := WriteFile(path, []byte("synthetic-value"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600 despite umask 0277", perm)
	}
	noTempLeft(t, dir)
}

// An existing file keeps the mode the operator chose. This is the case umask
// breaks: the create perm is masked, so without the chmod on the handle a
// 0640 file would come back 0400.
func TestWriteFile_PreservesExistingMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	old := syscall.Umask(0o277)
	t.Cleanup(func() { syscall.Umask(old) })
	if err := WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved under umask 0277", perm)
	}
	noTempLeft(t, dir)
}
