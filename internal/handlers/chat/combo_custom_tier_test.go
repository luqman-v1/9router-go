package chat

import (
	"slices"
	"testing"

	"9router/proxy/internal/providers"
)

// A custom provider node's seat must not be demoted by the capability
// reorder. The registry tables hold no row for a custom node, so a missing
// flag (vision, tools) reads exactly like a declared incapability — and
// tier 2 sank every custom seat behind any registry member that declares
// the capability, overriding the operator's fallback order on every
// image/tool request even though the custom upstream answers fine when
// reached. Registry seats keep the full tiering: the control case floats a
// known-capable built-in in front of a known text-only one.
func TestReorderByCapabilities_CustomSeatKeepsItsPosition(t *testing.T) {
	prefixToNode := map[string]string{"bn": "openai-compatible-chat-bn"}
	required := map[string]bool{"vision": true, "tools": true}

	tests := []struct {
		name         string
		models       []string
		prefixToNode map[string]string
		want         []string
	}{
		{
			name:         "custom prefix seat first stays first",
			models:       []string{"bn/deepseek-v4-flash", "openai/gpt-4o"},
			prefixToNode: prefixToNode,
			want:         []string{"bn/deepseek-v4-flash", "openai/gpt-4o"},
		},
		{
			name:         "custom node id seat first stays first",
			models:       []string{"openai-compatible-chat-bn/deepseek-v4-flash", "openai/gpt-4o"},
			prefixToNode: nil,
			want:         []string{"openai-compatible-chat-bn/deepseek-v4-flash", "openai/gpt-4o"},
		},
		{
			name:         "custom seat second is not promoted either",
			models:       []string{"openai/gpt-4o", "bn/deepseek-v4-flash"},
			prefixToNode: prefixToNode,
			want:         []string{"openai/gpt-4o", "bn/deepseek-v4-flash"},
		},
		{
			name:         "custom seat floats above a known text-only built-in",
			models:       []string{"deepseek/deepseek-chat", "bn/deepseek-v4-flash"},
			prefixToNode: prefixToNode,
			want:         []string{"bn/deepseek-v4-flash", "deepseek/deepseek-chat"},
		},
		{
			name:         "control: registry text-only still sinks behind registry vision",
			models:       []string{"deepseek/deepseek-chat", "openai/gpt-4o"},
			prefixToNode: prefixToNode,
			want:         []string{"openai/gpt-4o", "deepseek/deepseek-chat"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := reorderByCapabilities(tt.models, required, tt.prefixToNode)
			if !slices.Equal(got, tt.want) {
				t.Errorf("reorderByCapabilities(%v) = %v, want %v", tt.models, got, tt.want)
			}
		})
	}
}

// The exported wrapper resolves aliases only; a custom prefix spelling is
// unknown to it, so the seat is still recognised as a custom node by its
// compatible-node id spelling and never demoted.
func TestReorderByCapabilities_CustomNodeIDSpellingViaWrapper(t *testing.T) {
	models := []string{"openai-compatible-chat-bn/deepseek-v4-flash", "openai/gpt-4o"}
	got := ReorderByCapabilities(models, map[string]bool{"vision": true, "tools": true})
	if !slices.Equal(got, models) {
		t.Errorf("ReorderByCapabilities(%v) = %v, want order preserved", models, got)
	}
}

// Capabilities an operator declares for a custom node's model are stored
// under the node id (the provider page's storage key), while combo seats
// carry the display prefix. The satisfaction check must resolve the prefix
// to the node id or a declared vision-capable custom model reads incapable
// — the capacity pool then injects in front of a combo that already covers
// the request, and the legacy-media strip discards history the seat could
// have served.
func TestModelSatisfiesHardMapped_CustomCapsUnderNodeID(t *testing.T) {
	providers.SetCustomModelCaps("openai-compatible-chat-bn", "some-custom-model", providers.Capabilities{Vision: true})
	defer providers.ClearCustomModelCaps()

	prefixToNode := map[string]string{"bn": "openai-compatible-chat-bn"}

	if !modelSatisfiesHardMapped("bn/some-custom-model", []string{"vision"}, prefixToNode) {
		t.Error("mapped custom prefix seat should satisfy vision via the node-id caps")
	}
	if modelSatisfiesHard("bn/some-custom-model", []string{"vision"}) {
		t.Error("unmapped prefix spelling must miss node-id caps (documents why the map is threaded)")
	}
	if !modelSatisfiesHard("openai-compatible-chat-bn/some-custom-model", []string{"vision"}) {
		t.Error("node-id spelling should satisfy vision without a map")
	}
}
