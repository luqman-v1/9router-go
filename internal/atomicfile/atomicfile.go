// Package atomicfile replaces a file through a temp file in the same
// directory, so a failure anywhere before the rename leaves the previous
// content byte-for-byte intact.
//
// It is the small sibling of internal/clientconfig's write path: that one owns
// containment (os.Root, symlink refusal) and backups because a client CLI
// config is a user file reached by a path the user typed. This one owns only
// the replace, for the files the gateway writes itself — its own credentials,
// CLI secrets and synced catalog — where the path is already the gateway's and
// the property that matters is "never half a file".
//
// Prior art: CLIProxyAPI `6021aba94` (`internal/misc/credentials.go`,
// `WriteFileAtomic`), which added the same temp → sync → rename sequence to its
// auth token stores. The shape is the merged upstream contract; the Go
// implementation here is this repository's own.
package atomicfile

import (
	"9router/proxy/internal/constants"
	"9router/proxy/internal/log"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrWriteFailed reports a failed create, write, sync, chmod, close or rename.
// The target still holds its previous content: everything before the rename
// writes to the temp file, and a failed rename is all-or-nothing.
var ErrWriteFailed = errors.New("atomicfile: write failed")

// WriteFile replaces path with content.
//
// perm applies to a file that does not exist yet. An existing file keeps the
// mode it already has, so a 0640 credential does not silently become 0600 (or
// the reverse) behind the operator's back.
//
// The parent directory is created 0700 when missing, because every caller here
// writes a file that holds a credential or a secret.
//
// Rename is atomic within one filesystem on local ext4/APFS/NTFS. It is not
// atomic across NFS/SMB/FAT, and namespace atomicity is not durability — the
// temp file is synced before the rename for that reason.
func WriteFile(path string, content []byte, perm os.FileMode) error {
	if path == "" {
		return fmt.Errorf("%w: empty path", ErrWriteFailed)
	}
	if perm == 0 {
		perm = constants.FilePermKey
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%w: create %s: %w", ErrWriteFailed, dir, err)
	}
	// An existing target's mode wins over perm, and is read before the temp is
	// created so a target swapped between the two cannot change what we write.
	if fi, statErr := os.Stat(path); statErr == nil {
		perm = fi.Mode().Perm()
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("%w: stat %s: %w", ErrWriteFailed, path, statErr)
	}
	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("%w: create temp in %s: %w", ErrWriteFailed, dir, err)
	}
	tmp := f.Name()
	// Runs on every path from here, including success: after a successful
	// rename the name no longer exists and Remove reports fs.ErrNotExist.
	defer func() {
		if rmErr := os.Remove(tmp); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			// The temp holds the new credential. Name it so the operator can
			// clean it up; never log its content.
			log.Warn("atomicfile", "could not remove temp file", "path", tmp, "error", rmErr)
		}
	}()
	if err := writeTemp(f, tmp, content, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("%w: rename %s → %s: %w", ErrWriteFailed, tmp, path, err)
	}
	// Best effort, POSIX only; a no-op on Windows. A filesystem that cannot
	// sync a directory has nothing more to give, and failing the write over it
	// would turn a working save into an error.
	syncDir(dir)
	return nil
}

// writeTemp fills the temp file and closes it, so the rename moves a file whose
// bytes are on disk rather than in a page cache.
//
// The handle is the one CreateTemp returned, never a reopen by name: a name in
// a directory someone else can write is a name someone else can replace with a
// symlink between the create and the second open.
func writeTemp(f *os.File, tmp string, content []byte, perm os.FileMode) error {
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("%w: write temp %s: %w", ErrWriteFailed, tmp, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("%w: sync temp %s: %w", ErrWriteFailed, tmp, err)
	}
	// Chmod on the handle after writing: the create perm was masked by umask,
	// and the handle is not, so the file is writable while it is written and
	// carries the wanted mode once it is renamed.
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("%w: chmod temp %s: %w", ErrWriteFailed, tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%w: close temp %s: %w", ErrWriteFailed, tmp, err)
	}
	return nil
}
