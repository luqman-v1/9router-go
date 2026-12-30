package providers

import "strings"

func isCommandCodeGoatProvider(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "commandcode-goat" || p == "cmc-goat"
}

// CommandcodeGoatTarget returns the lane a model is declared on, defaulting to
// the chat lane for an id the feed does not publish (a model released after
// this snapshot). The default matches what the endpoint's own error suggests:
// only Claude ids are Messages-exclusive.
func CommandcodeGoatTarget(model string) string {
	if mf, ok := commandcodeGoatModelFormats[model]; ok && mf.TargetFormat != "" {
		return mf.TargetFormat
	}
	return FormatOpenAI
}

// CommandcodeGoatModels returns the catalogue the feed published, in feed order.
func CommandcodeGoatModels() []string { return commandcodeGoatModels }

func commandCodeGoatCapabilities(model string) Capabilities {
	res := DefaultCapabilities
	res.Tools = true
	// The docs' answer on modalities: "Text and images. Audio, file, and
	// document parts are rejected by the schema. Pick a model without vision
	// and the upstream provider returns its own error, we don't pre-gate per
	// model." So vision is declared for the lane and the upstream decides.
	res.Vision = true
	res.Reasoning = true
	if CommandcodeGoatTarget(model) == FormatClaude {
		// The Messages lane is the Anthropic wire, so the thinking control has
		// to be the Anthropic one rather than an OpenAI reasoning_effort the
		// lane's schema does not carry.
		res.ThinkingFormat = "claude-adaptive"
	} else {
		res.ThinkingFormat = "openai"
	}
	res.ContextWindow = commandcodeGoatContextWindows[model]
	return res
}
