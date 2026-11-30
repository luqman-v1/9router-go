//go:build !windows

package atomicfile

import (
	"9router/proxy/internal/log"
	"errors"
	"os"
	"syscall"
)

// syncDir flushes the directory entry the rename just changed, so a power loss
// after a successful write cannot lose the name.
//
// Best effort: a filesystem that reports ENOTSUP/EINVAL for a directory sync
// has nothing more to give. A real I/O error is a dying disk and is logged.
func syncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		log.Warn("atomicfile", "could not open directory for sync", "dir", dir, "error", err)
		return
	}
	defer func() { _ = f.Close() }()
	if err := f.Sync(); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) ||
			errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.EPERM) {
			return // this filesystem cannot sync a directory; nothing to do
		}
		log.Warn("atomicfile", "directory sync failed", "dir", dir, "error", err)
	}
}
