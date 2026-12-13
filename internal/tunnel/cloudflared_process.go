package tunnel

import (
	"os"
)

// Kill terminates the recorded cloudflared and any other instance bound to
// port. The port sweep matters because a tunnel started by the upstream Node
// binary, or by an earlier run of this one that lost its PID file, would
// otherwise keep holding the port and the origin.
func Kill(port int) {
	pid := LoadPID()
	if pid > 0 {
		killProcess(pid)
		_ = ClearPID(pid)
	}
	if killByPortFn != nil {
		killByPortFn(port)
	}
}

// IsRunning reports whether the recorded cloudflared is still alive. A PID file
// with no live process means the tunnel died without cleaning up, which is the
// case the watchdog exists to repair.
func IsRunning() bool {
	return processAlive(LoadPID())
}

// killProcess terminates one PID. It is best-effort by design: the caller is
// usually a disable or a restart, and neither should fail because the process
// had already exited.
func killProcess(pid int) {
	if pid <= 0 {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = proc.Kill()
}
