//go:build darwin

package proc

import (
	"bytes"
	"fmt"

	"golang.org/x/sys/unix"
)

// kern.procargs2 returns argc followed by the executable path for the PID.
// Access failures must remain failures: a caller must never verify another PID
// using the current process's executable path.
func executablePath(pid int) (string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", fmt.Errorf("sysctl kern.procargs2 for pid %d: %w", pid, err)
	}
	if len(raw) <= 4 {
		return "", fmt.Errorf("sysctl kern.procargs2 for pid %d: missing executable path", pid)
	}
	path := raw[4:]
	end := bytes.IndexByte(path, 0)
	if end <= 0 {
		return "", fmt.Errorf("sysctl kern.procargs2 for pid %d: invalid executable path", pid)
	}
	return string(path[:end]), nil
}
