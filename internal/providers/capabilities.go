package providers

import (
	"strings"
	"sync"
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
	Reasoning   bool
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

var (
	tokenLimitsCacheMu  sync.RWMutex
	tokenLimitsCache    = make(map[unique.Handle[string]][2]int)
	tokenLimitsCacheMax = 20000
)

// GetModelTokenLimits returns the context window and maximum output tokens for a model.
func GetModelTokenLimits(model string) (contextWindow int, maxOutput int) {
	key := unique.Make(model)
	tokenLimitsCacheMu.RLock()
	if cached, ok := tokenLimitsCache[key]; ok {
		tokenLimitsCacheMu.RUnlock()
		return cached[0], cached[1]
	}
	tokenLimitsCacheMu.RUnlock()
	res := lookupModelTokenLimits(model)
	tokenLimitsCacheMu.Lock()
	if len(tokenLimitsCache) >= tokenLimitsCacheMax {
		tokenLimitsCache = make(map[unique.Handle[string]][2]int, tokenLimitsCacheMax)
	}
	tokenLimitsCache[key] = res
	tokenLimitsCacheMu.Unlock()
	return res[0], res[1]
}

// providerCapabilityKeys returns the published provider id first, then its
// canonical id. The static capability tables are keyed by canonical ids, but
// /v1/models publishes short aliases (`oc`, `cf`, ...), so an alias-only lookup
// silently skipped the provider's own limits and inherited a generic guess.
func providerCapabilityKeys(provider string) []string {
	keys := []string{provider}
	if canonical := ResolveAlias(provider); canonical != "" && canonical != provider {
		keys = append(keys, canonical)
	}
	return keys
}

// lookupProviderTokenLimits returns the limits a provider declares for a model,
// or (0, 0) when it declares none. It tries the published id and its canonical
// id so an alias sees the same provider-qualified declaration.
func lookupProviderTokenLimits(provider, model string) (contextWindow, maxOutput int) {
	base := model
	if _, after, found := strings.CutLast(model, "/"); found {
		base = after
	}
	for _, key := range providerCapabilityKeys(provider) {
		byModel, ok := providerTokenLimits[strings.ToLower(key)]
		if !ok {
			continue
		}
		if limits, found := byModel[base]; found {
			return limits[0], limits[1]
		}
		if limits, found := byModel[model]; found {
			return limits[0], limits[1]
		}
	}
	return 0, 0
}

// lookupCanonicalStaticLimits copies only the token limits from the canonical
// provider's static capability entry when the published alias has none. It must
// not copy thinking shape or modalities: those stay keyed by the published id,
// which is what the thinking-level fixtures assert.
func lookupCanonicalStaticLimits(provider, model string) (contextWindow, maxOutput int) {
	canonical := ResolveAlias(provider)
	if canonical == "" || canonical == provider {
		return 0, 0
	}
	pCaps, ok := providerCapabilities[canonical]
	if !ok {
		return 0, 0
	}
	baseModel := model
	if _, after, found := strings.CutLast(model, "/"); found {
		baseModel = after
	}
	if c, found := pCaps[model]; found {
		return c.ContextWindow, c.MaxOutput
	}
	if c, found := pCaps[baseModel]; found {
		return c.ContextWindow, c.MaxOutput
	}
	return 0, 0
}

func lookupModelTokenLimits(model string) [2]int {
	m := strings.ToLower(model)

	switch {
	case strings.Contains(m, "gpt-5.4-mini") || strings.Contains(m, "gpt-5.4-nano"):
		return [2]int{400000, 128000}
	case strings.Contains(m, "gpt-5.4") || strings.Contains(m, "gpt-5.5") || strings.Contains(m, "gpt-5.6") || strings.Contains(m, "gpt-6"):
		return [2]int{1050000, 128000}
	case strings.Contains(m, "deepseek-v4.1-flash") || strings.Contains(m, "deepseek-v4-flash"):
		return [2]int{1000000, 128000}
	case strings.Contains(m, "gemini-1.5") || strings.Contains(m, "gemini-2.0") || strings.Contains(m, "gemini-2.5") || strings.Contains(m, "gemini-3") || strings.Contains(m, "gemini-4") || strings.Contains(m, "gemini-argon") || strings.Contains(m, "glm-5.3-flash"):
		return [2]int{1048576, 65536}
	case strings.Contains(m, "grok-4.7"):
		return [2]int{500000, 500000}
	case strings.Contains(m, "grok-4.5") || strings.Contains(m, "grok-4.6"):
		return [2]int{524288, 32768}
	case strings.Contains(m, "claude-3") || strings.Contains(m, "claude-sonnet") || strings.Contains(m, "claude-opus") || strings.Contains(m, "claude-haiku"):
		return [2]int{200000, 8192}
	case strings.Contains(m, "gpt-4o") || strings.Contains(m, "gpt-4-turbo") || strings.Contains(m, "gpt-4.1") || strings.Contains(m, "gpt-5"):
		return [2]int{128000, 16384}
	case strings.Contains(m, "solar-pro") || strings.Contains(m, "longcat"):
		return [2]int{200000, 32000}
	case strings.Contains(m, "o1") || strings.Contains(m, "o3"):
		return [2]int{200000, 100000}
	case strings.Contains(m, "deepseek") || strings.Contains(m, "qwen") || strings.Contains(m, "glm") || strings.Contains(m, "kimi"):
		return [2]int{131072, 8192}
	// MiMo V2.5/V2.6 declare 1M/128k upstream (*mimo*v2.5*, *mimo*v2.6*); the
	// generic `*mimo*` row stays at 262144/131072, so only the numbered
	// families belong here.
	case strings.Contains(m, "mimo-v2.6") || strings.Contains(m, "mimo-v2.5"):
		return [2]int{1048576, 131072}
	default:
		return [2]int{128000, 4096}
	}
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
		if pCaps, ok := providerCapabilities[provider]; ok {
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
	// declaring its kind (vertex, ag) and the eight mimo pairs on
	// xiaomi-tokenplan / xmtp.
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
	caps, ok := providerCapabilities[provider]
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
	if !overlay.Tools {
		// if specifically disabled (Tools is true by default usually, but we check if we need to turn it off)
		// Wait, the merge logic in JS is { ...DEFAULT, ...caps }.
		// So if overlay sets tools: false, it should be false.
		// In Go, bool zero value is false. So we can't tell if overlay didn't set it, or set it to false.
		// However, in our hardcoded maps above, I explicitly included Tools: true for all that have it,
		// and we can assume any overlay boolean that is `false` is meant to be false if it differs from default.
		// Actually, to make it simple, let's just use the overlay if it has truthy values, except Tools which we default to true.
		// Let's just do a naive merge.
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
		Tools:       overlay.Tools, // We made sure to set Tools:true in all overlays where it applies. If it's omitted, it becomes false. Wait, DefaultCapabilities has Tools=true. Let's make sure our maps above have Tools:true for everything except gpt-image-1.
		Reasoning:   base.Reasoning || overlay.Reasoning,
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
type CapabilitiesDetail struct {
	Vision                  bool    `json:"vision"`
	PDF                     bool    `json:"pdf"`
	AudioInput              bool    `json:"audioInput"`
	VideoInput              bool    `json:"videoInput"`
	ImageOutput             bool    `json:"imageOutput"`
	AudioOutput             bool    `json:"audioOutput"`
	Search                  bool    `json:"search"`
	Tools                   bool    `json:"tools"`
	Reasoning               bool    `json:"reasoning"`
	Jailbreak               bool    `json:"jailbreak"`
	ThinkingFormat          *string `json:"thinkingFormat"`
	ThinkingCanDisable      bool    `json:"thinkingCanDisable"`
	ThinkingRange           any     `json:"thinkingRange"`
	ThinkingEffortSupported bool    `json:"thinkingEffortSupported"`
	ThinkingOffType         string  `json:"thinkingOffType,omitempty"`
	ForcedToolChoice        *bool   `json:"forcedToolChoice,omitempty"`
	ContextWindow           int     `json:"contextWindow,omitempty"`
	MaxOutput               int     `json:"maxOutput,omitempty"`
}

// ComboCapabilities is the aggregated block upstream publishes for a combo
// (aggregateComboCapabilities). It is deliberately a different type: the union
// drops thinkingEffortSupported, booleans fold with `some` — except tools, which
// requires *every* leaf to support it — the thinking fields come from the first
// leaf, the context window is the narrowest leaf and maxOutput the narrowest
// positive leaf (zero/unbounded never wins unless every leaf is unbounded).
type ComboCapabilities struct {
	Vision             bool    `json:"vision"`
	PDF                bool    `json:"pdf"`
	AudioInput         bool    `json:"audioInput"`
	VideoInput         bool    `json:"videoInput"`
	ImageOutput        bool    `json:"imageOutput"`
	AudioOutput        bool    `json:"audioOutput"`
	Search             bool    `json:"search"`
	Tools              bool    `json:"tools"`
	Reasoning          bool    `json:"reasoning"`
	ThinkingFormat     *string `json:"thinkingFormat"`
	ThinkingCanDisable bool    `json:"thinkingCanDisable"`
	ThinkingRange      any     `json:"thinkingRange"`
	ContextWindow      int     `json:"contextWindow"`
	MaxOutput          int     `json:"maxOutput"`
}

// AggregateComboCapabilities folds leaf capability blocks with upstream's exact
// rules. An empty list yields no aggregate.
func AggregateComboCapabilities(leaves []CapabilitiesDetail) (ComboCapabilities, bool) {
	if len(leaves) == 0 {
		return ComboCapabilities{}, false
	}
	first := leaves[0]
	merged := ComboCapabilities{
		Reasoning:          first.Reasoning,
		ThinkingFormat:     first.ThinkingFormat,
		ThinkingCanDisable: first.ThinkingCanDisable,
		ThinkingRange:      first.ThinkingRange,
		ContextWindow:      first.ContextWindow,
		MaxOutput:          first.MaxOutput,
		Tools:              true,
	}
	for _, leaf := range leaves {
		merged.Vision = merged.Vision || leaf.Vision
		merged.PDF = merged.PDF || leaf.PDF
		merged.AudioInput = merged.AudioInput || leaf.AudioInput
		merged.VideoInput = merged.VideoInput || leaf.VideoInput
		merged.ImageOutput = merged.ImageOutput || leaf.ImageOutput
		merged.AudioOutput = merged.AudioOutput || leaf.AudioOutput
		merged.Search = merged.Search || leaf.Search
		merged.Tools = merged.Tools && leaf.Tools
		if leaf.ContextWindow > 0 && (merged.ContextWindow == 0 || leaf.ContextWindow < merged.ContextWindow) {
			merged.ContextWindow = leaf.ContextWindow
		}
		if leaf.MaxOutput > 0 && (merged.MaxOutput == 0 || leaf.MaxOutput < merged.MaxOutput) {
			merged.MaxOutput = leaf.MaxOutput
		}
	}
	return merged, true
}

// GetCapabilitiesDetailForModel returns the full JSON-serializable capabilities
// map for /v1/models, matching upstream's key set and its
// context_length / max_completion_tokens mirrors.
func GetCapabilitiesDetailForModel(provider, model string) CapabilitiesDetail {
	caps := GetCapabilitiesForModel(provider, model)
	// Each level only fills what is still unset, so a source that declares
	// just one of the two numbers does not block the next level from
	// answering the other. Order is most specific first:
	//
	//   1. a custom row that declares contextWindow/maxOutput — the operator's
	//      own declaration for this exact endpoint,
	//   2. a provider-qualified limit declaration (providerTokenLimits),
	//   3. a provider entry that declares its own limits (CommandCode, the
	//      codebuddy catalogs) — the gateway's own number,
	//   4. the models.dev-synced catalog keyed by provider + model — the
	//      authoritative per-gateway figure,
	//   5. whatever GetCapabilitiesForModel already resolved, which past this
	//      point can only be a pattern-table guess,
	//   6. the substring table,
	//   7. the 128k floor.
	//
	// The catalog has to outrank the pattern table even when the pattern
	// already filled ContextWindow: `*glm-5.3*` hardcodes 1000000/128000, but
	// OpenCode's free tier serves the same weights with a 200000/32000 window.
	// Letting the pattern win published 1M for a 200k endpoint, so clients
	// budgeted five times the context the gateway would actually accept.
	var cw, maxOut int
	fill := func(c, m int) {
		if cw == 0 && c > 0 {
			cw = c
		}
		if maxOut == 0 && m > 0 {
			maxOut = m
		}
	}

	if custom, ok := lookupCustomModelCaps(provider, model); ok {
		fill(custom.ContextWindow, custom.MaxOutput)
	}
	if c, m := lookupProviderTokenLimits(provider, model); c > 0 || m > 0 {
		fill(c, m)
	}
	if pCaps, ok := providerCapabilities[provider]; ok {
		baseModel := model
		if _, after, found := strings.CutLast(model, "/"); found {
			baseModel = after
		}
		if c, found := pCaps[model]; found {
			fill(c.ContextWindow, c.MaxOutput)
		} else if c, found := pCaps[baseModel]; found {
			fill(c.ContextWindow, c.MaxOutput)
		}
	}
	if c, m := lookupCanonicalStaticLimits(provider, model); c > 0 || m > 0 {
		fill(c, m)
	}
	if c, m := GetCatalogLimits(provider, model); c > 0 || m > 0 {
		fill(c, m)
	}
	fill(caps.ContextWindow, caps.MaxOutput)
	if c, m := GetModelTokenLimits(model); c > 0 || m > 0 {
		fill(c, m)
	}
	if c, m := GetModelTokenLimits(provider + "/" + model); c > 0 || m > 0 {
		fill(c, m)
	}
	if cw == 0 {
		cw = 128000
	}
	var thinkingFormat *string
	if caps.ThinkingFormat != "" {
		f := caps.ThinkingFormat
		thinkingFormat = &f
	}
	var thinkingRange any
	if caps.ThinkingRange != nil {
		thinkingRange = caps.ThinkingRange
	}
	return finishCapsDetail(caps, cw, maxOut, thinkingFormat, thinkingRange, provider, model)
}

// finishCapsDetail assembles the wire block and stamps the operator's pinned
// fields on last, so a number the chain above resolved cannot override a
// declaration made on purpose.
func finishCapsDetail(caps Capabilities, cw, maxOut int, thinkingFormat *string, thinkingRange any, provider, model string) CapabilitiesDetail {
	detail := CapabilitiesDetail{
		Vision:                  caps.Vision,
		PDF:                     caps.PDF,
		AudioInput:              caps.AudioInput,
		VideoInput:              caps.VideoInput,
		ImageOutput:             caps.ImageOutput,
		AudioOutput:             caps.AudioOutput,
		Search:                  caps.Search,
		Tools:                   caps.Tools,
		Reasoning:               caps.Reasoning,
		Jailbreak:               caps.Jailbreak || IsJailbreakModel(model),
		ThinkingFormat:          thinkingFormat,
		ThinkingCanDisable:      caps.CanDisableThinking(),
		ThinkingRange:           thinkingRange,
		ThinkingEffortSupported: caps.ThinkingEffortSupported,
		ThinkingOffType:         caps.ThinkingOffType,
		ForcedToolChoice:        caps.ForcedToolChoice,
		ContextWindow:           cw,
		MaxOutput:               maxOut,
	}
	LookupModelCapsOverride(provider, model).applyToDetail(&detail)
	return detail
}

// lookupCustomModelCaps resolves a custom model row by its exact id first and
// by its bare id second, mirroring the two-key shape SetCustomModelCaps writes.
func lookupCustomModelCaps(provider, model string) (Capabilities, bool) {
	if caps, ok := GetCustomModelCaps(provider, model); ok {
		return caps, true
	}
	if _, after, ok := strings.CutLast(model, "/"); ok {
		return GetCustomModelCaps(provider, after)
	}
	return Capabilities{}, false
}

// applyCustomCaps merges a custom model's saved block. Every modality flag is
// additive, the same way the synced catalog overlay is: a custom row can only
// turn a capability on, never off. The token limits are the exception — they
// are a declaration, so a declared number replaces whatever the substring
// table guessed, and zero means "not declared" and leaves the table alone.
func applyCustomCaps(dst *Capabilities, custom Capabilities) {
	if custom.Vision {
		dst.Vision = true
	}
	if custom.PDF {
		dst.PDF = true
	}
	if custom.AudioInput {
		dst.AudioInput = true
	}
	if custom.VideoInput {
		dst.VideoInput = true
	}
	if custom.ImageOutput {
		dst.ImageOutput = true
	}
	if custom.AudioOutput {
		dst.AudioOutput = true
	}
	if custom.Search {
		dst.Search = true
	}
	if custom.Tools {
		dst.Tools = true
	}
	if custom.Reasoning {
		dst.Reasoning = true
	}
	if custom.Jailbreak {
		dst.Jailbreak = true
	}
	if custom.ContextWindow != 0 {
		dst.ContextWindow = custom.ContextWindow
	}
	if custom.MaxOutput != 0 {
		dst.MaxOutput = custom.MaxOutput
	}
}
