package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"9router/proxy/internal/proc"
)

// Flag names and the environment marker shared by the CLI, the child argument
// filter, and the tests.
const (
	// BackgroundName is the CLI flag name (urfave/cli rejects a leading dash).
	BackgroundName = "background"
	// BackgroundFlag is the long form as it appears in argv.
	BackgroundFlag = "--" + BackgroundName
	// BackgroundAlias is the short form as it appears in argv.
	BackgroundAlias = "-d"
	// EnvBackground marks a process started as a background daemon.
	EnvBackground = "9ROUTER_BACKGROUND"
)

// HealthPath is the endpoint Start polls; it is public and answers without a
// session or API key.
const HealthPath = "/health"

// IsBackgroundProcess reports whether this process was spawned as a daemon.
func IsBackgroundProcess() bool {
	return os.Getenv(EnvBackground) == "1"
}

var healthClient = &http.Client{Timeout: 2 * time.Second}

func waitHealthy(url string, pid int) error {
	deadline := time.Now().Add(StartupTimeout)
	target := strings.TrimSuffix(url, "/") + HealthPath

	for {
		if !proc.Alive(pid) {
			return fmt.Errorf("daemon.Start: process %d exited before becoming ready — see %s", pid, LogPath())
		}
		if Healthy(url) {
			return nil
		}
		if bindFailureSeen() {
			return fmt.Errorf("daemon.Start: the daemon could not bind its port — see %s", LogPath())
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("daemon.Start: no response from %s within %s — see %s", target, StartupTimeout, LogPath())
		}
		time.Sleep(150 * time.Millisecond)
	}
}

const startupLogScanBytes int64 = 32 << 10

var bindFailureMarkers = [][]byte{
	[]byte("bind: Only one usage of each socket address"),
	[]byte("address already in use"),
}

func bindFailureSeen() bool {
	f, err := os.Open(LogPath())
	if err != nil {
		return false
	}
	defer f.Close()

	size, err := logSize()
	if err != nil {
		return false
	}
	offset := size - startupLogScanBytes
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false
	}
	chunk := make([]byte, size-offset)
	if _, err := io.ReadFull(f, chunk); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	for _, marker := range bindFailureMarkers {
		if bytes.Contains(chunk, marker) {
			return true
		}
	}
	return false
}

func probeHealthy(url string) bool {
	resp, err := healthClient.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// BindFailureLogged reports whether the run log carries a failed-listen
// marker.
//
// waitHealthy uses the same scan to turn a dead child into one clear error;
// doctor uses it to explain a start that failed before the CLI could report
// anything, from a process that has already exited.
func BindFailureLogged() bool { return bindFailureSeen() }

// Healthy reports whether the gateway at baseURL answers /health with 200.
//
// baseURL is the dashboard root, not the health URL: the path is appended
// here so every caller probes the same address waitHealthy polls.
func Healthy(baseURL string) bool {
	return probeHealthy(strings.TrimSuffix(baseURL, "/") + HealthPath)
}
