//go:build !windows

package log

import "os"

// fileMu serializes rotation attempts for the process-wide sink.
func renameAppLog(path, archive string) bool {
	_, err := os.Lstat(archive)
	return os.IsNotExist(err) && os.Rename(path, archive) == nil
}

func openAppLogWriter(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}
