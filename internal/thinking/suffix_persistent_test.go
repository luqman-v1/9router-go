package thinking

import "testing"

// TestParseSuffixPersistent pins upstream decolua/9router@1424248de: the
// (persistent) suffix parses to a level intent (mapped to the wire effort
// "disabled" on the codex lane), not a discarded unknown token.
func TestParseSuffixPersistent(t *testing.T) {
	clean, intent := ParseSuffix("gpt-6.3-astra(persistent)")
	if clean != "gpt-6.3-astra" {
		t.Errorf("clean = %q, want gpt-6.3-astra", clean)
	}
	if intent == nil {
		t.Fatal("intent = nil, want a level intent")
	}
	if intent.Level != "persistent" {
		t.Errorf("intent.Level = %q, want persistent", intent.Level)
	}
}
