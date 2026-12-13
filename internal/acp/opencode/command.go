package opencode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"9router/proxy/internal/acp"
)

// resolveBinary finds the opencode executable. An explicit path wins, then
// OPENCODE_PATH, then the PATH.
func resolveBinary(binary string) (string, error) {
	if binary == "" {
		binary = os.Getenv("OPENCODE_PATH")
	}
	if binary != "" {
		if _, err := os.Stat(binary); err == nil {
			return binary, nil
		}
		return "", fmt.Errorf("%w: %s", ErrBinary, binary)
	}
	p, err := exec.LookPath("opencode")
	if err != nil {
		return "", ErrBinary
	}
	return p, nil
}

// buildCommand builds the CLI invocation. The child runs on the caller's
// context, so a cancelled turn takes the process with it.
func buildCommand(ctx context.Context, bin, home string, opts TurnOptions) *exec.Cmd {
	workDir := opts.WorkDir
	if workDir == "" {
		workDir = home
	}
	cmd := exec.CommandContext(ctx, bin, "acp")
	cmd.Dir = workDir

	env := os.Environ()
	// Strip the isolation variables (including case-variant keys on Windows)
	// before appending the account-scoped overrides, so the ambient values
	// cannot win.
	for _, k := range []string{
		"HOME", "USERPROFILE",
		"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
		"OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_DIR",
		"OPENCODE_CONFIG_PROJECT_DISABLE",
		"OPENCODE_API_KEY", "OPENCODE_BIN_PATH", "OPENCODE_PRINT_LOGS",
	} {
		env = removeEnv(env, k)
	}
	env = append(env,
		"HOME="+home,
		"USERPROFILE="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		// The CLI updates itself in the background; a gateway-spawned worker
		// must not rewrite its own binary underneath a live turn.
		"OPENCODE_DISABLE_AUTOUPDATE=true",
		// A project-level opencode.json could re-add MCP servers or relax the
		// agent's rules, and the CLI merges MCP servers across documents
		// instead of letting a higher document remove one. Disable project
		// config discovery for the turn: the gateway's own config file and
		// OPENCODE_CONFIG_CONTENT carry everything the turn needs.
		"OPENCODE_CONFIG_PROJECT_DISABLE=true",
	)
	// The merged configuration travels as the highest-priority source the
	// gateway controls. A project-level config loads below it, so it cannot
	// re-enable a tool the gateway denied.
	if len(opts.ConfigContent) > 0 {
		env = append(env, "OPENCODE_CONFIG_CONTENT="+string(opts.ConfigContent))
	}
	if opts.APIKey != "" {
		env = append(env, "OPENCODE_API_KEY="+opts.APIKey)
	}
	// A connection-resolved proxy replaces the ambient one: the HTTP lanes
	// dial through the pool, and this subprocess must leave by the same
	// egress or a free-tier refusal cannot be walked to the next proxy.
	// Loopback bypasses it (see acp.ProxyEnv) so the tool bridge stays
	// reachable. With no connection proxy the ambient environment is
	// inherited unchanged, as before.
	if opts.ProxyURL != "" {
		for _, k := range []string{
			"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy",
			"ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy",
		} {
			env = removeEnv(env, k)
		}
		env = append(env, acp.ProxyEnv(opts.ProxyURL)...)
	}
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
