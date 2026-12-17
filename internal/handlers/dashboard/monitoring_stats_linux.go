//go:build linux

package dashboard

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Linux host reads for the system block of GET /api/monitoring. Everything
// comes from /proc or statfs: no cgo, no exec of df.

// systemSnapshot reads the host numbers. Free memory is Linux MemAvailable —
// free plus reclaimable cache — because a plain "free" figure makes RAM look
// nearly full on any busy VPS. A read that fails leaves its field zero rather
// than failing the whole summary.
func systemSnapshot() *monitoringSystem {
	s := &monitoringSystem{
		CPUModel:     linuxCPUModel(),
		CPUCores:     runtime.NumCPU(),
		Load:         linuxLoadAvg(),
		UptimeSec:    linuxHostUptimeSec(),
		OS:           runtime.GOOS + " " + runtime.GOARCH,
		AppUptimeSec: int64(time.Since(processStart).Seconds()),
	}
	s.Hostname, _ = os.Hostname()
	s.MemTotalBytes, s.MemFreeBytes = linuxMemInfo()
	s.Disk = linuxDiskUsage("/")
	return s
}

// linuxMemInfo returns (total, MemAvailable) in bytes from /proc/meminfo.
func linuxMemInfo() (uint64, uint64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	var total, avail uint64
	for _, line := range strings.Split(string(data), "\n") {
		kB, ok := meminfoKB(line)
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			total = kB
		case strings.HasPrefix(line, "MemAvailable:"):
			avail = kB
		}
	}
	return total, avail
}

// meminfoKB parses one "/proc/meminfo" line's numeric field (reported in kB).
func meminfoKB(line string) (uint64, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0, false
	}
	kB, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return kB * 1024, true
}

// linuxLoadAvg returns the 1/5/15-minute load averages from /proc/loadavg.
func linuxLoadAvg() [3]float64 {
	var out [3]float64
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return out
	}
	fields := strings.Fields(string(data))
	for i := 0; i < 3 && i < len(fields); i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err == nil {
			out[i] = v
		}
	}
	return out
}

// linuxHostUptimeSec returns the host's uptime in whole seconds.
func linuxHostUptimeSec() int64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return int64(sec)
}

// linuxCPUModel returns the first CPU's model name with runs of whitespace
// collapsed, the way Pro normalises it.
func linuxCPUModel() string {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "model name") {
			continue
		}
		if _, value, ok := strings.Cut(line, ":"); ok {
			return strings.Join(strings.Fields(value), " ")
		}
	}
	return ""
}

// linuxDiskUsage stats the filesystem holding path.
func linuxDiskUsage(path string) *monitoringDisk {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	return &monitoringDisk{
		TotalBytes: total,
		UsedBytes:  total - free,
		AvailBytes: st.Bavail * bsize,
	}
}
