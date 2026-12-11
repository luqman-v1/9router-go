package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"9router/proxy/internal/atomicfile"
)

// configFileName is the file the gateway merges its configuration into, inside
// the isolated home the OpenCode CLI reads.
const configFileName = "opencode.json"

// toolServerName is the MCP server name the client's own tools are published
// under. The OpenCode CLI namespaces a server's tools with its name, so the
// model sees `router_client_tools_<tool>`.
const toolServerName = "router_client_tools"

// configDir is the CLI's configuration directory inside the isolated home.
func configDir(home string) string {
	return filepath.Join(home, ".config", "opencode")
}

// configPath is the file the gateway writes.
func configPath(home string) string {
	return filepath.Join(configDir(home), configFileName)
}

// gatewayConfig is the part of the configuration the gateway owns.
//
// It does three things:
//
//   - it publishes the client's own tools as an MCP server, so the agent can
//     call the tools the caller declared and nothing else;
//   - it denies every other tool, which keeps a coding agent with shell and
//     filesystem access from touching the host behind the gateway's back;
//   - it turns off the CLI's background features, which only add work and
//     state to a turn the gateway drives.
//
// The bridge endpoint is per turn, so it is written into the per-turn home
// the CLI runs in (see turn.go), never a home turns share: concurrent turns
// would race on the shared file and a CLI could read another turn's bridge.
// The CLI also ignores the mcpServers of session/new — verified against
// opencode 2.5.1 — so the config file is the only delivery that reaches it.
//
// The permission ruleset is last-match-wins, so the blanket deny comes first
// and the allow for the tool server's own actions comes after it.
func gatewayConfig(bridgeURL string) map[string]any {
	cfg := map[string]any{
		// The agent has no business updating the CLI itself.
		"update": "disable",
		// The gateway runs a fresh session per turn; the CLI's own background
		// features (automations, snapshots) only add work and state.
		"automations": false,
		"permissions": []map[string]any{
			{"action": "*", "resource": "*", "effect": "deny"},
			{"action": toolServerName + "_*", "resource": "*", "effect": "allow"},
		},
	}
	if bridgeURL != "" {
		cfg["mcp"] = map[string]any{
			"servers": map[string]any{
				toolServerName: map[string]any{
					"type": "remote",
					"url":  bridgeURL,
					// Code Mode replaces a server's tools with a program that
					// calls them, so the model never sees the tool names it
					// must call. The gateway's contract is a tool call per
					// declared tool, so the tools stay direct.
					"codemode": false,
				},
			},
		}
	}
	return cfg
}

// mergeConfig folds the gateway's configuration into the operator's own.
//
// The operator's configuration is theirs: the providers they added, the model
// they default to, their agents and their own MCP servers. The gateway only
// adds what it owns — the permission ruleset and its tool server — and never
// drops what it did not write.
//
// The permission rules are the one exception, and they are appended rather
// than replaced: the ruleset is last-match-wins, so the gateway's blanket
// deny lands after the operator's rules and the agent's own tools stay
// denied, while the allow for the client's tools is last of all.
func mergeConfig(existing, gateway map[string]any) map[string]any {
	if existing == nil {
		existing = map[string]any{}
	}
	existing = stripGatewayOwn(existing)
	out := make(map[string]any, len(existing)+len(gateway))
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range gateway {
		if k == "permissions" {
			out[k] = appendPermissions(existing["permissions"], v)
			continue
		}
		if k == "mcp" {
			out[k] = mergeMCP(existing["mcp"], v)
			continue
		}
		out[k] = v
	}
	return out
}

// mergeMCP keeps the operator's MCP servers and adds the gateway's own.
func mergeMCP(existing, gateway any) any {
	existingServers := map[string]any{}
	if m, ok := existing.(map[string]any); ok {
		if servers, ok := m["servers"].(map[string]any); ok {
			for name, cfg := range servers {
				existingServers[name] = cfg
			}
		}
	}
	gatewayServers := map[string]any{}
	if m, ok := gateway.(map[string]any); ok {
		if servers, ok := m["servers"].(map[string]any); ok {
			for name, cfg := range servers {
				gatewayServers[name] = cfg
			}
		}
	}
	for name, cfg := range gatewayServers {
		existingServers[name] = cfg
	}
	return map[string]any{"servers": existingServers}
}

// stripGatewayOwn removes what an earlier gateway write added, so merging
// again converges instead of accumulating: the permission rules the gateway
// appended last turn, and a tool-server entry an older gateway version
// published into the shared file. The operator's own rules and MCP servers
// are untouched.
func stripGatewayOwn(existing map[string]any) map[string]any {
	out := make(map[string]any, len(existing))
	for k, v := range existing {
		out[k] = v
	}
	if perms, ok := existing["permissions"].([]any); ok {
		filtered := make([]any, 0, len(perms))
		for _, rule := range perms {
			if !isGatewayRule(rule) {
				filtered = append(filtered, rule)
			}
		}
		out["permissions"] = filtered
	}
	if mcp, ok := existing["mcp"].(map[string]any); ok {
		if servers, ok := mcp["servers"].(map[string]any); ok {
			if _, stale := servers[toolServerName]; stale {
				cleaned := make(map[string]any, len(servers)-1)
				for name, cfg := range servers {
					if name != toolServerName {
						cleaned[name] = cfg
					}
				}
				mcpCopy := make(map[string]any, len(mcp))
				for k, v := range mcp {
					mcpCopy[k] = v
				}
				mcpCopy["servers"] = cleaned
				out["mcp"] = mcpCopy
			}
		}
	}
	return out
}

