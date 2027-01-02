package executor

// sanitizeOpencodeGoSchemas removes unsatisfiable minProperties constraints
// from tool schemas and response_format JSON schemas before forwarding to
// OpenCode Go's OpenAI-compatible lane. Strict grammar compilers (xgrammar)
// reject objects with additionalProperties: false when minProperties exceeds
// the declared property count (e.g., minProperties: 1 with properties: {}).
func sanitizeOpencodeGoSchemas(reqGoMap map[string]any) bool {
	changed := false
	if tools, ok := reqGoMap["tools"]; ok && sanitizeUnsatisfiableMinProperties(tools) {
		changed = true
	}
	if rf, ok := reqGoMap["response_format"]; ok && sanitizeUnsatisfiableMinProperties(rf) {
		changed = true
	}
	return changed
}

func sanitizeUnsatisfiableMinProperties(node any) bool {
	switch v := node.(type) {
	case []any:
		changed := false
		for _, item := range v {
			if sanitizeUnsatisfiableMinProperties(item) {
				changed = true
			}
		}
		return changed
	case map[string]any:
		changed := false
		if ap, ok := v["additionalProperties"].(bool); ok && !ap {
			hasPatternProps := false
			if pat, ok := v["patternProperties"].(map[string]any); ok && len(pat) > 0 {
				hasPatternProps = true
			}
			if !hasPatternProps {
				if minProps, ok := schemaIntValue(v["minProperties"]); ok && minProps > 0 {
					propCount := 0
					if props, ok := v["properties"].(map[string]any); ok {
						propCount = len(props)
					}
					if minProps > propCount {
						delete(v, "minProperties")
						changed = true
					}
				}
			}
		}
		for _, val := range v {
			if sanitizeUnsatisfiableMinProperties(val) {
				changed = true
			}
		}
		return changed
	}
	return false
}

func schemaIntValue(val any) (int, bool) {
	switch n := val.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}
