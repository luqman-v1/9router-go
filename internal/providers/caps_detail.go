package providers

import (
	"strings"
)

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

// applyCustomCaps merges a custom model's saved block. Modality flags are
// additive, the same way the synced catalog overlay is: a custom row can only
// turn a capability on, never off. Declared values are the exceptions — token
// limits and the tri-state forced-tool-choice declaration replace the resolved
// value when present, while zero/nil still means "not declared".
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
	if custom.ForcedToolChoice != nil {
		dst.ForcedToolChoice = custom.ForcedToolChoice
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
