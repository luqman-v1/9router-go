package tunnel

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"9router/proxy/internal/atomicfile"
)

func pidFilePath() string { return filepath.Join(tunnelDir(), "cloudflared.pid") }

// SavePID records the child's PID. The expectedPid guard on clear is what
// stops a stale disable from deleting a newer tunnel's PID file.
func SavePID(pid int) error {
	if err := ensureTunnelDir(); err != nil {
		return fmt.Errorf("tunnel.SavePID: create dir: %w", err)
	}
	if err := atomicfile.WriteFile(pidFilePath(), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return fmt.Errorf("tunnel.SavePID: write: %w", err)
	}
	return nil
}

// LoadPID returns the recorded PID, or 0 when there is none.
func LoadPID() int {
	data, err := os.ReadFile(pidFilePath())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		return 0
	}
	return pid
}

// ClearPID removes the PID file. When expectedPID is non-zero the file is only
// removed if it still names that process, so a disable racing a fresh enable
// cannot orphan the new tunnel's record.
func ClearPID(expectedPID int) error {
	data, err := os.ReadFile(pidFilePath())
	if err != nil {
		return nil // nothing to clear
	}
	if expectedPID != 0 {
		if pid, convErr := strconv.Atoi(string(data)); convErr == nil && pid != expectedPID {
			return nil
		}
	}
	if err := os.Remove(pidFilePath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("tunnel.ClearPID: remove: %w", err)
	}
	return nil
}
