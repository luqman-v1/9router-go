package translator

import (
	json "encoding/json/v2"
	"testing"
)

// Issue #2918: upstreams like Mistral (non-stream) answer Chat Completions with
// array-shaped content parts. OpenAIRespMsg.Content was a plain string, so
// encoding/json/v2 failed the whole Unmarshal and the request 502'd instead of
// translating. The streaming lane already tolerates array content
// (OpenAIDelta.Content is any, decoded through extractContentParts); the
// non-stream lane must too, via extractContentString.
func TestTranslateOpenAIToClaudeArrayContent(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantText string // "" means the body must carry no text block
		wantErr  bool
	}{
		{
			name:     "array content parts become one text block",
			body:     `{"id":"chatcmpl-arr","model":"mistral-large","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"text","text":"hi"}]},"finish_reason":"stop"}]}`,
			wantText: "hi",
		},
		{
			name:     "string content unchanged",
			body:     `{"id":"chatcmpl-str","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`,
			wantText: "hello",
		},
		{
			name:     "reasoning-only body unchanged",
			body:     `{"id":"chatcmpl-r","model":"deepseek","choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"thinking"},"finish_reason":"stop"}]}`,
			wantText: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _, err := TranslateOpenAIToClaude([]byte(tt.body), PricingSeed{})
			if (err != nil) != tt.wantErr {
				t.Fatalf("TranslateOpenAIToClaude() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			var resp struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				StopReason string `json:"stop_reason"`
			}
			if err := json.Unmarshal(out, &resp); err != nil {
				t.Fatalf("unmarshal Claude body: %v", err)
			}
			var gotText string
			for _, b := range resp.Content {
				if b.Type == "text" {
					gotText = b.Text
				}
			}
			if gotText != tt.wantText {
				t.Fatalf("text = %q, want %q (blocks: %+v)", gotText, tt.wantText, resp.Content)
			}
		})
	}
}
