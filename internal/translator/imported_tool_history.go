package translator

import (
	"regexp"
)

// GeminiImportedHistorySignature is Google's documented marker for imported
// tool history: not a provider-issued signature, but an instruction to skip
// thought-signature validation on a functionCall the client replayed without
// one (upstream decolua/9router@3d81a6f66).
const GeminiImportedHistorySignature = "skip_thought_signature_validator"

var geminiImportedToolModel = regexp.MustCompile(`(?i)(?:^|/)gemini-(?:3|4|helium)(?:$|[-.(])`)

// geminiToolFallback returns the marker for the models Google documents it
// for, or "" when the model keeps the generic placeholder.
func geminiToolFallback(model string) string {
	if geminiImportedToolModel.MatchString(model) {
		return GeminiImportedHistorySignature
	}
	return ""
}

// antigravityToolFallback adds antigravity's own agent model to the same
// marker set.
func antigravityToolFallback(model string) string {
	if model == "gemini-pro-agent" {
		return GeminiImportedHistorySignature
	}
	return geminiToolFallback(model)
}

// completeImportedToolHistory stamps the marker on imported tool history in
// already-translated contents: a model turn whose FIRST functionCall carries
// the generic AG placeholder, immediately followed by the turn answering it
// (functionResponse with the same name, and the same id when both are set).
// Real signatures and current-turn calls keep whatever they carry.
func completeImportedToolHistory(contents []GeminiContent, fallback string) {
	if fallback == "" {
		return
	}
	for i := 0; i < len(contents)-1; i++ {
		if contents[i].Role != "model" {
			continue
		}
		first := -1
		for j, p := range contents[i].Parts {
			if p.FunctionCall != nil {
				first = j
				break
			}
		}
		if first < 0 || contents[i].Parts[first].ThoughtSignature != DefaultThinkingSignature {
			continue
		}
		call := contents[i].Parts[first].FunctionCall
		if call == nil || call.Name == "" {
			continue
		}
		if contents[i+1].Role != "user" {
			continue
		}
		for _, p := range contents[i+1].Parts {
			if p.FunctionResponse == nil || p.FunctionResponse.Name != call.Name {
				continue
			}
			if p.FunctionResponse.ID != "" && call.ID != "" && p.FunctionResponse.ID != call.ID {
				continue
			}
			contents[i].Parts[first].ThoughtSignature = fallback
			break
		}
	}
}
