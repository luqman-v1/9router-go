//go:build windows

package atomicfile

// syncDir is a no-op on Windows: opening a directory for sync fails with
// ERROR_ACCESS_DENIED there, and Windows commits the rename through
// NtSetInformationFile. Reporting that failure would be noise on every write.
func syncDir(dir string) {}
