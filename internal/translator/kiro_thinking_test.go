package translator

import "testing"

// TestOpenAIToKiro_CarriesThinkingFields proves the envelope keeps the
// additionalModelRequestFields the thinking pass wrote: Kiro reads the budget
// there, and the translator builds the payload from scratch (upstream
// decolua/9router 3e57bfc2).
func TestOpenAIToKiro_CarriesThinkingFields(t *testing.T) {
	out, err := OpenAIToKiro(
		[]byte(`{"model":"claude-opus-5","messages":[{"role":"user","content":"hi"}],`+
			`"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":24576}}}`),
		KiroTranslateOptions{Model: "claude-opus-5"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	fields, ok := m["additionalModelRequestFields"].(map[string]any)
	if !ok {
		t.Fatalf("additionalModelRequestFields missing, envelope = %v", m)
	}
	th, _ := fields["thinking"].(map[string]any)
	if th["type"] != "enabled" || th["budget_tokens"] != 24576.0 {
		t.Errorf("thinking = %v, want {enabled 24576}", th)
	}

	// A request the pass did not touch must not gain the key.
	out, err = OpenAIToKiro([]byte(`{"model":"claude-opus-5","messages":[{"role":"user","content":"hi"}]}`), KiroTranslateOptions{Model: "claude-opus-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := decodeKiro(t, out)["additionalModelRequestFields"]; ok {
		t.Error("additionalModelRequestFields injected with no client effort")
	}
}
