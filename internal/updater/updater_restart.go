package updater

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"9router/proxy/internal/daemon"
	"9router/proxy/internal/log"
	"9router/proxy/internal/shutdown"
)

func resolveSelfExecutable() (string, error) {
	execPath, err := selfExecutable()
	if err != nil {
		return "", fmt.Errorf("locate binary: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		return "", fmt.Errorf("resolve symlink: %w", err)
	}
	return resolved, nil
}

// RestartSupported reports whether RestartSelf can find the binary it would
// re-exec. A caller uses it to refuse a restart it cannot deliver instead of
// answering as if one were under way.
func RestartSupported() error {
	_, err := resolveSelfExecutable()
	return err
}

// RestartSelf replaces this process with a fresh one running the updated
// binary.
//
// The replacement is spawned from the after-stop hook rather than here: this
// process still holds the listening socket, and a child that starts a moment
// earlier races it for the port. main runs the hook once fxApp.Stop has closed
// the listener, so the new process always finds the port free.
func RestartSelf() {
	execPath, err := resolveSelfExecutable()
	if err != nil {
		log.Error("updater", "restart self failed", "error", err)
		return
	}

	spawn := func() {
		//nolint:noctx // the child must outlive this process and its context; a
		// cancelled parent context would kill the process being restarted.
		cmd := exec.Command(execPath, restartArgs()...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Stdin = os.Stdin
		cmd.Env = os.Environ()

		if err := cmd.Start(); err != nil {
			log.Error("updater", "spawn updated process failed", "error", err)
			os.Exit(1)
		}

		log.Info("updater", "replacement process started, old instance exiting", "pid", cmd.Process.Pid)
		// Release the handle so the child is never killed with this process
		// (Windows job control) and does not stay a zombie on POSIX.
		_ = cmd.Process.Release()
		os.Exit(0)
	}

	shutdown.RestartAfterStop(spawn)
}

var restartSelf = RestartSelf

func restartArgs() []string {
	out := make([]string, 0, len(os.Args))
	for _, a := range os.Args[1:] {
		if a == daemon.BackgroundFlag || a == daemon.BackgroundAlias ||
			strings.HasPrefix(a, daemon.BackgroundFlag+"=") ||
			strings.HasPrefix(a, daemon.BackgroundAlias+"=") {
			continue
		}
		out = append(out, a)
	}
	return out
}
