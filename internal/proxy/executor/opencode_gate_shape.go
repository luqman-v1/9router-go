package executor

import (
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

func shapeOpenCodeFreeBody(body []byte, flat bool, cleanModel string) ([]byte, map[string]string) {
	if translator.IsOpenCodeTitleRequest(body) {
		return translator.ShapeOpenCodeV2TitleRequest(body, flat), map[string]string{}
	}
	// forceAuto follows the model's declared capability, never a name list:
	// a model that rejects forced pins (forcedToolChoice:false in its caps
	// row, or the operator's override) gets its choice rewritten to "auto".
	caps := providers.GetCapabilitiesForModel("opencode", cleanModel)
	return translator.ConcealOpenCodeV2FingerprintTools(body, flat, !caps.CanForceToolChoice())
}

func openCodeInjectedWebToolNames(original, shaped []byte) map[string]bool {
	declared := declaredToolNames(original)
	injected := make(map[string]bool)
	for _, name := range []string{"websearch", "webfetch"} {
		if declared[name] {
			continue
		}
		if shapedHasTool(shaped, name) {
			injected[name] = true
		}
	}
	return injected
}

func shapedHasTool(body []byte, name string) bool {
	var request map[string]any
	if json.Unmarshal(body, &request) != nil {
		return false
	}
	tools, _ := request["tools"].([]any)
	for _, raw := range tools {
		if declaredToolName(raw) == name {
			return true
		}
	}
	return false
}

func declaredToolNames(body []byte) map[string]bool {
	names := make(map[string]bool)
	var request map[string]any
	if json.Unmarshal(body, &request) != nil {
		return names
	}
	tools, _ := request["tools"].([]any)
	for _, raw := range tools {
		if name := declaredToolName(raw); name != "" {
			names[name] = true
		}
	}
	return names
}

func declaredToolName(raw any) string {
	tool, _ := raw.(map[string]any)
	if tool == nil {
		return ""
	}
	if name, _ := tool["name"].(string); strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if fn, _ := tool["function"].(map[string]any); fn != nil {
		if name, _ := fn["name"].(string); strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return ""
}
