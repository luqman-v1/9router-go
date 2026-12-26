package providers

import (
	"reflect"
	"testing"
)

// TestMuseEmberAdvertisesMaxEffort pins upstream a5d7cf858: muse-ember models
// advertise the full effort set including "max" on every lane that serves
// them, instead of falling to the built-in openai set that clamps max to
// xhigh. ThinkingCanDisable is false for muse-ember, so "none" never appears.
func TestMuseEmberAdvertisesMaxEffort(t *testing.T) {
	want := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	for _, provider := range []string{"opencode", "opencode-go", "openrouter"} {
		for _, model := range []string{"muse-ember-1.1-free", "muse-ember-1.0"} {
			got := GetThinkingLevels(provider, model)
			if got == nil {
				t.Fatalf("GetThinkingLevels(%q, %q) = nil, want a level set", provider, model)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("GetThinkingLevels(%q, %q) = %v, want %v", provider, model, got, want)
			}
		}
	}
}
