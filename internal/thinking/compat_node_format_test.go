package thinking

import "testing"

// A custom OpenAI-compatible node's endpoint never declared the vendor
// dialect a model-name pattern implies, so strict endpoints answer 400 to
// the emitted "thinking" field (#3243). On those nodes the format is the
// generic OpenAI one regardless of the model's pattern caps; the vendor
// providers themselves keep their dialect.
func TestCompatNodeIgnoresVendorDialect(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		body     map[string]any
	}{
		{
			name:     "deepseek model",
			provider: "openai-compatible-chat-test",
			model:    "deepseek-v4-flash",
			body:     map[string]any{"model": "deepseek-v4-flash", "thinking": map[string]any{"type": "enabled", "budget_tokens": 8000}},
		},
		{
			name:     "glm model",
			provider: "openai-compatible-chat-test",
			model:    "glm-4.6v",
			body:     map[string]any{"model": "glm-4.6v", "reasoning_effort": "high"},
		},
		{
			name:     "minimax model",
			provider: "openai-compatible-chat-test",
			model:    "minimax-m2",
			body:     map[string]any{"model": "minimax-m2", "reasoning_effort": "high"},
		},
		{
			name:     "qwen model",
			provider: "openai-compatible-chat-test",
			model:    "qwen3-32b",
			body:     map[string]any{"model": "qwen3-32b", "thinking": map[string]any{"type": "enabled", "budget_tokens": 8000}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := apply(t, "openai", tt.provider, tt.model, tt.body, nil)
			mustAbsent(t, out, "thinking", "enable_thinking", "thinking_budget", "thinkingConfig")
			if _, ok := out["reasoning_effort"]; !ok {
				t.Fatalf("reasoning_effort missing on compat node: %+v", out)
			}
		})
	}

	t.Run("vendor provider keeps its dialect", func(t *testing.T) {
		out := apply(t, "openai", "deepseek", "deepseek-v4-flash", map[string]any{
			"model":    "deepseek-v4-flash",
			"thinking": map[string]any{"type": "enabled", "budget_tokens": 8000},
		}, nil)
		if _, ok := out["thinking"]; !ok {
			t.Fatalf("deepseek provider lost its thinking dialect: %+v", out)
		}
	})
}
