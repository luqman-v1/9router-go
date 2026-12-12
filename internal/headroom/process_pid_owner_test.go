package headroom

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"9router/proxy/internal/proc"
)

// A bare pid file is what an older build of StartHeadroomProxy wrote, and what
// a recycled PID wears: the number is alive, but nothing ties it to the proxy.
// GetManagedPid must not report it as managed, and the stale file must go.
func TestGetManagedPidRejectsBareNumberClaim(t *testing.T) {
	dataDir := t.TempDir()
	pid := liveProxyClaimPID(t)
	writeProxyPidFile(t, dataDir, strconv.Itoa(pid))

	if got := GetManagedPid(dataDir); got != 0 {
		t.Fatalf("GetManagedPid() = %d for a bare-number pid file naming live pid %d, want 0", got, pid)
	}
	if _, err := os.Stat(pidFile(dataDir)); !os.IsNotExist(err) {
		t.Errorf("unverifiable pid file still present after the lookup (err=%v)", err)
	}
}

// The defect in one line: stop (or a dashboard restart) must terminate the
// recorded process only when it is still the proxy. A live PID with a bare
// claim is a stranger wearing a recycled number, and signalling it kills an
// unrelated program.
func TestStopHeadroomProxyDoesNotSignalRecycledPID(t *testing.T) {
	dataDir := t.TempDir()
	pid := liveProxyClaimPID(t)
	writeProxyPidFile(t, dataDir, strconv.Itoa(pid))

	res, err := StopHeadroomProxy(dataDir)
	if err != nil {
		t.Fatalf("StopHeadroomProxy: %v", err)
	}
	if res.Stopped {
		t.Fatalf("StopHeadroomProxy reported Stopped for a recycled pid %d", pid)
	}
	if proc.Alive(pid) == false {
		t.Fatalf("pid %d was signalled by stop: the stranger is dead", pid)
	}
}

// A recorded image that the live process does not run is equally foreign: the
// claim names a path this pid is not.
func TestGetManagedPidRejectsForeignExecutable(t *testing.T) {
	dataDir := t.TempDir()
	pid := liveProxyClaimPID(t)
	imposter := filepath.Join(t.TempDir(), "not-the-proxy")
	writeProxyPidFile(t, dataDir, strconv.Itoa(pid)+" "+imposter)

	if got := GetManagedPid(dataDir); got != 0 {
		t.Fatalf("GetManagedPid() = %d for pid %d running a different executable, want 0", got, pid)
	}
}

// The positive control: a claim whose recorded image the live process really
// runs is managed, and stop still reaches it.
func TestStopHeadroomProxyStopsVerifiedProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("spawns the test binary as the proxy stand-in")
	}
	dataDir := t.TempDir()
	pid := liveProxyClaimPID(t)
	exe, err := proc.Executable(pid)
	if err != nil {
		t.Fatalf("proc.Executable(%d): %v", pid, err)
	}
	writeProxyPidFile(t, dataDir, strconv.Itoa(pid)+" "+exe)

	if got := GetManagedPid(dataDir); got != pid {
		t.Fatalf("GetManagedPid() = %d, want the verified pid %d", got, pid)
	}
	res, err := StopHeadroomProxy(dataDir)
	if err != nil {
		t.Fatalf("StopHeadroomProxy: %v", err)
	}
	if !res.Stopped || res.PID != pid {
		t.Fatalf("StopHeadroomProxy() = %+v, want Stopped for pid %d", res, pid)
	}
}

func TestParseProxyClaim(t *testing.T) {
	self := filepath.Join(string(os.PathSeparator), "usr", "local", "bin", "headroom")
	tests := []struct {
		name string
		raw  string
		pid  int
		exe  string
	}{
		{"pid with its executable verifies", "20130 " + self + "\n", 20130, self},
		{"bare pid parses without an identity", "20130\n", 20130, ""},
		{"missing file is not a claim", "", 0, ""},
		{"malformed pid is not a claim", "not-a-pid\n", 0, ""},
		{"zero is not a claim", "0 " + self, 0, ""},
		{"negative pid is not a claim", "-1 " + self, 0, ""},
		{"windows Program Files path with spaces", "20130 C:\\Program Files\\headroom\\headroom.exe\r\n", 20130, `C:\Program Files\headroom\headroom.exe`},
		{"posix path with spaces", "20130 /Users/Alice Smith/bin/headroom\n", 20130, "/Users/Alice Smith/bin/headroom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseProxyClaim(tt.raw)
			if got.pid != tt.pid || got.exePath != tt.exe {
				t.Fatalf("parseProxyClaim(%q) = %+v, want {%d %s}", tt.raw, got, tt.pid, tt.exe)
			}
		})
	}
}

// writeProxyPidFile writes the pid file the way the on-disk claim looks,
// without going through writePid, so the test pins the parser and the stop
// path rather than this build's writer.
func writeProxyPidFile(t *testing.T, dataDir, content string) {
	t.Helper()
	if err := os.MkdirAll(headroomDir(dataDir), 0o700); err != nil {
		t.Fatalf("create headroom dir: %v", err)
	}
	if err := os.WriteFile(pidFile(dataDir), []byte(content), 0o600); err != nil {
		t.Fatalf("write pid file: %v", err)
	}
}

// liveProxyClaimPID starts a process that stays alive for the duration of the
// test, so liveness checks have a real positive.
func liveProxyClaimPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHeadroomPIDClaimHelper")
	cmd.Env = append(os.Environ(), "HEADROOM_PID_CLAIM_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd.Process.Pid
}

// TestHeadroomPIDClaimHelper is the payload liveProxyClaimPID spawns; it only
// sleeps when the environment marker says it is the helper.
func TestHeadroomPIDClaimHelper(t *testing.T) {
	if os.Getenv("HEADROOM_PID_CLAIM_HELPER") != "1" {
		t.Skip("helper payload, only meaningful as a spawned child")
	}
	time.Sleep(30 * time.Second)
}
