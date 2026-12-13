package dashboard

import (
	json "encoding/json/v2"

	"9router/proxy/internal/providers"
)

// withModelCapabilities enriches a provider's live catalogue with the
// capability block the pickers render. The live feeds answer with their own
// field names — `isVL` vs `vision`, `contextLength` vs `context_length` — and a
// client that reads only one spelling shows a model with no icons and no
// limits. One normalisation here keeps every live branch (claude, anthropic,
// zed, cline/clinepass, commandcode, the ModelsListURL aggregators, github,
// codebuddy and qoder) agreeing with GET /api/models/caps, which resolves the
// same tables server-side.
//
// Existing non-nil values are never overwritten: a feed that states its own
// window or its own reasoning flag is the provider's number, not a guess.
func withModelCapabilities(provider string, models any) []map[string]any {
	items := modelItemsAsMaps(models)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		id := modelItemID(item)
		if id == "" {
			continue
		}
		caps := providers.GetCapabilitiesDetailForModel(provider, id)
		levels := providers.GetThinkingLevels(provider, id)
		setMissing(item, "contextLength", caps.ContextWindow)
		// MiniMax advertises its own output limit per model; without it the
		// generic rule hides the value the catalogue reports (upstream
		// bf0ad380a). Scoped to minimax so other pickers keep their shape.
		if provider == "minimax" && caps.MaxOutput > 0 {
			setMissing(item, "maxOutputTokens", caps.MaxOutput)
		}
		setMissing(item, "isVL", caps.Vision)
		setMissing(item, "isReasoning", caps.Reasoning)
		if len(levels) > 0 {
			setMissing(item, "thinking_levels", levels)
		}
		out = append(out, item)
	}
	return out
}

// modelItemsAsMaps converts whatever shape a branch holds its catalogue in into
// the map form the enrichment writes into. Typed structs (ZedModel, CopilotModel,
// clineModelItem) go through their JSON tags; `[]any` and `[]map[...]any` are
// already there.
func modelItemsAsMaps(models any) []map[string]any {
	switch typed := models.(type) {
	case nil:
		return nil
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, entry := range typed {
			if m, ok := entry.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	raw, err := json.Marshal(models)
	if err != nil {
		return nil
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// modelItemID reads a catalogue entry's id under the three spellings the live
// feeds use.
func modelItemID(item map[string]any) string {
	for _, key := range [...]string{"id", "slug", "model"} {
		if s, ok := item[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// setMissing writes value under key only when the key is absent or nil, so an
// upstream-stated field survives the enrichment.
func setMissing(item map[string]any, key string, value any) {
	if current, ok := item[key]; ok && current != nil {
		return
	}
	item[key] = value
}
