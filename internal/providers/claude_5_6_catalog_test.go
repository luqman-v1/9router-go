package providers

import (
	"testing"

	"github.com/samber/lo"
)

// Upstream open-sse/providers/registry/claude.js (merged before v0.6.5,
// 2026-12-22) advertises claude-opus-5-6 and claude-sonnet-5-6 alongside the
// 5-5 rows, both with CLAUDE_5_6_CAPS: 1M context, 128k output,
// claude-adaptive thinking that cannot be disabled, and forcedToolChoice:false.
// Ported for #3024.
func TestClaude56CatalogParity(t *testing.T) {
	for _, provider := range []string{"claude", "cc"} {
		models := GetProviderModels(provider)
		if models == nil {
			t.Fatalf("provider %q has no catalog", provider)
		}
		for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
			if !lo.Contains(models, model) {
				t.Errorf("provider %q: model %q missing from catalog", provider, model)
			}
		}
	}
}

func TestClaude56Capabilities(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		caps := GetCapabilitiesForModel("claude", model)
		if caps.ContextWindow != 1000000 {
			t.Errorf("%s ContextWindow = %d, want 1000000", model, caps.ContextWindow)
		}
		if caps.MaxOutput != 128000 {
			t.Errorf("%s MaxOutput = %d, want 128000", model, caps.MaxOutput)
		}
		if caps.ThinkingFormat != "claude-adaptive" {
			t.Errorf("%s ThinkingFormat = %q, want claude-adaptive", model, caps.ThinkingFormat)
		}
		if caps.CanDisableThinking() {
			t.Errorf("%s: thinking must not be disable-able (upstream thinkingCanDisable:false)", model)
		}
		if caps.CanForceToolChoice() {
			t.Errorf("%s: forced tool_choice must be rejected (upstream forcedToolChoice:false)", model)
		}
	}
}
