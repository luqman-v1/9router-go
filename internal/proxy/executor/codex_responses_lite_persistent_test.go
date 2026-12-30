package executor

import "testing"

func TestApplyCodexLiteReasoningPersistent(t *testing.T) {
	req := map[string]any{"reasoning": map[string]any{"effort": "persistent"}}
	applyCodexLiteReasoning(req)
	if got := req["reasoning"].(map[string]any)["effort"]; got != "disabled" {
		t.Errorf("persistent effort forwarded verbatim: got %v, want disabled", got)
	}

	req = map[string]any{"reasoning": map[string]any{"effort": "medium"}}
	applyCodexLiteReasoning(req)
	if got := req["reasoning"].(map[string]any)["effort"]; got != "medium" {
		t.Errorf("medium effort rewritten: got %v, want medium", got)
	}

	req = map[string]any{}
	applyCodexLiteReasoning(req)
	if got := req["reasoning"].(map[string]any)["effort"]; got != codexResponsesLiteDefaultEffort {
		t.Errorf("absent effort not defaulted: got %v, want %v", got, codexResponsesLiteDefaultEffort)
	}
}
