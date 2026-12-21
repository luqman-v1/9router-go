package translator

import (
	"encoding/json"
	"strings"
	"testing"
)

// Issue #2940: a SAFETY/other prompt block answers with
// promptFeedback.blockReason and zero candidates. GeminiResponse had no
// PromptFeedback field, so the non-stream lane errored ("no candidates") and
// the gateway turned that into a 502 with the block reason lost; the stream
// lane returned no frames at all, leaving the client's stream without a
// finish_reason. Both lanes must instead surface finish_reason content_filter.
func TestTranslateGeminiBlockedPrompt(t *testing.T) {
	t.Run("non-stream blocked prompt yields content_filter completion", func(t *testing.T) {
		body := []byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`)
		out, _, err := TranslateGeminiResponseToOpenAI(body)
		if err != nil {
			t.Fatalf("TranslateGeminiResponseToOpenAI(blocked) error = %v, want a completion", err)
		}
		var resp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			t.Fatalf("unmarshal completion: %v", err)
		}
		if len(resp.Choices) != 1 {
			t.Fatalf("choices = %d, want 1", len(resp.Choices))
		}
		if resp.Choices[0].FinishReason != "content_filter" {
			t.Fatalf("finish_reason = %q, want content_filter", resp.Choices[0].FinishReason)
		}
	})

	t.Run("non-stream no-candidates without block reason still errors", func(t *testing.T) {
		if _, _, err := TranslateGeminiResponseToOpenAI([]byte(`{"candidates":[]}`)); err == nil {
			t.Fatal("expected error for empty candidates without promptFeedback, got nil")
		}
	})

	t.Run("stream chunk with only promptFeedback emits one terminal frame", func(t *testing.T) {
		chunk := []byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`)
		out, err := TranslateGeminiChunkToOpenAI(chunk, &GeminiStreamState{})
		if err != nil {
			t.Fatalf("TranslateGeminiChunkToOpenAI(blocked) error = %v", err)
		}
		frames := 0
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			frames++
			var payload struct {
				Choices []struct {
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				t.Fatalf("unmarshal frame: %v", err)
			}
			if len(payload.Choices) != 1 || payload.Choices[0].FinishReason == nil ||
				*payload.Choices[0].FinishReason != "content_filter" {
				t.Fatalf("frame choices = %+v, want one finish_reason content_filter", payload.Choices)
			}
		}
		if frames != 1 {
			t.Fatalf("frames = %d, want exactly 1", frames)
		}
	})
}
