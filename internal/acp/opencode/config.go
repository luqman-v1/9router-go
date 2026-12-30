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

const configFileName = "opencode.json"

const toolServerName = "router_client_tools"

func configDir(home string) string {
	return filepath.Join(home, ".config", "opencode")
}

func configPath(home string) string {
	return filepath.Join(configDir(home), configFileName)
}

const gatewayAgentName = "9router-gateway"

func gatewayAgentPermissions() []map[string]any {
	rules := []map[string]any{
		{"action": "shell", "resource": "*", "effect": "deny"},
		{"action": "edit", "resource": "*", "effect": "deny"},
		{"action": "glob", "resource": "*", "effect": "deny"},
		{"action": "grep", "resource": "*", "effect": "deny"},
		{"action": "webfetch", "resource": "*", "effect": "deny"},
		{"action": "websearch", "resource": "*", "effect": "deny"},
		{"action": "subagent", "resource": "*", "effect": "deny"},
		{"action": "browser", "resource": "*", "effect": "deny"},
		{"action": "question", "resource": "*", "effect": "deny"},
		{"action": "skill", "resource": "*", "effect": "deny"},
		{"action": "external_directory", "resource": "*", "effect": "deny"},
		// read is denied universally — see above. A later "allow" for read
		// would restore dispatch, so no allow for read may appear here.
		{"action": "read", "resource": "*", "effect": "deny"},
		{"action": toolServerName + "_*", "resource": "*", "effect": "allow"},
	}
	return rules
}

func gatewayConfig(bridgeURL string) map[string]any {
	cfg := map[string]any{
		// The agent has no business updating the CLI itself.
		"update": "disable",
		// Turn off the CLI features that reach state outside the turn, so a
		// gateway turn stays confined to its requested tools. Disabled here, in
		// the highest priority document, so a project config cannot turn them
		// back on.
		"experimental": map[string]any{
			"sqlite_fts":      false,
			"machines":        false,
			"home_memory":     false,
			"project_overlay": false,
		},
		// The gateway runs a fresh session per turn; the CLI's own background
		// features (automations, snapshots) only add work and state.
		"automations": false,
		// The confined agent, selected as the session mode through
		// default_agent. Agent-scoped (opencode 2.5.1 reads agents.<name>),
		// so the operator's own agents and defaults are untouched.
		"agents": map[string]any{
			gatewayAgentName: map[string]any{
				"mode":        "primary",
				"permissions": gatewayAgentPermissions(),
			},
		},
		"default_agent": gatewayAgentName,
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
		if k == "agents" {
			out[k] = mergeAgents(existing["agents"], v)
			continue
		}
		if k == "experimental" {
			// Merge rather than replace: the gateway disables a few flags, the
			// operator's other experimental settings travel unchanged.
			out[k] = mergeMaps(existing["experimental"], v)
			continue
		}
		// "mcp" is set wholesale: stripGatewayOwn already removed the
		// operator's servers, so what lands here is only the gateway's own
		// tool bridge (and nothing at all for a text-only turn).
		out[k] = v
	}
	return out
}

func mergeMaps(existing, gateway any) any {
	out := map[string]any{}
	if m, ok := existing.(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	if m, ok := gateway.(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func mergeAgents(existing, gateway any) any {
	agents := map[string]any{}
	if m, ok := existing.(map[string]any); ok {
		for name, def := range m {
			agents[name] = def
		}
	}
	if m, ok := gateway.(map[string]any); ok {
		for name, def := range m {
			agents[name] = def
		}
	}
	return agents
}

func stripGatewayOwn(existing map[string]any) map[string]any {
	out := make(map[string]any, len(existing))
	for k, v := range existing {
		out[k] = v
	}
	if agents, ok := existing["agents"].(map[string]any); ok {
		if _, stale := agents[gatewayAgentName]; stale {
			cleaned := make(map[string]any, len(agents))
			for name, def := range agents {
				if name != gatewayAgentName {
					cleaned[name] = def
				}
			}
			out["agents"] = cleaned
		}
	}
	if def, ok := existing["default_agent"].(string); ok && def == gatewayAgentName {
		delete(out, "default_agent")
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
	// The operator's MCP servers do not travel into a turn. They stay in the
	// operator's own configuration file untouched, but a gateway turn runs
	// in a disposable copy driven by gateway API clients: an operator MCP
	// server with host-reaching tools (a process runner, a filesystem
	// server) would let any client prompt the model into calling it,
	// bypassing the confined agent's deny-by-name ruleset — MCP tool
	// actions are not in that list, and a blanket deny that would cover
	// them breaks the CLI's identity resolution. The turn's only tool
	// server is the gateway's bridge, published by gatewayConfig.
	delete(out, "mcp")
	return out
}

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

func writeConfig(home, bridgeURL string) (string, []byte, error) {
	dir := configDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create opencode config dir: %w", err)
	}
	path := configPath(home)

	existing := map[string]any{}
	switch raw, err := os.ReadFile(path); {
	case err == nil:
		if err := json.Unmarshal(raw, &existing); err != nil {
			return "", nil, fmt.Errorf("parse opencode config %s: %w (refusing to overwrite the operator's configuration)", path, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		// First turn in this home: nothing to merge into.
	default:
		return "", nil, fmt.Errorf("read opencode config: %w", err)
	}
	merged := mergeConfig(existing, gatewayConfig(bridgeURL))
	raw, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", nil, fmt.Errorf("marshal opencode config: %w", err)
	}
	if err := atomicfile.WriteFile(path, raw, 0o600); err != nil {
		return "", nil, fmt.Errorf("write opencode config: %w", err)
	}
	return path, raw, nil
}

func gatewayConfigJSON(bridgeURL string) ([]byte, error) {
	raw, err := json.Marshal(gatewayConfig(bridgeURL))
	if err != nil {
		return nil, fmt.Errorf("marshal gateway config: %w", err)
	}
	return raw, nil
}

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
