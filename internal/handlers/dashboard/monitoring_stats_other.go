//go:build !linux

package dashboard

import (
	"os"
	"runtime"
	"time"
)

// Non-Linux fallback for the system block of GET /api/monitoring: the /proc
// and statfs reads above are Linux-only, so a portable build reports the
// fields it can answer honestly (cores, platform, app uptime) and leaves the
// rest zero rather than inventing numbers.
func systemSnapshot() *monitoringSystem {
	s := &monitoringSystem{
		CPUCores:     runtime.NumCPU(),
		OS:           runtime.GOOS + " " + runtime.GOARCH,
		AppUptimeSec: int64(time.Since(processStart).Seconds()),
	}
	s.Hostname, _ = os.Hostname()
	return s
}
