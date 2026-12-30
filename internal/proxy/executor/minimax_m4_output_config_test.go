package executor

import (
	"testing"

	json "encoding/json/v2"
)

// M4 accepts output_config.effort on the direct API-key lane while older
// MiniMax models still reject it (upstream 7bf4dac6). Both strip points must
// agree: the translated lane (EnsureClaudeMessagesFor) and the Claude
// passthrough lane (stripMinimaxOutputConfigFor via ForwardMinimaxCode).
func TestMiniMaxM4KeepsOutputConfig(t *testing.T) {
	body := []byte(`{"model":"MiniMax-M4","messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"high"}}`)

	for _, provider := range []string{"minimax", "minimax-cn"} {
		out := EnsureClaudeMessagesFor(body, provider, "MiniMax-M4")
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("%s: unmarshal: %v", provider, err)
		}
		oc, ok := m["output_config"].(map[string]any)
		if !ok || oc["effort"] != "high" {
			t.Errorf("%s/MiniMax-M4 output_config = %v, want effort high kept", provider, m["output_config"])
		}
	}

	// A legacy model on the same lane still drops it.
	legacy := []byte(`{"model":"MiniMax-M3","messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"high"}}`)
	out := EnsureClaudeMessagesFor(legacy, "minimax", "MiniMax-M3")
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("legacy: unmarshal: %v", err)
	}
	if _, exists := m["output_config"]; exists {
		t.Errorf("legacy MiniMax-M3 output_config kept, want dropped: %v", m["output_config"])
	}

	// Passthrough lane: M4 untouched, legacy stripped.
	got := stripMinimaxOutputConfigFor(body, "MiniMax-M4")
	if string(got) != string(body) {
		t.Errorf("passthrough M4 changed body: %s", got)
	}
	gotLegacy := stripMinimaxOutputConfigFor(legacy, "MiniMax-M3")
	var lm map[string]any
	if err := json.Unmarshal(gotLegacy, &lm); err != nil {
		t.Fatalf("passthrough legacy: unmarshal: %v", err)
	}
	if _, exists := lm["output_config"]; exists {
		t.Errorf("passthrough legacy output_config kept, want dropped")
	}
}
