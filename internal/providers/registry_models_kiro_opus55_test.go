package providers

import (
	"slices"
	"testing"
)

// Upstream decolua/9router@5f925cf9 publishes the Opus 5.5 family on Kiro
// (open-sse/providers/registry/kiro.js) as the four dotted ids below. This
// port's "kiro"/"kr" catalog stopped at claude-opus-5, so a Kiro request for
// any of them was refused as an unknown model while /v1/models never listed
// them.
//
// The windows are asserted per id rather than per family: the resolver walks
// provider override -> exact row -> pattern, and each step can disagree. The
// dotted ids whose exact row exists in caps_tables.go resolve there; anything
// that misses it would fall to the *claude*opus-5* pattern, which carries no
// window at all and publishes the 128000/4096 floor.
func TestKiroClaudeOpus55Catalog(t *testing.T) {
	opus55 := []struct{ id, name string }{
		{"claude-opus-5.5", "Claude Opus 5.5"},
		{"claude-opus-5.5-thinking", "Claude Opus 5.5 (Thinking)"},
		{"claude-opus-5.5-agentic", "Claude Opus 5.5 (Agentic)"},
		{"claude-opus-5.5-thinking-agentic", "Claude Opus 5.5 (Thinking + Agentic)"},
	}

	for _, lane := range []string{"kiro", "kr"} {
		catalog := GetProviderModels(lane)
		for _, m := range opus55 {
			if !slices.Contains(catalog, m.id) {
				t.Errorf("lane %q does not publish %q", lane, m.id)
			}
		}
	}

	for _, m := range opus55 {
		t.Run(m.id, func(t *testing.T) {
			InvalidateCapabilitiesCache()
			detail := GetCapabilitiesDetailForModel("kiro", m.id)
			if detail.ContextWindow != 1000000 || detail.MaxOutput != 128000 {
				t.Errorf("kiro/%s resolves (%d, %d), want (1000000, 128000)",
					m.id, detail.ContextWindow, detail.MaxOutput)
			}
			if detail.ThinkingFormat == nil || *detail.ThinkingFormat != "claude-adaptive" {
				t.Errorf("kiro/%s resolves thinkingFormat as %v, want claude-adaptive", m.id, detail.ThinkingFormat)
			}
		})
	}
}
