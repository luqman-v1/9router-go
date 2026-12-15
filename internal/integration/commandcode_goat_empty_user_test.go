//go:build integration

package integration

import (
	json "encoding/json/v2"
	"net/http"
	"testing"
)

// TestCommandcodeGoatDropsEmptyUserTurn verifies the full /v1/messages ->
// commandcode-goat/chat/completions path: a Claude user message whose only
// content is an empty text block (or empty block slice) must be dropped rather
// than arriving upstream as {"role":"user"} or {"role":"user","content":""},
// both of which Command Code's Provider API rejects with HTTP 400.
func TestCommandcodeGoatDropsEmptyUserTurn(t *testing.T) {
	env := newEnv(t)

	var up *Upstream
	up = env.NewUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := up.Last(t).Body

		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		for _, m := range req.Messages {
			role, _ := m["role"].(string)
			content, hasContent := m["content"]
			if role == "user" && (!hasContent || content == nil || content == "") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"{\"error\":{\"message\":\"user message must have content\",\"type\":\"invalid_request_error\",\"code\":\"invalid_request_error\"}}","type":"invalid_request_error"}}`))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"deepseek/deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))

	env.AddConnection(t, "conn-cmc-goat", "commandcode-goat", "CommandCode Goat", up, "test-key")

	res := env.Post(t, "/v1/messages", map[string]any{
		"model":      "cmc-goat/deepseek/deepseek-v4.1-flash",
		"max_tokens": 16,
		"stream":     false,
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": ""}}},
			map[string]any{"role": "assistant", "content": "noted"},
			map[string]any{"role": "user", "content": "actual prompt"},
		},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/messages = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if up.Count() != 1 {
		t.Fatalf("upstream calls = %d, want 1", up.Count())
	}
}

// TestCommandcodeGoatResponsesBridgeParity verifies that a /v1/responses
// request for a commandcode-goat model supporting /responses (such as
// deepseek/deepseek-v4.1-flash) reaches /responses directly and returns a
// valid Responses payload to the client.
func TestCommandcodeGoatResponsesBridgeParity(t *testing.T) {
	env := newEnv(t)

	var gotPath string
	var up *Upstream
	up = env.NewUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_cmc_1","object":"response","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"pong"}]}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`))
	}))

	env.AddConnection(t, "conn-cmc-goat-resp", "commandcode-goat", "CommandCode Goat", up, "test-key")

	res := env.Post(t, "/v1/responses", map[string]any{
		"model":  "cmc-goat/deepseek/deepseek-v4.1-flash",
		"input":  "ping",
		"stream": false,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/responses = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if gotPath != "/responses" {
		t.Errorf("upstream path = %q, want /responses", gotPath)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("unmarshal client response: %v (body: %s)", err, truncate(res.Body))
	}
	if out["object"] != "response" {
		t.Errorf("response object = %v, want response", out["object"])
	}
}
