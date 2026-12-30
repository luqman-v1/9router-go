package thinking

import "testing"

// TestKiroEffortBudget proves a client's OpenAI reasoning_effort reaches Kiro as
// a concrete thinking budget on additionalModelRequestFields (upstream
// decolua/9router 3e57bfc2). Kiro answers 200 with no reasoning content when the
// request carries thinking.type "adaptive" or output_config.effort, so only an
// enabled budget reaches the client at all.
func TestKiroEffortBudget(t *testing.T) {
	tests := []struct {
		name   string
		body   map[string]any
		model  string
		budget int // 0 means no additionalModelRequestFields at all
	}{
		{name: "minimal", body: map[string]any{"reasoning_effort": "minimal"}, model: "claude-opus-5", budget: 512},
		{name: "low", body: map[string]any{"reasoning_effort": "low"}, model: "claude-opus-5", budget: 1024},
		{name: "medium", body: map[string]any{"reasoning_effort": "medium"}, model: "claude-opus-5", budget: 8192},
		{name: "high", body: map[string]any{"reasoning_effort": "high"}, model: "claude-opus-5", budget: 24576},
		{name: "xhigh clamps to the Kiro ceiling", body: map[string]any{"reasoning_effort": "xhigh"}, model: "claude-opus-5", budget: KiroThinkingBudgetMax},
		{name: "max clamps to the Kiro ceiling", body: map[string]any{"reasoning_effort": "max"}, model: "claude-opus-5", budget: KiroThinkingBudgetMax},
		{name: "responses dialect", body: map[string]any{"reasoning": map[string]any{"effort": "high"}}, model: "claude-opus-5", budget: 24576},
		{name: "explicit client budget", body: map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 2048.0}}, model: "claude-opus-5", budget: 2048},
		{name: "defaults a future model id", body: map[string]any{"reasoning_effort": "high"}, model: "claude-sonnet-4.60", budget: 24576},
		{name: "no effort injects nothing", body: map[string]any{"messages": []any{}}, model: "claude-opus-5"},
		{name: "disabled effort injects nothing", body: map[string]any{"reasoning_effort": "none"}, model: "claude-opus-5"},
		{name: "legacy 4.5 rejects the fields", body: map[string]any{"reasoning_effort": "high"}, model: "claude-opus-4.5"},
		{name: "gpt keeps the reasoning path", body: map[string]any{"reasoning_effort": "high"}, model: "gpt-5.6-sol"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.body
			Apply(body, "openai", "kiro", tt.model, nil)
			fields, ok := body["additionalModelRequestFields"].(map[string]any)
			if tt.budget == 0 {
				if ok {
					t.Fatalf("additionalModelRequestFields = %v, want none", fields)
				}
				return
			}
			if !ok {
				t.Fatalf("missing additionalModelRequestFields, body = %v", body)
			}
			th, ok := fields["thinking"].(map[string]any)
			if !ok {
				t.Fatalf("thinking = %v, want a map", fields["thinking"])
			}
			if th["type"] != "enabled" {
				t.Errorf("thinking.type = %v, want enabled", th["type"])
			}
			if got := th["budget_tokens"]; got != tt.budget {
				t.Errorf("budget_tokens = %v, want %d", got, tt.budget)
			}
		})
	}
}
