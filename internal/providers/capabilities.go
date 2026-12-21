package providers

import (
	"strings"
	"unique"
)

// Capabilities represents what a model can do beyond plain text, plus the shape
// of its thinking control on the wire. The thinking fields are only meaningful
// when Reasoning is true; an empty ThinkingFormat means "derive from transport".
type Capabilities struct {
	Vision      bool
	PDF         bool
	AudioInput  bool
	VideoInput  bool
	ImageOutput bool
	AudioOutput bool
	Search      bool
	Tools       bool
	// ToolsDeclared is the tri-state companion of Tools: nil means the row
	// says nothing about tool support (the default flows through), while a
	// pointer carries the row's explicit verdict. It exists because upstream
	// declares tools:false for image-only models, and a plain bool cannot
	// express that once the default is merged in.
	ToolsDeclared *bool `json:"-"`
	Reasoning     bool
	// Jailbreak reports that the model is uncensored / unrestricted — it
	// accepts prompts a policy-filtered model refuses. It is not a modality
	// and not a wire feature: nothing in the request path reads it, and no
	// upstream table declares it. It exists so an operator can mark the
	// models they know behave this way and filter the dashboard list on it,
	// instead of recognising them by name. The name heuristic below is the
	// fallback for a model whose id already says so.
	Jailbreak bool
	// ThinkingFormat is the wire shape of the thinking control
	// (openai, claude-adaptive, claude-budget, gemini-level, gemini-budget,
	// zai, qwen, kimi, deepseek, commandcode, minimax, hunyuan, step).
	ThinkingFormat string
	// ThinkingCanDisable reports whether thinking can be turned off. It is a
	// pointer because a plain bool cannot say "not specified": upstream's
	// default is true, and a table entry that names a thinking format without
	// this flag must still resolve to true. See CanDisableThinking.
	ThinkingCanDisable *bool
	// ThinkingOffType declares how the model wants a "thinking off" request expressed
	// (e.g. "between_tools" for Claude Sonnet 5.5, which takes thinkingOffType in place
	// of "disabled"). Empty means "use the standard disabled shape".
	ThinkingOffType string
	// ThinkingRange is the {min, max} budget clamp for budget-based formats.
	ThinkingRange *ThinkingRange
	// ThinkingEffortSupported reports that the model accepts a reasoning_effort
	// level on the wire.
	ThinkingEffortSupported bool
	// ForcedToolChoice reports whether the model rejects forced tool_choice pinning
	// (tool_choice:"any"/"required" or a named tool). false means the model 400s on
	// such choices. Port of upstream capabilities.js forcedToolChoice:false.
	ForcedToolChoice *bool
	// ContextWindow and MaxOutput are the token limits declared by the provider
	// entry. Zero means "unknown, fall back to the model token-limit table".
	ContextWindow int
	MaxOutput     int
}

// ThinkingRange is the inclusive thinking-token budget window a model accepts.
// It is only set for budget-based formats (claude-budget, gemini-budget).
type ThinkingRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// CanDisableThinking resolves the tri-state ThinkingCanDisable flag: an unset
// entry means "not specified", which is upstream's default — thinking can be
// switched off.
func (c Capabilities) CanDisableThinking() bool {
	return c.ThinkingCanDisable == nil || *c.ThinkingCanDisable
}

// CanForceToolChoice resolves the tri-state ForcedToolChoice flag: an unset
// entry means "not specified", which is upstream's default — forced tool_choice
// is accepted. false means the model 400s on tool_choice "any"/"required" or a
// named tool.
func (c Capabilities) CanForceToolChoice() bool {
	return c.ForcedToolChoice == nil || *c.ForcedToolChoice
}

