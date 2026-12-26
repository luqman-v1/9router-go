package providers

import "testing"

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
	if got := GetThinkingLevels("codex", "gpt-6.2-sol"); got[len(got)-1] == "persistent" {
		t.Errorf("GetThinkingLevels(codex, gpt-6.2-sol) ends with persistent: %v", got)
	}
}
