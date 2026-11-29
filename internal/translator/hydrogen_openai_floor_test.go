package translator

import (
	"encoding/json"
	"testing"

	"9router/proxy/internal/providers"
)

// EnsureOpenAIHydrogenOutputFloor pins the `gemini` (API-key, OpenAI-compat)
// lane's output floor for Gemini 4 Hydrogen. Hydrogen thinks by default and a
// small client max_tokens is consumed before any output — live probes showed
// max_tokens 300 answering empty with finish_reason=length while 65535
// answered fully. The floor mirrors the native lane:
// thinking.GeminiLevelOutputFloor(level), capped by the model's maxOutput.
func TestEnsureOpenAIHydrogenOutputFloor(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantChange bool
		wantField  string  // which token field the floor lands in
		wantTokens float64 // expected value of wantField when wantChange
	}{
		{
			name:       "small max_tokens floored to 65535 (default high)",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"messages":[]}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "absent max_tokens set",
			body:       `{"model":"gemini-4-hydrogen","messages":[]}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "max_completion_tokens floored",
			body:       `{"model":"gemini-4-hydrogen","max_completion_tokens":500}`,
			wantChange: true,
			wantField:  "max_completion_tokens",
			wantTokens: 65535,
		},
		{
			name:       "low effort uses the low floor",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"reasoning_effort":"low"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 8192,
		},
		{
			name:       "medium effort uses the medium floor",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"reasoning_effort":"medium"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 16384,
		},
		{
			name:       "large max_tokens untouched",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":100000}`,
			wantChange: false,
		},
		{
			name:       "max_tokens already at the floor untouched",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":65535}`,
			wantChange: false,
		},
		{
			name:       "both fields present floored independently",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"max_completion_tokens":500}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "xhigh effort floors at high (same map, xhigh unkeyed)",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"reasoning_effort":"xhigh"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "minimal effort uses the minimal floor",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"reasoning_effort":"minimal"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 4096,
		},
		{
			name:       "unknown effort string falls back to the high floor",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":300,"reasoning_effort":"turbo"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "zero max_tokens floored",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":0}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "negative max_tokens floored",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":-1}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "string max_tokens replaced with the floor",
			body:       `{"model":"gemini-4-hydrogen","max_tokens":"300"}`,
			wantChange: true,
			wantField:  "max_tokens",
			wantTokens: 65535,
		},
		{
			name:       "other gemini model untouched",
			body:       `{"model":"gemini-3.8-flash","max_tokens":300}`,
			wantChange: false,
		},
		{
			name:       "invalid json untouched",
			body:       `{"model":"gemini-4-hydrogen",`,
			wantChange: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EnsureOpenAIHydrogenOutputFloor([]byte(tc.body))
			if !tc.wantChange {
				if got != nil {
					t.Fatalf("expected no change, got %s", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("expected floored body, got nil")
			}
			var m map[string]any
			if err := json.Unmarshal(got, &m); err != nil {
				t.Fatalf("floored body is not JSON: %v (%s)", err, got)
			}
			// json v2 decodes integer numbers as int, fractional as float64.
			var tokens float64
			switch v := m[tc.wantField].(type) {
			case float64:
				tokens = v
			case int:
				tokens = float64(v)
			case int64:
				tokens = float64(v)
			default:
				t.Fatalf("floored body carries no numeric %s: %s", tc.wantField, got)
			}
			if tokens != tc.wantTokens {
				t.Errorf("%s = %v, want %v (%s)", tc.wantField, tokens, tc.wantTokens, got)
			}
		})
	}
}

// The floor must never exceed the model's own maxOutput (65536 for hydrogen):
// a request above the cap would be rejected outright instead of slow.
func TestEnsureOpenAIHydrogenOutputFloorCappedByMaxOutput(t *testing.T) {
	_, maxOut := providers.GetModelTokenLimits("gemini-4-hydrogen")
	if maxOut == 0 || maxOut < 65535 {
		t.Fatalf("hydrogen maxOutput = %d, expected ≥ 65535 so the floor stays inside the cap", maxOut)
	}
}