// providerCapsTable returns the static capability table for a provider id,
// accepting the published alias (/v1/models prefixes ids with
// GetProviderAlias, e.g. "mmc" for minimax-code) as well as the canonical
// key the tables are written under. Same canonicalization the token-limit
// lookup does via providerCapabilityKeys: without it an alias-keyed lookup
// silently skipped the provider's own rows and fell to the model-name
// patterns, which advertise a different wire shape.
func providerCapsTable(provider string) (map[string]Capabilities, bool) {
	if pCaps, ok := providerCapabilities[provider]; ok {
		return pCaps, true
	}
	if canonical := ResolveAlias(provider); canonical != provider {
		pCaps, ok := providerCapabilities[canonical]
		return pCaps, ok
	}
	return nil, false
}

// GetCapabilitiesForModel resolves capabilities using the fallback chain.
func GetCapabilitiesForModel(provider, model string) Capabilities {
	if model == "" {
		return DefaultCapabilities
	}

	key := unique.Make(provider + "||" + model)
	capsCacheMu.RLock()
	if cached, ok := capsCache[key]; ok {
		capsCacheMu.RUnlock()
		return cached
	}
	capsCacheMu.RUnlock()

	baseModel := model
	if _, after, ok := strings.CutLast(model, "/"); ok {
		baseModel = after
	}

	// CommandCode routes every model through one /alpha/generate wire, so the
	// per-family patterns below (deepseek-v4 → vision:false, thinkingFormat
	// deepseek, …) must not win here. Upstream short-circuits the same way
	// (open-sse/providers/capabilities.js:570).
	// The goat entry is the documented Provider API: three lanes, per-model
	// windows from the live feed, and a thinking shape that follows the lane the
	// model is declared on. It must not inherit the /alpha/generate block below,
	// whose single-lane assumptions (1M window for everything, the CLI thinking
	// writer) are exactly what this provider exists to correct.
	if isCommandCodeGoProvider(provider) {
		res := commandCodeGoCapabilities(model)
		capsCacheMu.Lock()
		capsCache[key] = res
		capsCacheMu.Unlock()
		return res
	}
	if isCommandCodeGoatProvider(provider) {
		res := commandCodeGoatCapabilities(model)
		capsCacheMu.Lock()
		capsCache[key] = res
		capsCacheMu.Unlock()
		return res
	}

	if isCommandCodeProvider(provider) {
		res := commandCodeCapabilities(model)
		capsCacheMu.Lock()
		capsCache[key] = res
		capsCacheMu.Unlock()
		return res
	}

	// 1. Provider-specific override
	var res Capabilities
	resolved := false

	if provider != "" {
		if pCaps, ok := providerCapsTable(provider); ok {
			if caps, ok := pCaps[model]; ok {
				res = mergeCapabilities(DefaultCapabilities, caps)
				resolved = true
			} else if caps, ok := pCaps[baseModel]; ok {
				res = mergeCapabilities(DefaultCapabilities, caps)
				resolved = true
			}
		}
	}

	// 2. Canonical exact
	if !resolved {
		if caps, ok := modelCapabilities[baseModel]; ok {
			res = mergeCapabilities(DefaultCapabilities, caps)
			resolved = true
		} else if caps, ok := modelCapabilities[model]; ok {
			res = mergeCapabilities(DefaultCapabilities, caps)
			resolved = true
		}
	}

	if !resolved {
		lowerBase, lowerFull := strings.ToLower(baseModel), strings.ToLower(model)
		for i := range patternCapabilities {
			p := &patternCapabilities[i]
			if !fragsMatch(p, lowerBase) && !fragsMatch(p, lowerFull) {
				continue
			}
			if matchPattern(p.pattern, baseModel) || matchPattern(p.pattern, model) {
				res = mergeCapabilities(DefaultCapabilities, p.caps)
				resolved = true
				break
			}
		}
	}
	if !resolved {
		res = DefaultCapabilities
	}

	// 5. Dynamic synced catalog overlay (only ever turns capabilities ON)
	if dynamic := GetCatalogModalities(provider, model); dynamic != nil {
		if dynamic.Vision {
			res.Vision = true
		}
		if dynamic.PDF {
			res.PDF = true
		}
		if dynamic.AudioInput {
			res.AudioInput = true
		}
		if dynamic.VideoInput {
			res.VideoInput = true
		}
	}

	// 6. Custom model caps (from kv customModels) — additive, like dynamic,
	// except the token limits: those are a declaration, so a declared number
	// replaces the table's guess instead of only filling a gap.
	if custom, ok := lookupCustomModelCaps(provider, model); ok {
		applyCustomCaps(&res, custom)
	}

	// Last resort: a model id that names its modality ("qwen3-vl-plus",
	// "glm-4.6v") is a vision model even when no table knows it yet. Only
	// ever turns vision ON.
	if !res.Vision && looksLikeVisionModel(baseModel) {
		res.Vision = true
	}

	// A speech-synthesis model emits audio, and models_list's buildModalities
	// derives output_modalities from this flag alone — so a TTS model without
	// it is published as text-only and never reaches the audio lane, while its
	// endpoint happily answers audio/wav.
	//
	// The name signal does the work. The registry's per-provider service kind
	// is the more authoritative source but cannot stand alone: it needs an
	// exact ProviderModelKinds[provider][model] hit, which a custom provider
	// node never has (no registry entry, no alias), so the reported case —
	// studio/gemini-3.8-flash-tts on an operator-defined node — is reachable
	// by name only. The same gap hits a builtin that carries a TTS id without
	// declaring its kind (vertex, ag).
	//
	// The kind check is kept as a fallback for a classified id whose name
	// carries no signal at all. Removing it breaks no test today, so it is
	// deliberate slack, not redundancy — ttsName would have nothing to match
	// in a future id like "sonic-2".
	//
	// Only ever turns audio output ON, like the vision rule above. It must stay
	// that narrow: upstream advertises thinking levels for its TTS models
	// (13 pairs in testdata/thinking_levels.json), so clearing Reasoning or the
	// thinking format here would break that parity.
	if !res.AudioOutput &&
		(GetProviderModelKind(provider, model) == serviceKindTTS || looksLikeTTSModel(baseModel)) {
		res.AudioOutput = true
	}

	// An embedding footprint takes no function declarations: upstream maps the
	// embedding service kind to tools:false (SERVICE_KIND_CAPABILITIES) and
	// serves it on /v1/embeddings alone. Once an omitted Tools flag inherits
	// the default through the merge, the kind is the only honest "no tools"
	// verdict left for these ids, and require_parameters fails closed on it.
	if res.Tools && GetProviderModelKind(provider, model) == "embedding" {
		res.Tools = false
	}

	// The operator's pinned fields win over every detection level above. This
	// is the last word because the sparse override means "I know this endpoint
	// better than the tables do", so it has to outrank even the name heuristic
	// and the TTS rule.
	LookupModelCapsOverride(provider, model).applyToCapabilities(&res)

	capsCacheMu.Lock()
	capsCache[key] = res
	capsCacheMu.Unlock()

	return res
}

