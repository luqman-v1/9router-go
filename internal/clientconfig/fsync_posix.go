//go:build !windows

package clientconfig

import (
	"errors"
	"syscall"

	"9router/proxy/internal/log"
)

func fsyncDir(r rootFS, dir string) {
	f, err := r.Open(dir)
	if err != nil {
		log.Warn("clientconfig", "could not open directory for sync", "dir", dir, "error", err)
		return
	}
	defer func() { _ = f.Close() }()
	if err := f.Sync(); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) ||
			errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.EPERM) {
			return // this filesystem cannot sync a directory; nothing to do
		}
		log.Warn("clientconfig", "directory sync failed", "dir", dir, "error", err)
	}
}
