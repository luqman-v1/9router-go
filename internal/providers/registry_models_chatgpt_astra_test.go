package providers

import "testing"

// TestChatgptPlanListsGpt63Astra pins the ChatGPT plan provider's static
// model list to upstream decolua/9router@467e8ed7 (v0.6.2): the plan list
// gained gpt-6.3-astra, listed ahead of gpt-6.2-sol. The codex lane was
// updated by an earlier commit and already carried the id; only the plan
// entry was missing. The id's pricing and capability rows (272K window) are
// shared and already exist, so the resolved window is asserted here rather
// than trusting the floor (AGENTS.md §3.E).
func TestChatgptPlanListsGpt63Astra(t *testing.T) {
	models := ProviderModels["chatgpt"]
	idx := -1
	for i, m := range models {
		if m == "gpt-6.3-astra" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("chatgpt plan catalog does not publish gpt-6.3-astra (upstream decolua/9router@467e8ed7)")
	}
	if idx != 0 {
		t.Errorf("gpt-6.3-astra sits at index %d, want 0 (upstream lists it ahead of gpt-6.2-sol)", idx)
	}
	InvalidateCapabilitiesCache()
	d := GetCapabilitiesDetailForModel("chatgpt", "gpt-6.3-astra")
	if d.ContextWindow != 272000 {
		t.Errorf("chatgpt/gpt-6.3-astra contextWindow = %d, want the declared 272000", d.ContextWindow)
	}
}
