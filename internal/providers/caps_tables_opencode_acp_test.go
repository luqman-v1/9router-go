package providers

import "testing"

// The opencode-acp lane serves the same OpenCode free roster as the
// opencode/zen lanes, so its rows must carry the flags those lanes' canonical
// rows declare. The lane rows used to pin only Tools+limits, and step 1 of
// GetCapabilitiesForModel short-circuits on a lane row, so every id on this
// lane advertised non-reasoning (and, for the multimodal ids, non-vision) —
// the exact failure class the global exact rows exist to fix (issue #2923).
func TestOpenCodeACPRosterCarriesCanonicalFlags(t *testing.T) {
	cases := []struct {
		model string
		want  Capabilities
	}{
		{"big-pickle", Capabilities{Reasoning: true, ThinkingFormat: "openai"}},
		{"hy4-flash-free", Capabilities{Reasoning: true, ThinkingFormat: "openai"}},
		{"iceman-free", Capabilities{Reasoning: true, ThinkingFormat: "openai"}},
		{"nemotron-3.5-lightning-free", Capabilities{Reasoning: true, ThinkingFormat: "openai"}},
		{"nemotron-3.5-super-vl-free", Capabilities{Reasoning: true, ThinkingFormat: "openai", Vision: true}},
		{"mimo-v2.6-flash-free", Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true)}},
		{"muse-ember-1.1-free", Capabilities{Vision: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false)}},
	}
	for _, tc := range cases {
		InvalidateCapabilitiesCache()
		got := GetCapabilitiesForModel("opencode-acp", tc.model)
		if got.Reasoning != tc.want.Reasoning {
			t.Errorf("%s: Reasoning = %v, want %v", tc.model, got.Reasoning, tc.want.Reasoning)
		}
		if got.ThinkingFormat != tc.want.ThinkingFormat {
			t.Errorf("%s: ThinkingFormat = %q, want %q", tc.model, got.ThinkingFormat, tc.want.ThinkingFormat)
		}
		if got.Vision != tc.want.Vision {
			t.Errorf("%s: Vision = %v, want %v", tc.model, got.Vision, tc.want.Vision)
		}
		if got.AudioInput != tc.want.AudioInput {
			t.Errorf("%s: AudioInput = %v, want %v", tc.model, got.AudioInput, tc.want.AudioInput)
		}
		if got.VideoInput != tc.want.VideoInput {
			t.Errorf("%s: VideoInput = %v, want %v", tc.model, got.VideoInput, tc.want.VideoInput)
		}
		if got.ThinkingCanDisable != nil || tc.want.ThinkingCanDisable != nil {
			if got.CanDisableThinking() != tc.want.CanDisableThinking() {
				t.Errorf("%s: CanDisableThinking = %v, want %v", tc.model, got.CanDisableThinking(), tc.want.CanDisableThinking())
			}
		}
		// The lane's own windows stay pinned: they are smaller than the
		// canonical rows' for the ids the two disagree on.
	}
	InvalidateCapabilitiesCache()
	if cw := GetCapabilitiesForModel("opencode-acp", "big-pickle").ContextWindow; cw != 200000 {
		t.Errorf("big-pickle lane window = %d, want the lane's 200000", cw)
	}
	InvalidateCapabilitiesCache()
	if cw := GetCapabilitiesForModel("opencode-acp", "mimo-v2.6-flash-free").ContextWindow; cw != 200000 {
		t.Errorf("mimo-v2.6-flash-free lane window = %d, want the lane's 200000", cw)
	}
}
