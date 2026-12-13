package translator

import (
	"strings"
)

// allowed_tools is a Responses `tool_choice` variant that restricts the model
// to a named subset of the declared tools. The Chat Completions dialect has no
// such shape, so the request is narrowed here — at the supported translation
// seam — before the body is rewritten: the declared tools are filtered down to
// the allowed set and the choice is mapped onto the Chat `tool_choice` values.
//
// Contract (ported from CLIProxyAPI 7075ec9e, MIT):
//   - absent tool_choice: nothing changes;
//   - empty tools list, an undeclared name or an unknown mode: fail closed with
//     ErrInvalidToolChoice (the caller answers 4xx);
//   - mode "none" maps to "none", "any"/"required" to "required", everything
//     else (including an omitted mode) to "auto".
func applyAllowedToolsFilter(envelope map[string]any) error {
	choice, ok := envelope["tool_choice"].(map[string]any)
	if !ok {
		return nil
	}
	if typ, _ := choice["type"].(string); typ != "allowed_tools" {
		return nil
	}

	mode, entries := extractAllowedToolsChoice(choice)
	switch mode {
	case "", "auto", "required", "any", "none":
	default:
		return ErrInvalidToolChoice
	}

	declared, _ := envelope["tools"].([]any)
	allowed := filterAllowedTools(declared, entries)
	if len(allowed) == 0 {
		return ErrInvalidToolChoice
	}
	envelope["tools"] = allowed

	switch mode {
	case "none":
		envelope["tool_choice"] = "none"
	case "any", "required":
		envelope["tool_choice"] = "required"
	default:
		envelope["tool_choice"] = "auto"
	}
	return nil
}

// extractAllowedToolsChoice reads the mode and the tool entries from either the
// flat (`mode`/`tools`) or the nested (`allowed_tools.mode`/`allowed_tools.tools`)
// shape.
func extractAllowedToolsChoice(choice map[string]any) (string, []any) {
	mode, _ := choice["mode"].(string)
	if mode == "" {
		if nested, ok := choice["allowed_tools"].(map[string]any); ok {
			mode, _ = nested["mode"].(string)
		}
	}
	if entries, ok := choice["tools"].([]any); ok {
		return strings.ToLower(strings.TrimSpace(mode)), entries
	}
	if nested, ok := choice["allowed_tools"].(map[string]any); ok {
		if entries, ok := nested["tools"].([]any); ok {
			return strings.ToLower(strings.TrimSpace(mode)), entries
		}
	}
	return strings.ToLower(strings.TrimSpace(mode)), nil
}

// filterAllowedTools returns the declared tools (already flattened, so
// namespace children appear as bare functions) that at least one allowed_tools
// entry admits by exact name. A hosted tool with no function declaration is
// never admitted, and neither is a namespace entry: its children were
// flattened without their namespace, so membership is unverifiable.
func filterAllowedTools(declared []any, entries []any) []any {
	allowed := make([]any, 0, len(declared))
	for _, raw := range declared {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := tool["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		if matchesAllowedTool(name, entries) {
			allowed = append(allowed, tool)
		}
	}
	return allowed
}

// matchesAllowedTool reports whether one declared tool is admitted by any entry.
// Matching is exact and positive: an entry admits a declared tool only when it
// names that tool. Attribution that cannot be verified against the flattened
// declaration is denied, never assumed.
func matchesAllowedTool(name string, entries []any) bool {
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if matchesAllowedToolEntry(name, entry) {
			return true
		}
	}
	return false
}

func matchesAllowedToolEntry(name string, entry map[string]any) bool {
	entryType, _ := entry["type"].(string)
	entryType = strings.ToLower(strings.TrimSpace(entryType))

	switch entryType {
	case "web_search", "web_search_2025_08_26", "web_search_preview", "web_search_preview_2025_03_11":
		// A hosted web_search declaration carries no function and is dropped by
		// the Chat conversion, so it can never match a declared tool.
		return false
	case "namespace":
		// Namespace children are flattened to bare functions and the namespace
		// name is discarded (responses_request_tools.go unpackTool), so the
		// attribution cannot be verified after flattening. Deny rather than
		// admit every declared function on an unverifiable claim.
		return false
	default:
		// A namespace qualifier on the entry is an ownership claim that cannot
		// be verified after flattening (unpackTool drops the namespace), so a
		// qualified selector is denied rather than matched on its bare name.
		if hasNamespaceQualifier(entry) {
			return false
		}
		fn := allowedEntryName(entry)
		return fn != "" && name == fn
	}
}

// hasNamespaceQualifier reports whether the entry carries a namespace
// qualifier in any spelling the Responses dialect uses, at the top level or
// inside the function/custom object. Presence alone is enough: the declared
// tools are flattened to bare functions, so no qualifier can be checked
// against them, and a malformed or empty value is still an ownership claim
// this gateway cannot verify.
func hasNamespaceQualifier(entry map[string]any) bool {
	if hasNamespaceQualifierKey(entry) {
		return true
	}
	for _, key := range []string{"function", "custom"} {
		if nested, ok := entry[key].(map[string]any); ok && hasNamespaceQualifierKey(nested) {
			return true
		}
	}
	return false
}

// namespaceQualifierKeys are the recognized qualifier spellings. A recognized
// key is denied on presence, whatever its value's type or emptiness.
var namespaceQualifierKeys = []string{"namespace", "namespace_name", "namespaceName"}

func hasNamespaceQualifierKey(entry map[string]any) bool {
	for _, key := range namespaceQualifierKeys {
		if _, ok := entry[key]; ok {
			return true
		}
	}
	return false
}

// allowedEntryName reads the tool name from any of the shapes an entry may use.
func allowedEntryName(entry map[string]any) string {
	if fn, ok := entry["function"].(map[string]any); ok {
		if name, _ := fn["name"].(string); name != "" {
			return strings.TrimSpace(name)
		}
	}
	if custom, ok := entry["custom"].(map[string]any); ok {
		if name, _ := custom["name"].(string); name != "" {
			return strings.TrimSpace(name)
		}
	}
	if name, _ := entry["name"].(string); name != "" {
		return strings.TrimSpace(name)
	}
	return ""
}
