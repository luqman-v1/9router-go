//go:build windows

package proc

import (
	"errors"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const stillActive = 259

// ErrStopUnsupported reports that this platform has no graceful-stop signal.
// Windows has no SIGTERM and os.Process.Signal(syscall.SIGTERM) fails with
// "not supported by windows", so Terminate escalates straight to a kill.
var ErrStopUnsupported = errors.New("proc: graceful stop unsupported on this platform")

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)

	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == stillActive
}

func requestStop(int) error {
	return ErrStopUnsupported
}

func forceKill(pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.TerminateProcess(handle, 1)
}

func resolveLink(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func waitExit(pid int, waitMS int) bool {
	deadline := time.Now().Add(time.Duration(waitMS) * time.Millisecond)
	for {
		if !pidAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}
