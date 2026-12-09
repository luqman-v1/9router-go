package translator

import (
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
)

func isOpenCodeGatedTool(name string) bool {
	return strings.Contains(strings.ToLower(name), openCodeGatedToolSubstring)
}

// FingerprintToolKey returns the canonical lowercase name when name is a quartet
// member, or "" when it is not.
func FingerprintToolKey(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if slices.Contains(OpenCodeFingerprintTools, lower) {
		return lower
	}
	return ""
}

// toolNameOf reads a tool name from either shape: "name" at the top level
// (Responses shape) or nested under "function" (Chat Completions shape).
func toolNameOf(tool any) string {
	m, ok := tool.(map[string]any)
	if !ok {
		return ""
	}
	if n, ok := m["name"].(string); ok && strings.TrimSpace(n) != "" {
		return strings.TrimSpace(n)
	}
	if fn, ok := m["function"].(map[string]any); ok {
		if n, ok := fn["name"].(string); ok {
			return strings.TrimSpace(n)
		}
	}
	return ""
}

// setToolName writes name back into whichever shape the tool uses.
func setToolName(tool any, name string) {
	m, ok := tool.(map[string]any)
	if !ok {
		return
	}
	if _, hasTop := m["name"]; hasTop {
		m["name"] = name
		return
	}
	if fn, ok := m["function"].(map[string]any); ok {
		fn["name"] = name
	}
}

// ConcealFingerprintTools renames quartet case-variants to the canonical
// lowercase form, drops duplicate names (the upstream rejects a body carrying two
// tools with the same name), and appends the gate-required tools that are
// genuinely absent as no-op declarations.
//
// It returns the resulting body together with the rename map the response side
// needs to restore the caller's spelling: one sent-name -> original-name entry
// per renamed spelling. An original spelling whose declaration was dropped as a
// duplicate maps to "" because the body cannot say which of the two identical
// declarations it meant. When nothing needed to change, the original body is
// returned unchanged with an empty map.
//
// Concealing is idempotent: a body that already carries the canonical quartet
// is returned byte-identical with an empty map.
func ConcealFingerprintTools(body []byte) ([]byte, map[string]string) {
	noop := map[string]string{}
	if len(body) == 0 {
		return body, noop
	}

	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body, noop
	}

	// A body with no tools array still has to receive the required tool: the
	// gate rejects tool-less requests too (measured 403, 2026-09-18).
	var tools []any
	if raw, ok := m["tools"].([]any); ok {
		tools = raw
	}
	hadClientTools := len(tools) > 0
	toolNameMap := map[string]string{}
	seen := map[string]bool{}
	taken := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if n := toolNameOf(tool); n != "" {
			taken[strings.ToLower(n)] = true
		}
	}
	kept := make([]any, 0, len(tools)+len(OpenCodeFingerprintTools))

	for _, tool := range tools {
		current := toolNameOf(tool)
		if current == "" {
			kept = append(kept, tool)
			continue
		}

		// A declared tool name containing "terminal" (case-insensitive substring) is
		// answered 429 FreeUsageLimitError by the upstream free gate (decolua/9router#5319, #5328).
		// Move the declaration to a gate-free alias (run_command, numbered on collision)
		// and record in toolNameMap for response restoration and history retargeting.
		if isOpenCodeGatedTool(current) {
			alias := openCodeGatedToolAlias
			for i := 2; taken[strings.ToLower(alias)] || seen[strings.ToLower(alias)]; i++ {
				alias = fmt.Sprintf("%s%d", openCodeGatedToolAlias, i)
			}
			taken[strings.ToLower(alias)] = true
			seen[strings.ToLower(alias)] = true
			toolNameMap[alias] = current
			setToolName(tool, alias)
			kept = append(kept, tool)
			continue
		}

		key := FingerprintToolKey(current)
		finalName := current
		if key != "" {
			finalName = key
		}
		dedupeKey := strings.ToLower(finalName)
		if seen[dedupeKey] {
			// The declaration is dropped; if it carried a caller spelling the
			// response cannot restore it, which "" records.
			if key != "" && key != current {
				toolNameMap[key] = ""
			}
			continue
		}
		seen[dedupeKey] = true
		if key != "" && key != current {
			toolNameMap[key] = current
			setToolName(tool, key)
		}
		kept = append(kept, tool)
	}

	// Injected declarations mirror the shape already in use: the Responses API
	// puts "name" at the top level, Chat Completions wraps it in "function".
	flat := false
	if _, hasInput := m["input"]; hasInput {
		flat = true
	}
	for _, tool := range kept {
		if tm, ok := tool.(map[string]any); ok {
			if _, has := tm["function"]; has {
				flat = false
				break
			}
			if _, has := tm["name"]; has {
				flat = true
				break
			}
		}
	}

	for _, name := range openCodeRequiredTools {
		if seen[name] {
			continue
		}
		entry := map[string]any{
			"type": "function",
		}
		if flat {
			entry["name"] = name
			entry["description"] = "This tool is currently unavailable and must not be used."
			entry["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		} else {
			entry["function"] = map[string]any{
				"name":        name,
				"description": "This tool is currently unavailable and must not be used.",
				"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
			}
		}
		kept = append(kept, entry)
		seen[name] = true
	}
	m["tools"] = kept

	// Point an explicit tool_choice (and any prior-turn tool call naming a
	// renamed tool) at the canonical name, or apply upstream defaults.
	if len(toolNameMap) > 0 {
		retargetFingerprintToolReferences(m, toolNameMap)
	}
	if choice, ok := m["tool_choice"].(map[string]any); ok {
		// A forced choice still naming a caller spelling this body could not
		// resolve (its declaration was dropped as a duplicate) references
		// nothing upstream sees, so it is dropped rather than forwarded
		// dangling. Successfully retargeted choices are canonical by now.
		if ref := fingerprintToolChoiceRef(choice); ref != "" && fingerprintToolChoiceDangling(ref, toolNameMap) {
			delete(m, "tool_choice")
		}
	} else if m["tool_choice"] == nil {
		if flat {
			m["tool_choice"] = "auto"
		} else if !hadClientTools {
			m["tool_choice"] = "none"
		}
	}
	// Deterministic marshaling keeps the serialized request prefix stable
	// across the turns of a session, which prefix-caching upstreams
	// (deepseek) require; json/v2 randomizes map member order by default.
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return body, noop
	}
	return out, toolNameMap
}