// ExplicitToolSupport reports whether the static registry explicitly declares
// Tools:true for provider/model. Unlike GetCapabilitiesForModel it does not
// inherit DefaultCapabilities.Tools — which is true for every unknown model —
// so callers can distinguish "declared tool-capable" from "not declared".
// Custom overrides and dynamic catalog modalities are intentionally ignored:
// neither can turn tool support on, and a provider-specific request filter
// must not be widened by an unrelated modalities refresh.
func ExplicitToolSupport(provider, model string) bool {
	if provider == "" || model == "" {
		return false
	}
	caps, ok := providerCapsTable(provider)
	if !ok {
		return false
	}
	if c, ok := caps[model]; ok {
		return c.Tools
	}
	if _, after, ok := strings.CutLast(model, "/"); ok {
		if c, ok := caps[after]; ok {
			return c.Tools
		}
	}
	return false
}

// explicitBool returns a pointer to b, for the tri-state capability fields.
func explicitBool(b bool) *bool { return &b }

// toolsAfterMerge resolves the Tools flag for a merged row. An explicit
// ToolsDeclared verdict wins, so a table can publish tools:false; otherwise
// the default is OR-ed in, so a row that only names modalities keeps tool
// support.
func toolsAfterMerge(baseTools bool, overlay Capabilities) bool {
	if overlay.ToolsDeclared != nil {
		return *overlay.ToolsDeclared
	}
	return baseTools || overlay.Tools
}

