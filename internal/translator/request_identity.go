package translator

import (
	json "encoding/json/v2"
	"strings"
)

const claudeIdentityBanner = "You are Claude Code"

func isClaudeIdentityBanner(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(strings.ToLower(s), strings.ToLower(claudeIdentityBanner))
}

func dropClaudeIdentitySystemBlock(system any) any {
	switch s := system.(type) {
	case string:
		if isClaudeIdentityBanner(s) {
			// Cut the banner paragraph only. Returning "" here would also cut
			// whatever was appended after it — a system turn lifted out of the
			// middle of the history lands in this same string — and silently
			// losing that reminder is the failure this lane exists to prevent.
			if i := strings.Index(s, "\n"); i >= 0 {
				return strings.TrimSpace(s[i+1:])
			}
			return ""
		}
		return system
	case []any:
		return dropLeadingIdentityBlocks(s)
	default:
		return system
	}
}

func dropLeadingIdentityBlocks(blocks []any) []any {
	start := 0
	for start < len(blocks) {
		b, ok := blocks[start].(map[string]any)
		if !ok {
			break
		}
		if t, _ := b["type"].(string); t != "" && t != "text" {
			break
		}
		text, _ := b["text"].(string)
		if !isClaudeIdentityBanner(text) {
			break
		}
		start++
	}
	if start == 0 {
		return blocks
	}
	if start >= len(blocks) {
		return []any{}
	}
	out := make([]any, 0, len(blocks)-start)
	out = append(out, blocks[start:]...)
	return out
}

func isEmptySystem(system any) bool {
	switch s := system.(type) {
	case string:
		return strings.TrimSpace(s) == ""
	case []any:
		return len(s) == 0
	default:
		return system == nil
	}
}

// DefaultClaudeToolType ensures all tools in a Claude-format request have a type (defaulting to "custom" if missing).
// Strict Anthropic-compatible gateways (e.g. MiniMax) reject payloads omitting tool type with HTTP 400.
func DefaultClaudeToolType(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	toolsRaw, ok := req["tools"].([]any)
	if !ok || len(toolsRaw) == 0 {
		return body
	}
	changed := false
	for _, t := range toolsRaw {
		if toolMap, isMap := t.(map[string]any); isMap {
			if typeVal, hasType := toolMap["type"]; !hasType || typeVal == "" || typeVal == nil {
				toolMap["type"] = "custom"
				changed = true
			}
		}
	}
	if changed {
		if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
			return out
		}
	}
	return body
}

// LastCacheableToolIndex returns the index of the last tool that can carry cache_control.
// Anthropic rejects a tool carrying both defer_loading:true and cache_control (#3567).
// MCP clients put deferred tools at the tail, which is exactly where the cache anchor lands.
func LastCacheableToolIndex(tools []any) int {
	if tools == nil {
		return -1
	}
	for i := len(tools) - 1; i >= 0; i-- {
		if m, ok := tools[i].(map[string]any); ok {
			if v, exists := m["defer_loading"]; exists {
				if b, ok := v.(bool); ok && b {
					continue
				}
			}
		}
		return i
	}
	return -1
}
