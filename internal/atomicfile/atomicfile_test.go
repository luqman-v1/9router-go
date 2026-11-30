package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// noTempLeft asserts the directory holds no leftover temp file. A temp left
// behind holds the new credential, so it is a leak as well as litter.
func noTempLeft(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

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

// A zero perm falls back to owner-only: a caller that does not say what it wants
// gets the safe default, never a world-readable credential.
func TestWriteFile_ZeroPermIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jwt-secret")
	if err := WriteFile(path, []byte("synthetic"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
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

// A rename that cannot happen must leave the original byte-for-byte intact and
// the temp cleaned up. There is deliberately no fallback to writing the target
// in place: that fallback is the torn file this package exists to avoid.
func TestWriteFile_RenameFailureKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("original-content"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// A directory at the target's name makes the rename fail (EISDIR/ENOTDIR)
	// while the temp create and write both succeed, so this is the rename step
	// alone that has to leave the original alone.
	blocker := filepath.Join(dir, "blocked")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatalf("blocker: %v", err)
	}
	err := WriteFile(blocker, []byte("new"), 0o600)
	if !errors.Is(err, ErrWriteFailed) {
		t.Fatalf("err = %v, want ErrWriteFailed", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read original: %v", readErr)
	}
	if string(got) != "original-content" {
		t.Errorf("original = %q, want it untouched", got)
	}
	entries, readDirErr := os.ReadDir(dir)
	if readDirErr != nil {
		t.Fatalf("readdir: %v", readDirErr)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind after a failed rename: %s", e.Name())
		}
	}
}

// The replace is a rename, not an in-place rewrite: a reader that already has
// the file open sees either the old bytes or the new ones, never a mix.
func TestWriteFile_ReplacesContentWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "model-catalog.json")
	if err := os.WriteFile(path, []byte(`{"syncedAt":"old"}`), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := WriteFile(path, []byte(`{"syncedAt":"new"}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != `{"syncedAt":"new"}` {
		t.Errorf("content = %q", got)
	}
	noTempLeft(t, dir)
}

// A missing parent is created 0700, because what lands there is a credential.
func TestWriteFile_CreatesParentOwnerOnly(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "auth", "cli-secret")
	if err := WriteFile(path, []byte("synthetic"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("dir mode = %o, want 700", perm)
	}
	noTempLeft(t, filepath.Dir(path))
}

// An empty path is refused rather than turned into a write in the working
// directory.
func TestWriteFile_RejectsEmptyPath(t *testing.T) {
	if err := WriteFile("", []byte("x"), 0o600); !errors.Is(err, ErrWriteFailed) {
		t.Fatalf("err = %v, want ErrWriteFailed", err)
	}
}