func mergeCapabilities(base, overlay Capabilities) Capabilities {
	if overlay.Vision {
		base.Vision = true
	}
	if overlay.PDF {
		base.PDF = true
	}
	if overlay.AudioInput {
		base.AudioInput = true
	}
	if overlay.VideoInput {
		base.VideoInput = true
	}
	if overlay.ImageOutput {
		base.ImageOutput = true
	}
	if overlay.AudioOutput {
		base.AudioOutput = true
	}
	if overlay.Search {
		base.Search = true
	}
	// For Go, since we define complete Capabilities structs in the maps with Tools: true where needed:
	res := Capabilities{
		Vision:      base.Vision || overlay.Vision,
		PDF:         base.PDF || overlay.PDF,
		AudioInput:  base.AudioInput || overlay.AudioInput,
		VideoInput:  base.VideoInput || overlay.VideoInput,
		ImageOutput: base.ImageOutput || overlay.ImageOutput,
		AudioOutput: base.AudioOutput || overlay.AudioOutput,
		Search:      base.Search || overlay.Search,
		// A capability table's plain bool cannot distinguish an omitted
		// `Tools:false` from a declaration that says nothing about tools.
		// Merge the default through, matching the JS spread
		// `{...DEFAULT, ...caps}`: an omitted flag keeps the default's tool
		// support instead of silently publishing a chat model as text-only.
		// A row that really declares "no tools" sets ToolsDeclared, which is
		// how an image-only model keeps the false upstream publishes for it.
		Tools:         toolsAfterMerge(base.Tools, overlay),
		ToolsDeclared: overlay.ToolsDeclared,
		Reasoning:     base.Reasoning || overlay.Reasoning,
		// Thinking is a declaration, not a flag: an overlay that names no
		// thinking format says nothing about thinking and must not clear the
		// base ThinkingCanDisable=true. The whole block is taken from the
		// overlay as soon as it declares a format, mirroring the JS spread
		// where an absent key keeps the default.
		ThinkingCanDisable: base.ThinkingCanDisable,
		ThinkingOffType:    base.ThinkingOffType,
		ForcedToolChoice:   base.ForcedToolChoice,
		// Limits are a declaration, not a flag: an overlay naming no
		// contextWindow/maxOutput says nothing about them, so the base's
		// numbers survive. Without this, every provider and exact-model row
		// blanked the pattern table's limits and the substring table below
		// republished the family default instead.
		ContextWindow: base.ContextWindow,
		MaxOutput:     base.MaxOutput,
	}
	if overlay.ThinkingFormat != "" {
		res.ThinkingFormat = overlay.ThinkingFormat
		res.ThinkingCanDisable = overlay.ThinkingCanDisable
		res.ThinkingOffType = overlay.ThinkingOffType
		res.ThinkingRange = overlay.ThinkingRange
		res.ThinkingEffortSupported = overlay.ThinkingEffortSupported
		res.ForcedToolChoice = overlay.ForcedToolChoice
	}
	if overlay.ForcedToolChoice != nil {
		res.ForcedToolChoice = overlay.ForcedToolChoice
	}
	if overlay.ContextWindow != 0 {
		res.ContextWindow = overlay.ContextWindow
	}
	if overlay.MaxOutput != 0 {
		res.MaxOutput = overlay.MaxOutput
	}
	return res
}

// CapabilitiesDetail matches the serializable capabilities object expected by
// clients in /v1/models (upstream getCapabilitiesForModel: vision, pdf,
// audioInput, videoInput, imageOutput, audioOutput, search, tools, reasoning,
// thinkingFormat, thinkingCanDisable, thinkingRange, contextWindow, maxOutput).
