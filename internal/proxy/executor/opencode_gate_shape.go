package executor

import (
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// shapeOpenCodeFreeBody applies the v2 free-tier gate shaping to a body on one
// of the keyless lanes.
//
// The two request kinds need different shapes and the gate treats them
// differently, which is why this is a decision rather than a passthrough to
// ConcealOpenCodeV2FingerprintTools:
//
//   - An agent turn needs the CLI's tool declarations and the caller's tools
//     described as prompt text.
//   - A title-generation request is one system instruction plus user text. The
//     gate accepts it tool-less and refuses it once agent declarations are
//     attached, so shaping it like an agent turn is exactly what gets a title
//     request refused — after which the router spends a proxy-pool walk
//     retrying a request that should never have carried tools.
//
// flat is true for Responses bodies and false for Chat Completions. The
// returned rename map is empty for a title request: no tool is renamed because
// none is declared.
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

// openCodeInjectedWebToolNames reports which genuine web tools this shaping
// run itself injected. A tool the caller already declared keeps its own
// declaration (the shaper skips that name), so its calls stay the caller's.
// A name absent from the caller's body was added by the gateway, and a call
// to it is the gateway's to execute — the client cannot run a tool it never
// declared.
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
