//go:build windows

package executor

import (
	"os"

	"golang.org/x/sys/windows"
)

func terminalSize(f *os.File) (width, height int, err error) {
	var handle windows.Handle
	if f.Fd() != ^uintptr(0) {
		handle = windows.Handle(f.Fd())
	} else {
		return 0, 0, windows.ERROR_INVALID_HANDLE
	}
	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(handle, &info); err != nil {
		return 0, 0, err
	}
	width = int(info.Window.Right - info.Window.Left + 1)
	height = int(info.Window.Bottom - info.Window.Top + 1)
	return width, height, nil
}

func isTerminal(f *os.File) bool {
	if f == nil || f.Fd() == ^uintptr(0) {
		return false
	}
	handle := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(handle, &mode); err != nil {
		return false
	}
	// A redirected handle still reports a console mode; comparing against the
	// process's own stdout tells the two apart.
	if out, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && out != 0 && out == handle {
		return false
	}
	return true
}
