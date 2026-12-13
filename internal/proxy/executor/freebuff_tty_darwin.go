//go:build darwin

package executor

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTerminal reports whether the file handle is a terminal. Darwin spells the
// ioctl TIOCGETA, not TCGETS.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}

// terminalSize returns the terminal dimensions of the handle behind f.
func terminalSize(f *os.File) (width, height int, err error) {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return int(ws.Col), int(ws.Row), nil
}
