//go:build windows

package acp

import "os/exec"

// configureProcessGroup is a no-op on Windows: there is no POSIX process
// group to detach into.
func configureProcessGroup(cmd *exec.Cmd) {}

// killProcessTree terminates the CLI process. Windows has no group signal;
// the caller's pipe closes still cut a surviving grandchild off from the
// gateway.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
