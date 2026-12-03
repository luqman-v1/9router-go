//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"testing"
)

// openaiCompatOK answers the OpenAI chat-completion shape the `gemini`
// (API-key, /v1beta/openai/chat/completions) lane returns.
func openaiCompatOK(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e2e","object":"chat.completion","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}
}

// TestGeminiAPIHydrogenMaxTokensFloored pins #1612 end to end. Hydrogen thinks
// by default and a small client max_tokens is consumed before any output: the
// OpenAI-compat endpoint answered empty with finish_reason=length (live: 300 →
// 3 completion tokens, 65535 → full). The gateway must floor max_tokens to the
// native lane's output floor before forwarding.
func TestGeminiAPIHydrogenMaxTokensFloored(t *testing.T) {
	env := newEnv(t)
	up := env.NewUpstream(t, openaiCompatOK(t))
	env.AddConnection(t, "conn-gem", "gemini", "Gemini E2E", up, "sk-e2e")

	res := env.Post(t, "/v1/chat/completions", map[string]any{
		"model":      "gemini/gemini-4-hydrogen",
		"max_tokens": 300,
		"messages":   []any{map[string]any{"role": "user", "content": "Count from 1 to 60."}},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := lastRequestBody(t, up)
	var req struct {
		MaxTokens any    `json:"max_tokens"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal([]byte(sent), &req); err != nil {
		t.Fatalf("decode forwarded body %s: %v", truncate([]byte(sent)), err)
	}
	if req.Model != "gemini-4-hydrogen" {
		t.Errorf("upstream model = %q, want the bare wire id", req.Model)
	}
	if req.MaxTokens != 65535.0 {
		t.Errorf("upstream received max_tokens=%v, want 65535 (hydrogen floor):\n%s",
			req.MaxTokens, truncate([]byte(sent)))
	}
}

// Control: the floor is hydrogen-scoped, so every other gemini model keeps the
// client's max_tokens verbatim.
func TestGeminiAPINonHydrogenKeepsClientMaxTokens(t *testing.T) {
	env := newEnv(t)
	up := env.NewUpstream(t, openaiCompatOK(t))
	env.AddConnection(t, "conn-gem", "gemini", "Gemini E2E", up, "sk-e2e")

	res := env.Post(t, "/v1/chat/completions", map[string]any{
		"model":      "gemini/gemini-3.8-flash",
		"max_tokens": 300,
		"messages":   []any{map[string]any{"role": "user", "content": "Count from 1 to 60."}},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := lastRequestBody(t, up)
	var req struct {
		MaxTokens any `json:"max_tokens"`
	}
	if err := json.Unmarshal([]byte(sent), &req); err != nil {
		t.Fatalf("decode forwarded body %s: %v", truncate([]byte(sent)), err)
	}
	if req.MaxTokens != 300.0 {
		t.Errorf("upstream received max_tokens=%v, want the client's 300:\n%s",
			req.MaxTokens, truncate([]byte(sent)))
	}
}

// A /v1/messages (Claude-format) client hits the same endpoint after
// claudeBodyForNonClaudeUpstream converts the body, so the floor has to fire
// on the wire format, not the client endpoint.
func TestGeminiAPIHydrogenFloorOnClaudeNativeClient(t *testing.T) {
	env := newEnv(t)
	up := env.NewUpstream(t, openaiCompatOK(t))
	env.AddConnection(t, "conn-gem", "gemini", "Gemini E2E", up, "sk-e2e")

	res := env.Post(t, "/v1/messages", map[string]any{
		"model":      "gemini/gemini-4-hydrogen",
		"max_tokens": 300,
		"messages":   []any{map[string]any{"role": "user", "content": "Count from 1 to 60."}},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/messages = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := lastRequestBody(t, up)
	var req struct {
		MaxTokens any    `json:"max_tokens"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal([]byte(sent), &req); err != nil {
		t.Fatalf("decode forwarded body %s: %v", truncate([]byte(sent)), err)
	}
	if req.Model != "gemini-4-hydrogen" {
		t.Errorf("upstream model = %q, want the bare wire id", req.Model)
	}
	if req.MaxTokens != 65535.0 {
		t.Errorf("upstream received max_tokens=%v, want 65535 (hydrogen floor):\n%s",
			req.MaxTokens, truncate([]byte(sent)))
	}
}
