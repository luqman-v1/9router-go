package executor

import (
	"context"
	json "encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGrokCollectUsageSplitsPromptFromCompletion: the usage block estimates
// the prompt from the request the client sent and the completion from the
// answer text (issue #2819). Deriving both sides from the answer billed a
// 10k-token prompt with a one-line answer as ~2 prompt tokens.
func TestGrokCollectUsageSplitsPromptFromCompletion(t *testing.T) {
	prompt := strings.Repeat("x", 4000)
	answer := "0123456789abcdefghij"
	body := `{"model":"grok-3","messages":[{"role":"user","content":"` + prompt + `"}]}`
	upstream := strings.NewReader("{\"result\":{\"response\":{\"token\":\"" + answer + "\"}}}\n")

	req := &Request{Ctx: context.Background(), Body: []byte(body)}
	w := httptest.NewRecorder()
	if err := grokCollectToClient(w, req, upstream, "grok-3", false, "chatcmpl-test", grokToolRegistry{}); err != nil {
		t.Fatalf("grokCollectToClient: %v", err)
	}

	var completion struct {
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &completion); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	wantCompletion := (len(answer) + 3) / 4
	if completion.Usage.CompletionTokens != wantCompletion {
		t.Errorf("completion_tokens = %d, want %d", completion.Usage.CompletionTokens, wantCompletion)
	}
	wantPrompt := (len(body) + 3) / 4
	if completion.Usage.PromptTokens < wantPrompt*3/4 || completion.Usage.PromptTokens > wantPrompt*5/4 {
		t.Errorf("prompt_tokens = %d, want ~%d (estimated from the request)", completion.Usage.PromptTokens, wantPrompt)
	}
	if completion.Usage.PromptTokens <= completion.Usage.CompletionTokens {
		t.Errorf("prompt_tokens (%d) must exceed completion_tokens (%d)", completion.Usage.PromptTokens, completion.Usage.CompletionTokens)
	}
	if completion.Usage.TotalTokens != completion.Usage.PromptTokens+completion.Usage.CompletionTokens {
		t.Errorf("total_tokens = %d, want prompt_tokens + completion_tokens", completion.Usage.TotalTokens)
	}
}
