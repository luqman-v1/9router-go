package executor

import (
	"fmt"
	"strings"
)

// Port of open-sse/executors/codex.js 7bf931781: hosted web search on a Lite
// model. Lite cannot execute the search tool — a search call never comes back
// from the Lite transport — so a body asking for one has to travel on regular
// Responses with its tools lifted back to the top level, exactly as upstream
// does when it drops the `x-openai-internal-codex-responses-lite` header.

const codexWebSearchToolType = "web_search"

const codexAutoWebSearchFlag = "_autoCodexWebSearch"

const codexAdditionalToolsType = "additional_tools"

func hasHostedWebSearch(items []any) bool {
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		if t, _ := m["type"].(string); t == codexWebSearchToolType {
			return true
		}
	}
	return false
}

func toolListWebSearch(key any) bool {
	items, ok := responseInputItems(key)
	return ok && hasHostedWebSearch(items)
}

// codexToolKey mirrors upstream's `${tool.type}:${tool.name ||
// tool.function.name || ""}` dedupe key, so a tool declared both top-level and
// inside a Lite prefix is registered once.
func codexToolKey(tool any) string {
	m, isMap := tool.(map[string]any)
	if !isMap {
		return "\x00" + fmt.Sprint(tool)
	}
	kind, _ := m["type"].(string)
	name, _ := m["name"].(string)
	if name == "" {
		if fn, isFn := m["function"].(map[string]any); isFn {
			name, _ = fn["name"].(string)
		}
	}
	return kind + ":" + name
}

func registerCodexHostedWebSearch(req map[string]any) bool {
	flag, _ := req[codexAutoWebSearchFlag].(bool)
	delete(req, codexAutoWebSearchFlag)
	if !flag || toolListWebSearch(req["tools"]) {
		return false
	}
	tools, _ := responseInputItems(req["tools"])
	req["tools"] = append(append(make([]any, 0, len(tools)+1), tools...), map[string]any{
		"type": codexWebSearchToolType,
	})
	return true
}

// liftCodexHostedWebSearch moves a toolset out of a native Lite prefix and onto
// the top-level tools field, because hosted search cannot run from the prefix.
// Definitions already present top-level are not repeated: a body can carry the
// same tool both ways after a replayed transcript, and the Codex backend
// rejects a duplicate definition.
//
// It reports whether the body carries hosted search at all. The prefix is
// dropped in that case, but the developer message that travelled beside it
// stays in the input — losing it would drop the caller's own instructions,
// which upstream is explicit about preserving (its convertedLitePrefix guard
// only spares them from being replaced by the default instructions).
func liftCodexHostedWebSearch(req map[string]any) bool {
	input, ok := responseInputItems(req["input"])
	if !ok {
		return false
	}
	prefix, _ := splitCodexLitePrefix(input)
	if !toolListWebSearch(req["tools"]) && !prefixedWebSearch(prefix) {
		return false
	}

	top, _ := responseInputItems(req["tools"])
	merged := make([]any, 0, len(top)+len(input))
	seen := make(map[string]bool, len(top))
	for _, tool := range top {
		merged = append(merged, tool)
		seen[codexToolKey(tool)] = true
	}
	for _, tools := range prefix {
		for _, tool := range tools {
			key := codexToolKey(tool)
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, tool)
		}
	}

	req["tools"] = merged
	req["input"] = dropCodexLitePrefix(input)
	return true
}

func splitCodexLitePrefix(input []any) (prefix [][]any, rest []any) {
	rest = make([]any, 0, len(input))
	for _, item := range input {
		m, isMap := item.(map[string]any)
		if !isMap {
			rest = append(rest, item)
			continue
		}
		if t, _ := m["type"].(string); t != codexAdditionalToolsType {
			rest = append(rest, item)
			continue
		}
		if tools, readable := responseInputItems(m["tools"]); readable {
			prefix = append(prefix, tools)
		}
	}
	return prefix, rest
}

func prefixedWebSearch(prefix [][]any) bool {
	for _, tools := range prefix {
		if hasHostedWebSearch(tools) {
			return true
		}
	}
	return false
}

func dropCodexLitePrefix(input []any) []any {
	_, rest := splitCodexLitePrefix(input)
	if len(rest) == len(input) {
		return input
	}
	return rest
}

const codexClaudeWebSearchTool = "web_search_20250305"

func translateCodexClaudeWebSearch(req map[string]any) bool {
	tools, ok := responseInputItems(req["tools"])
	if !ok || len(tools) == 0 {
		return false
	}
	changed := false
	for i, tool := range tools {
		m, isMap := tool.(map[string]any)
		if !isMap {
			continue
		}
		if t, _ := m["type"].(string); t != "function" {
			continue
		}
		name, _ := m["name"].(string)
		if name != codexClaudeWebSearchTool {
			continue
		}
		tools[i] = map[string]any{"type": codexWebSearchToolType}
		changed = true
	}
	if changed {
		req["tools"] = tools
	}
	return changed
}

func translateCodexClaudeWebSearchChoice(req map[string]any) bool {
	tc, ok := req["tool_choice"]
	if !ok {
		return false
	}
	v, isMap := tc.(map[string]any)
	if !isMap {
		return false
	}
	if t, _ := v["type"].(string); t != "function" {
		return false
	}
	fn, ok := v["function"].(map[string]any)
	if !ok {
		return false
	}
	if name, _ := fn["name"].(string); name != codexClaudeWebSearchTool {
		return false
	}
	req["tool_choice"] = map[string]any{"type": codexWebSearchToolType}
	return true
}

func formatWebSearchResults(results any) string {
	items, ok := results.([]any)
	if !ok || len(items) == 0 {
		return ""
	}
	var parts []string
	for _, r := range items {
		result, ok := r.(map[string]any)
		if !ok {
			continue
		}
		url, _ := result["url"].(string)
		title, _ := result["title"].(string)
		snippet, _ := result["snippet"].(string)
		if title == "" && snippet == "" && url == "" {
			continue
		}
		var b strings.Builder
		if title != "" {
			b.WriteString(title)
		}
		if url != "" {
			if title != "" {
				b.WriteString(" (")
			} else if b.Len() > 0 {
				b.WriteString(" ")
			}
			b.WriteString(url)
			if title != "" {
				b.WriteString(")")
			}
		}
		if snippet != "" {
			if b.Len() > 0 {
				b.WriteString(": ")
			}
			b.WriteString(snippet)
		}
		if b.Len() > 0 {
			parts = append(parts, b.String())
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n")
}
