package chat

import "testing"

// TestModelDisabledStar pins the upstream 7c6e4c5a1 sentinel: a "*" entry in a
// provider's disabledModels list disables every model of that provider, so a
// hand-edited or imported settings row carrying "*" keeps its operator intent
// instead of being ignored as an unknown model id.
func TestModelDisabledStar(t *testing.T) {
	disabled := map[string]map[string]bool{
		"cx":     {"*": true},
		"nvidia": {"nvidia/parakeet-ctc-1.1b-asr": true},
	}
	if !modelDisabled(disabled, "cx", "gpt-6.3-astra") {
		t.Error(`modelDisabled(cx, gpt-6.3-astra) = false with a "*" entry, want true`)
	}
	if !modelDisabled(disabled, "cx", "gpt-6.2-sol") {
		t.Error(`modelDisabled(cx, gpt-6.2-sol) = false with a "*" entry, want true`)
	}
	if modelDisabled(disabled, "nvidia", "gpt-6.2-sol") {
		t.Error("modelDisabled(nvidia, gpt-6.2-sol) = true without a star entry, want false")
	}
	if !modelDisabled(disabled, "nvidia", "nvidia/parakeet-ctc-1.1b-asr") {
		t.Error("modelDisabled(nvidia, explicit id) = false, want true")
	}
	if modelDisabled(disabled, "gemini", "gemini-3.8-flash") {
		t.Error("modelDisabled(gemini, ...) = true with no disabledModels row, want false")
	}
}
