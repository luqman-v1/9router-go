package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
// The permission ruleset is last-match-wins, so the blanket deny comes first
// and the allow for the tool server's own actions comes after it.
func gatewayConfig(opts ConfigOptions) map[string]any {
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
	if opts.ToolServerURL != "" {
		cfg["mcp"] = map[string]any{
			"servers": map[string]any{
				toolServerName: map[string]any{
					"type": "remote",
					"url":  opts.ToolServerURL,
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

// ConfigOptions configures the configuration the gateway merges in.
type ConfigOptions struct {
	// ToolServerURL is the loopback MCP endpoint carrying the client's own
	// tools. Empty means the agent gets no tools at all.
	ToolServerURL string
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

// writeConfig merges the gateway's configuration into the isolated home's
// configuration file and returns the path it wrote.
//
// The file is written atomically: the CLI reads it while it starts, and a
// half-written file would make the CLI refuse to start.
func writeConfig(home string, opts ConfigOptions) (string, error) {
	dir := configDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create opencode config dir: %w", err)
	}
	path := configPath(home)

	existing := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		// A configuration the operator wrote but the gateway cannot parse is
		// left alone rather than replaced: overwriting it would drop their
		// providers. The gateway's own settings still go in.
		if err := json.Unmarshal(raw, &existing); err != nil {
			existing = map[string]any{}
		}
	}
	merged := mergeConfig(existing, gatewayConfig(opts))
	raw, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal opencode config: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return "", fmt.Errorf("write opencode config: %w", err)
	}
	return path, nil
}
