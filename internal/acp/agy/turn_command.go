package agy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func resolveBinary(binary string) (string, error) {
	if binary == "" {
		binary = os.Getenv("AGY_PATH")
	}
	if binary != "" {
		if _, err := os.Stat(binary); err == nil {
			return binary, nil
		}
		return "", fmt.Errorf("%w: %s", ErrBinary, binary)
	}
	p, err := exec.LookPath("agy")
	if err != nil {
		return "", ErrBinary
	}
	return p, nil
}

func buildCommand(ctx context.Context, bin string, dir *AccountDir, opts TurnOptions) *exec.Cmd {
	home := dir.Root
	geminiDir := filepath.Join(home, ".gemini")
	args := []string{
		"acp",
		"--gemini-dir", geminiDir,
		"--app-data-dir", "antigravity-cli",
	}
	if strings.EqualFold(opts.PermissionMode, "accept-edits") || strings.EqualFold(opts.PermissionMode, "auto") ||
		strings.EqualFold(opts.PermissionMode, "bypass") {
		args = append(args, "--dangerously-skip-permissions")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	env := os.Environ()
	// Strip overridden isolation vars (including case-variant keys on Windows)
	// plus ambient credentials before appending the account-scoped overrides.
	for _, k := range []string{
		"HOME", "USERPROFILE", "SSH_CONNECTION",
		"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
		"BROWSER", "AGY_CLI_DISABLE_AUTO_UPDATE",
		"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "ANTIGRAVITY_APP_DATA_DIR",
	} {
		env = removeEnv(env, k)
	}
	// Force file-backed token storage and isolate all cross-contaminating vars.
	env = append(env,
		"HOME="+home,
		"USERPROFILE="+home,
		"SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22",
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"BROWSER="+filepath.Join(os.TempDir(), "false"),
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
	)
	env = append(env, opts.ExtraEnv...)
	cmd.Env = env

	return cmd
}

func envKeyMatches(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func removeEnv(env []string, key string) []string {
	out := env[:0]
	for _, e := range env {
		if k, _, ok := strings.Cut(e, "="); ok && envKeyMatches(k, key) {
			continue
		}
		out = append(out, e)
	}
	return out
}
