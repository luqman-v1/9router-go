//go:build freebsd || netbsd || openbsd || dragonfly

package proc

import (
	"fmt"
	"strconv"
	"syscall"
)

func executablePath(pid int) (string, error) {
	// The value is a NUL-terminated char array, so a raw string can carry a
	// trailing NUL that never compares equal to SelfExecutable's.
	buf, err := syscall.Sysctl("kern.proc.pathname." + strconv.Itoa(pid))
	if err != nil {
		return "", fmt.Errorf("sysctl kern.proc.pathname.%d: %w", pid, err)
	}
	return trimNUL(buf), nil
}

func trimNUL(s string) string {
	for i := range len(s) {
		if s[i] == 0 {
			return s[:i]
		}
	}
	return s
}
