package providers

import "testing"

// Upstream open-sse/providers/capabilities.js sets forcedToolChoice:false on
// the whole claude 5.5 family (and thinkingOffType:"between_tools" on the
// sonnet 5.5 ids): Anthropic answers a forced tool_choice (any / a named tool)
// with a 400 on these models. The Claude request builder reads both flags
// (claude_fingerprint.go, executor/claude_messages_normalize.go), so a row
// that leaves them unset sends the pinned choice straight to the 400.
func TestClaude55ToolChoiceCapabilities(t *testing.T) {
	opus := []string{"claude-opus-5-5", "claude-opus-5-5-thinking", "claude-opus-5-5-max", "claude-opus-5-5-high", "claude-opus-5-5-medium", "claude-opus-5-5-low"}
	for _, model := range opus {
		caps := GetCapabilitiesForModel("claude", model)
		if caps.CanForceToolChoice() {
			t.Errorf("%s: forced tool_choice must be rejected (upstream forcedToolChoice:false)", model)
		}
	}
	sonnet := []string{"claude-sonnet-5-5", "claude-sonnet-5-5-thinking", "claude-sonnet-5-5-high", "claude-sonnet-5-5-medium", "claude-sonnet-5-5-low", "claude-sonnet-5-5-max"}
	for _, model := range sonnet {
		caps := GetCapabilitiesForModel("claude", model)
		if caps.CanForceToolChoice() {
			t.Errorf("%s: forced tool_choice must be rejected (upstream forcedToolChoice:false)", model)
		}
		if caps.ThinkingOffType != "between_tools" {
			t.Errorf("%s ThinkingOffType = %q, want between_tools (upstream thinkingOffType)", model, caps.ThinkingOffType)
		}
	}
}