// isGatewayRule reports whether a permission rule is one of the two rules
// gatewayConfig appends.
func isGatewayRule(rule any) bool {
	m, ok := rule.(map[string]any)
	if !ok {
		return false
	}
	action, _ := m["action"].(string)
	resource, _ := m["resource"].(string)
	effect, _ := m["effect"].(string)
	if action == "*" && resource == "*" && effect == "deny" {
		return true
	}
	return action == toolServerName+"_*" && effect == "allow"
}

// appendPermissions appends the gateway's rules to the operator's own.
func appendPermissions(existing, gateway any) []map[string]any {
	var rules []map[string]any
	if list, ok := existing.([]any); ok {
		for _, rule := range list {
			if m, ok := rule.(map[string]any); ok {
				rules = append(rules, m)
			}
		}
	}
	if list, ok := gateway.([]any); ok {
		for _, rule := range list {
			if m, ok := rule.(map[string]any); ok {
				rules = append(rules, m)
			}
		}
		return rules
	}
	if list, ok := gateway.([]map[string]any); ok {
		return append(rules, list...)
	}
	return rules
}

// writeConfig merges the gateway's configuration into the home's
// configuration file and returns the path it wrote. bridgeURL is this turn's
// tool bridge, empty for a text-only turn.
//
// The file is written atomically: the CLI reads it while it starts, and a
// half-written file would make the CLI refuse to start.
//
// A configuration the operator wrote but the gateway cannot parse refuses
// the turn instead of being replaced: overwriting it would silently drop
// the operator's providers, agents and MCP servers.
func writeConfig(home, bridgeURL string) (string, error) {
	dir := configDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create opencode config dir: %w", err)
	}
	path := configPath(home)

	existing := map[string]any{}
	switch raw, err := os.ReadFile(path); {
	case err == nil:
		if err := json.Unmarshal(raw, &existing); err != nil {
			return "", fmt.Errorf("parse opencode config %s: %w (refusing to overwrite the operator's configuration)", path, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		// First turn in this home: nothing to merge into.
	default:
		return "", fmt.Errorf("read opencode config: %w", err)
	}
	merged := mergeConfig(existing, gatewayConfig(bridgeURL))
	raw, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal opencode config: %w", err)
	}
	if err := atomicfile.WriteFile(path, raw, 0o600); err != nil {
		return "", fmt.Errorf("write opencode config: %w", err)
	}
	return path, nil
}

// copyServiceRegistrations copies the CLI's managed-service registrations
// (service.json and its per-channel service-<channel>.json siblings) from
// the base home's state and config dirs into the turn home. That registration
// is how a spawned CLI finds the operator's already-authenticated managed
// service; without it the turn starts anonymous and lands on the free-tier
// gate even when the operator is signed in. Only the registration files
// travel — the rest of the state dir (history, locks, ptys) stays behind.
// Best effort: a registration that cannot be read or written simply leaves
// the turn anonymous, as it was before this seeding existed.
func copyServiceRegistrations(base, turn string) {
	for _, rel := range []string{
		filepath.Join(".local", "state", "opencode"),
		filepath.Join(".config", "opencode"),
	} {
		matches, _ := filepath.Glob(filepath.Join(base, rel, "service*.json"))
		for _, src := range matches {
			raw, err := os.ReadFile(src)
			if err != nil {
				continue
			}
			dst := filepath.Join(turn, rel, filepath.Base(src))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err == nil {
				_ = os.WriteFile(dst, raw, 0o600)
			}
		}
	}
}

// seedTurnHome creates a disposable home for one turn under base and seeds it
// from the operator's state in base: the configuration file (providers,
// agents, default model — writeConfig merges the gateway's rules into the
// copy) and the signed-in account state, shared by symlink where the
// platform allows so token refreshes persist in base, copied otherwise with
// the copy written back on cleanup (best effort).
//
// The returned cleanup removes the turn home; call it when the turn ends.
func seedTurnHome(base string) (string, func(), error) {
	turn, err := os.MkdirTemp(base, ".turn-*")
	if err != nil {
		return "", nil, fmt.Errorf("create opencode turn home: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(turn) }

	// Seed the operator's configuration; writeConfig merges into the copy.
	if raw, err := os.ReadFile(configPath(base)); err == nil {
		dst := configPath(turn)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err == nil {
			_ = os.WriteFile(dst, raw, 0o600)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		cleanup()
		return "", nil, fmt.Errorf("read opencode config: %w", err)
	}
	copyServiceRegistrations(base, turn)

	// Share the signed-in account state: auth tokens live under the data
	// dir. A symlink keeps refreshes landing in base; where symlinks are
	// unavailable (Windows without privilege) fall back to copying the auth
	// file in and back out.
	absBase, err := filepath.Abs(base)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("resolve opencode home: %w", err)
	}
	srcData := filepath.Join(absBase, ".local", "share", "opencode")
	copiedAuth := false
	if st, err := os.Stat(srcData); err == nil && st.IsDir() {
		dstData := filepath.Join(turn, ".local", "share", "opencode")
		_ = os.MkdirAll(filepath.Dir(dstData), 0o700)
		if err := os.Symlink(srcData, dstData); err != nil {
			if raw, err := os.ReadFile(filepath.Join(srcData, "auth.json")); err == nil {
				_ = os.MkdirAll(dstData, 0o700)
				if err := os.WriteFile(filepath.Join(dstData, "auth.json"), raw, 0o600); err == nil {
					copiedAuth = true
				}
			}
		}
	}
	if copiedAuth {
		baseAuth := filepath.Join(srcData, "auth.json")
		turnAuth := filepath.Join(turn, ".local", "share", "opencode", "auth.json")
		cleanup = func() {
			if raw, err := os.ReadFile(turnAuth); err == nil {
				_ = atomicfile.WriteFile(baseAuth, raw, 0o600)
			}
			_ = os.RemoveAll(turn)
		}
	}
	return turn, cleanup, nil
}
