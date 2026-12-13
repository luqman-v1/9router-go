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

// gatewayAgentName is the agent the gateway's turns run under. It is
// deliberately obscure so it never collides with an agent the operator
// defined, and it is selected through default_agent in the turn home's copy
// of the configuration only — the operator's own file keeps its default.
const gatewayAgentName = "9router-gateway"

// gatewayConfig is the part of the configuration the gateway owns.
//
// It does three things:
//
//   - it publishes the client's own tools as an MCP server, so the agent can
//     call the tools the caller declared and nothing else;
//   - it defines a confined agent that denies every host-reaching tool by
//     name, which keeps a coding agent with shell and filesystem access from
//     touching the host behind the gateway's back;
//   - it turns off the CLI's background features, which only add work and
//     state to a turn the gateway drives.
//
// The bridge endpoint is per turn, so it is written into the per-turn home
// the CLI runs in (see turn.go), never a home turns share: concurrent turns
// would race on the shared file and a CLI could read another turn's bridge.
// The CLI also ignores the mcpServers of session/new — verified against
// opencode 2.5.1 — so the config file is the only delivery that reaches it.

// gatewayAgentPermissions is the confined agent's ruleset. The rules are
// appended after the agent defaults and the match is last-wins, so every
// host-reaching tool is denied by name and the tool server's allow comes
// last.
//
// There is deliberately no blanket "*" deny. Against opencode 2.5.1 a
// blanket deny (top-level or agent-scoped) also blocks the reads the CLI
// itself performs while resolving the signed-in connection, and the turn
// then falls back to the shared anonymous key whose free-tier bucket is the
// first thing to exhaust — the same model that answers when the CLI runs
// directly refuses with the free-usage limit through the gateway. Denying
// the dangerous tools by name keeps the confinement without trading away the
// operator's identity.
//
// read is the one action denied universally. A path-based rule only matches
// the name the caller supplied, which is a weaker guarantee than removing
// the tool entirely. A universal read deny removes the tool from the CLI's
// dispatch tables, so no resource name can reach it. It does not block the
// reads the CLI itself performs while resolving the signed-in connection,
// so the operator's identity survives.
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

// mergeConfig folds the gateway's configuration into the operator's own.
//
// The operator's configuration is theirs: the providers they added, the model
// they default to and their agents carry into the turn copy. The gateway
// adds what it owns — its confined agent, the default_agent selection for
// the turn home, and its tool server — and drops the operator's MCP servers
// from the copy (never from the operator's own file): a gateway turn is
// driven by API clients, and an operator MCP server with host-reaching
// tools would be callable by any of them through the model. The operator's
// top-level permission rules keep whatever they do in their own sessions;
// the gateway's confinement lives on its own agent, so it never has to
// append to (or fight) the operator's ruleset.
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

// mergeMaps overlays gateway keys on the operator's map, keeping the
// operator's other keys.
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

// mergeAgents keeps the operator's agents and adds the gateway's own.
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

// stripGatewayOwn removes what an earlier gateway write added, so merging
// again converges instead of accumulating: the confined agent and the
// default_agent selection from an earlier turn, the blanket-deny rules an
// older gateway version appended to the top level, and every MCP server
// entry (the gateway's own from an earlier turn, and the operator's, which
// never travel into a turn — see mergeConfig). The operator's own agents
// and top-level rules are untouched.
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

// isGatewayRule reports whether a top-level permission rule is one of the
// two rules an older gateway version appended.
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
//
// The merged JSON it returns is what the turn hands the CLI through
// OPENCODE_CONFIG_CONTENT (see gatewayConfigJSON): that source loads after
// the global file and after any project configuration, so a project-level
// opencode.json cannot restore a tool the gateway denied (notably read).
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

// gatewayConfigJSON is the gateway-owned part of the configuration as the CLI
// receives it through OPENCODE_CONFIG_CONTENT. Only the gateway's own keys
// travel — the operator's providers and other settings stay in the file — so
// the value stays small enough for the process environment.
func gatewayConfigJSON(bridgeURL string) ([]byte, error) {
	raw, err := json.Marshal(gatewayConfig(bridgeURL))
	if err != nil {
		return nil, fmt.Errorf("marshal gateway config: %w", err)
	}
	return raw, nil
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