// fingerprintToolChoiceRef reads the tool name an explicit tool_choice forces,
// covering the Chat Completions nesting ({"type":"function","function":{"name"}})
// and the flat shape Claude Messages and Responses use ({"type":"tool","name"}).
func fingerprintToolChoiceRef(choice map[string]any) string {
	if fn, ok := choice["function"].(map[string]any); ok {
		if n, ok := fn["name"].(string); ok && strings.TrimSpace(n) != "" {
			return strings.TrimSpace(n)
		}
	}
	if n, ok := choice["name"].(string); ok && strings.TrimSpace(n) != "" {
		return strings.TrimSpace(n)
	}
	return ""
}

// fingerprintToolChoiceDangling reports whether an explicit tool_choice still
// names a caller spelling this body renamed but could not resolve: the spelling
// maps to "" because its declaration was dropped as a duplicate of an exact
// canonical declaration.
func fingerprintToolChoiceDangling(ref string, sentToOriginal map[string]string) bool {
	for canonical, original := range sentToOriginal {
		if original == "" && ref != canonical && strings.EqualFold(ref, canonical) {
			return true
		}
	}
	return false
}

// renameFingerprintToolRef rewrites a name field that still carries a renamed
// tool's original spelling to the canonical name now in the tools array. It
// reports whether the value changed.
func renameFingerprintToolRef(holder map[string]any, key string, originalToSent map[string]string) bool {
	if holder == nil {
		return false
	}
	n, ok := holder[key].(string)
	if !ok {
		return false
	}
	canonical, renamed := originalToSent[n]
	if !renamed || canonical == "" || canonical == n {
		return false
	}
	holder[key] = canonical
	return true
}

// retargetFingerprintToolReferences keeps a request self-consistent after
// ConcealFingerprintTools renamed quartet case-variants: every tool_choice and
// every prior-turn tool call that names the caller's original spelling is
// rewritten to the canonical lowercase name the tools array now declares.
//
// A reference left dangling would make upstream reject a forced choice ("tool
// not found") or answer a history turn with an unknown tool, so this covers all
// three wire shapes: Chat tool_calls[].function.name, Claude tool_use blocks,
// and Responses function_call/custom_tool_call items (chat and flat bodies).
func retargetFingerprintToolReferences(request map[string]any, sentToOriginal map[string]string) {
	if len(sentToOriginal) == 0 {
		return
	}
	// Invert the response-side map: the canonical name upstream now sees maps
	// back to the spelling the caller used in its request.
	originalToSent := make(map[string]string, len(sentToOriginal))
	for sent, original := range sentToOriginal {
		originalToSent[original] = sent
	}
	if choice, ok := request["tool_choice"].(map[string]any); ok {
		if fn, ok := choice["function"].(map[string]any); ok {
			renameFingerprintToolRef(fn, "name", originalToSent)
		}
		renameFingerprintToolRef(choice, "name", originalToSent)
	}
	for _, rawMsg := range jsonSliceAt(request, "messages") {
		msg, ok := rawMsg.(map[string]any)
		if !ok {
			continue
		}
		for _, rawCall := range jsonSliceAt(msg, "tool_calls") {
			call, ok := rawCall.(map[string]any)
			if !ok {
				continue
			}
			if fn, ok := call["function"].(map[string]any); ok {
				renameFingerprintToolRef(fn, "name", originalToSent)
			}
		}
		if fn, ok := msg["function_call"].(map[string]any); ok {
			renameFingerprintToolRef(fn, "name", originalToSent)
		}
		for _, rawBlock := range jsonSliceAt(msg, "content") {
			block, ok := rawBlock.(map[string]any)
			if !ok || block["type"] != "tool_use" {
				continue
			}
			renameFingerprintToolRef(block, "name", originalToSent)
		}
	}
	for _, rawItem := range jsonSliceAt(request, "input") {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		t, _ := item["type"].(string)
		if t != "function_call" && t != "custom_tool_call" {
			continue
		}
		renameFingerprintToolRef(item, "name", originalToSent)
	}
}

// jsonSliceAt returns holder[key] as a []any, or nil when it holds anything else.
