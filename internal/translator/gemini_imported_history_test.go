package translator

import (
	"encoding/json"
	"testing"
)

// TestGeminiImportedToolHistorySignature pins upstream decolua/9router@3d81a6f66:
// the first unsigned functionCall of a model turn whose next turn is that
// call's tool result is imported tool history — Gemini's documented marker
// skip_thought_signature_validator replaces the generic AG placeholder on
// gemini-3/4/helium models (and antigravity's gemini-pro-agent), while every
// other shape keeps the AG placeholder.
func TestGeminiImportedToolHistorySignature(t *testing.T) {
	body := func(model string, withResult bool) string {
		msgs := `{"model":"` + model + `","messages":[` +
			`{"role":"user","content":"weather?"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"x\"}"}}]}`
		if withResult {
			msgs += `,{"role":"tool","tool_call_id":"call_1","content":"{\"temperature\":32}"}`
		} else {
			msgs += `,{"role":"user","content":"never mind"}`
		}
		msgs += `]}`
		return msgs
	}
	find := func(t *testing.T, out []byte) string {
		t.Helper()
		var req GeminiRequest
		if err := json.Unmarshal(out, &req); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		for _, c := range req.Contents {
			if c.Role != "model" {
				continue
			}
			for _, p := range c.Parts {
				if p.FunctionCall != nil {
					return p.ThoughtSignature
				}
			}
		}
		t.Fatal("no functionCall part in the translated contents")
		return ""
	}

	cases := []struct {
		model      string
		withResult bool
		want       string
	}{
		{"gemini-3-pro", true, "skip_thought_signature_validator"},
		{"gemini-4-flash", true, "skip_thought_signature_validator"},
		{"gemini-helium-2", true, "skip_thought_signature_validator"},
		{"claude-sonnet-5", true, DefaultThinkingSignature},
		{"gemini-2.5-pro", true, DefaultThinkingSignature},
		{"gemini-3-pro", false, DefaultThinkingSignature},
	}
	for _, tc := range cases {
		out, err := TranslateOpenAIToGemini([]byte(body(tc.model, tc.withResult)))
		if err != nil {
			t.Fatalf("%s: TranslateOpenAIToGemini: %v", tc.model, err)
		}
		if got := find(t, out); got != tc.want {
			t.Errorf("%s (withResult=%v): thoughtSignature = %q, want %q", tc.model, tc.withResult, got, tc.want)
		}
	}
}

// TestAntigravityImportedToolHistorySignature pins the antigravity half of
// upstream 3d81a6f66: gemini-pro-agent maps to the imported-history marker.
func TestAntigravityImportedToolHistorySignature(t *testing.T) {
	req := &GeminiRequest{Contents: []GeminiContent{
		{Role: "user", Parts: []GeminiPart{{Text: "weather?"}}},
		{Role: "model", Parts: []GeminiPart{{FunctionCall: &GeminiFunctionCall{Name: "get_weather", Args: map[string]any{"location": "x"}}}}},
		{Role: "user", Parts: []GeminiPart{{FunctionResponse: &GeminiFunctionResp{Name: "get_weather", Response: &GeminiFuncResp{Result: map[string]string{"t": "32"}}}}}},
	}}
	if !fixAntigravityContents(req, "gemini-pro-agent") {
		t.Fatal("fixAntigravityContents reported no change")
	}
	got := req.Contents[1].Parts[0].ThoughtSignature
	if got != "skip_thought_signature_validator" {
		t.Errorf("gemini-pro-agent signature = %q, want %q", got, "skip_thought_signature_validator")
	}

	req2 := &GeminiRequest{Contents: []GeminiContent{
		{Role: "user", Parts: []GeminiPart{{Text: "weather?"}}},
		{Role: "model", Parts: []GeminiPart{{FunctionCall: &GeminiFunctionCall{Name: "get_weather", Args: map[string]any{"location": "x"}}}}},
		{Role: "user", Parts: []GeminiPart{{FunctionResponse: &GeminiFunctionResp{Name: "get_weather", Response: &GeminiFuncResp{Result: map[string]string{"t": "32"}}}}}},
	}}
	fixAntigravityContents(req2, "claude-sonnet-5")
	if got := req2.Contents[1].Parts[0].ThoughtSignature; got != DefaultThinkingSignature {
		t.Errorf("non-matching model signature = %q, want the AG placeholder", got)
	}
}
