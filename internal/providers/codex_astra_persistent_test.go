package providers

import "testing"

// TestCodexAstraPersistentLevels pins upstream decolua/9router@1424248de:
// gpt-6.3-astra advertises the "persistent" effort above the plain gpt-6 set.
func TestCodexAstraPersistentLevels(t *testing.T) {
	want := []string{"low", "medium", "high", "xhigh", "max", "persistent"}
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.3-astra[1m]"} {
		got := GetThinkingLevels("codex", model)
		if got == nil {
			t.Fatalf("GetThinkingLevels(codex, %q) = nil, want the astra set", model)
		}
		if len(got) != len(want) || got[len(got)-1] != "persistent" {
			t.Errorf("GetThinkingLevels(codex, %q) = %v, want %v", model, got, want)
		}
	}
	// A sibling without the level keeps the plain set: persistent must not
	// leak to models whose declared set lacks it.
	if got := GetThinkingLevels("codex", "gpt-6.2-sol"); got[len(got)-1] == "persistent" {
		t.Errorf("GetThinkingLevels(codex, gpt-6.2-sol) ends with persistent: %v", got)
	}
}
