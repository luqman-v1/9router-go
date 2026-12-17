package log

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Direct Win32 calls bypass os.OpenFile's extended-length path handling.
func appLogWindowsPath(path string) string {
	path = filepath.FromSlash(path)
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil || len(abs) < 248 {
		return path
	}
	if unc, ok := strings.CutPrefix(abs, `\\`); ok {
		return `\\?\UNC\` + unc
	}
	return `\\?\` + abs
}

// Unlike os.Rename, MoveFileEx without REPLACE_EXISTING cannot overwrite an archive.
func renameAppLog(path, archive string) bool {
	from, err := windows.UTF16PtrFromString(appLogWindowsPath(path))
	if err != nil {
		return false
	}
	to, err := windows.UTF16PtrFromString(appLogWindowsPath(archive))
	return err == nil && windows.MoveFileEx(from, to, 0) == nil
}

func openAppLogWriter(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(appLogWindowsPath(path))
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	// Match os.O_APPEND, but let rotation rename the file while the writer stays open.
	const access = windows.FILE_GENERIC_WRITE &^ windows.FILE_WRITE_DATA
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, access, share, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
