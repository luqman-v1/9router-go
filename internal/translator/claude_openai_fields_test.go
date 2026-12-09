package translator

import (
	json "encoding/json/v2"
	"testing"
)

// Claude clients send max_tokens, top_p and stop_sequences as optional
// controls. A string-encoded number, a zero or negative budget, or an empty
// stop list must be dropped from the OpenAI body instead of failing the whole
// translation or forwarding a value the upstream rejects (CLIProxyAPI
// 36c837c6 #8214 prior art — not decolua parity).
func TestTranslateClaudeToOpenAI_OptionalFieldValidation(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		model       string
		wantMax     *int
		wantMaxComp *int
		wantTopP    *float64
		wantStop    []string
	}{
		{
			name:    "string encoded max_tokens is omitted",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":"4096","messages":[{"role":"user","content":"hi"}]}`,
			wantMax: nil,
		},
		{
			name:    "zero max_tokens is omitted",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":0,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax: nil,
		},
		{
			name:    "negative max_tokens is omitted",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":-1,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax: nil,
		},
		{
			name:    "null max_tokens is omitted",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax: nil,
		},
		{
			name:    "boolean max_tokens is omitted",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax: nil,
		},
		{
			name:    "positive max_tokens is forwarded",
			body:    `{"model":"claude-3-5-sonnet","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax: new(1024),
		},
		{
			name:        "positive max_tokens uses max_completion_tokens for gpt-5",
			body:        `{"model":"gpt-5.4","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			wantMaxComp: new(1024),
		},
		{
			name:     "string encoded top_p is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"top_p":"0.9","messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantTopP: nil,
		},
		{
			name:     "numeric top_p is forwarded",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"top_p":0.85,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantTopP: new(0.85),
		},
		{
			name:     "non finite top_p is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"top_p":1e400,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantTopP: nil,
		},
		{
			name:     "null top_p is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"top_p":null,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantTopP: nil,
		},
		{
			name:     "empty stop_sequences string is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":"","messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: nil,
		},
		{
			name:     "single stop_sequences string is forwarded",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":"END","messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: []string{"END"},
		},
		{
			name:     "stop_sequences array drops empty members",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":["a","","b"],"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: []string{"a", "b"},
		},
		{
			name:     "stop_sequences array of empty strings is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":["",""],"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: nil,
		},
		{
			name:     "null stop_sequences is omitted",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":null,"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: nil,
		},
		{
			name:     "non string stop_sequences members are dropped",
			body:     `{"model":"claude-3-5-sonnet","max_tokens":16,"stop_sequences":[null,"END",123,""],"messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  new(16),
			wantStop: []string{"END"},
		},
		{
			name:     "absent optional fields stay absent",
			body:     `{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`,
			wantMax:  nil,
			wantStop: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := TranslateClaudeToOpenAI([]byte(tt.body), "", "")
			if err != nil {
				t.Fatalf("TranslateClaudeToOpenAI: %v", err)
			}
			var got OpenAIRequest
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("unmarshal translated body: %v (body=%s)", err, out)
			}
			assertIntPtr(t, "max_tokens", got.MaxTokens, tt.wantMax)
			assertIntPtr(t, "max_completion_tokens", got.MaxCompletionTokens, tt.wantMaxComp)
			assertFloatPtr(t, "top_p", got.TopP, tt.wantTopP)
			assertStop(t, got.Stop, tt.wantStop, out)
		})
	}
}

func assertIntPtr(t *testing.T, field string, got, want *int) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s = %d, want omitted (body carries %v)", field, *got, got)
	case want != nil && got == nil:
		t.Errorf("%s omitted, want %d", field, *want)
	case want != nil && got != nil && *got != *want:
		t.Errorf("%s = %d, want %d", field, *got, *want)
	}
}

func assertFloatPtr(t *testing.T, field string, got, want *float64) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s = %v, want omitted", field, *got)
	case want != nil && got == nil:
		t.Errorf("%s omitted, want %v", field, *want)
	case want != nil && got != nil && *got != *want:
		t.Errorf("%s = %v, want %v", field, *got, *want)
	}
}

func assertStop(t *testing.T, got any, want []string, body []byte) {
	t.Helper()
	if len(want) == 0 {
		if got != nil {
			t.Errorf("stop = %v, want omitted (body=%s)", got, body)
		}
		return
	}
	// The body is decoded back through OpenAIRequest.Stop (any), so a JSON
	// array arrives as []any rather than the []string the converter built.
	seqs, ok := got.([]any)
	if !ok {
		t.Fatalf("stop = %T, want a JSON array (body=%s)", got, body)
	}
	if len(seqs) != len(want) {
		t.Fatalf("stop = %v, want %v (body=%s)", seqs, want, body)
	}
	for i := range want {
		got, ok := seqs[i].(string)
		if !ok || got != want[i] {
			t.Errorf("stop[%d] = %v, want %q (body=%s)", i, seqs[i], want[i], body)
		}
	}
}
