//go:build !windows

package acp

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup puts the CLI in its own process group, so terminating
// a turn takes the processes it spawned (shells, language servers) with it
// instead of leaving grandchildren behind.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessTree terminates the CLI's whole process group, falling back to
// the process itself when the group is already gone.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		_ = cmd.Process.Kill()
	}
}
