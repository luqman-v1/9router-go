package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

// geminiStreamEnvelope is the bare Google RPC error object a Gemini SDK client
// decodes as *genai.APIError: one `error` member, integer code, string status.
type geminiStreamEnvelope struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// parseGeminiStream splits a native Gemini SSE body into its frames and returns
// the payloads plus the envelopes among them. The lane must carry exactly one
// envelope and no sentinel.
func parseGeminiStream(t *testing.T, body string) (payloads []string, envelopes []geminiStreamEnvelope) {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data:") {
				t.Fatalf("frame line is not a data line: %q (body=%q)", line, body)
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				t.Fatalf("unexpected [DONE] sentinel in a Gemini stream: %q", body)
			}
			var env geminiStreamEnvelope
			if err := json.Unmarshal([]byte(payload), &env); err == nil && env.Error.Code != 0 {
				envelopes = append(envelopes, env)
				continue
			}
			payloads = append(payloads, payload)
		}
	}
	return payloads, envelopes
}

// TestHandleGeminiStream_PostCommitErrorIsAPIErrorEnvelope pins the production
// lane a gemini-native provider actually takes: handleGeminiStream relays the
// provider's committed 200 as OpenAI `data:` frames, and a provider-injected
// error event used to be swallowed by TranslateGeminiChunkToOpenAI (no
// candidates, no usage) so the turn ended with a bare `data: [DONE]`.
//
// Prior art: CLIProxyAPI 249ea68d71857bcdbca41f65d5d9bc4ed9db96ee.
func TestHandleGeminiStream_PostCommitErrorIsAPIErrorEnvelope(t *testing.T) {
	const upstreamBody = "data: {\"error\":{\"message\":\"upstream event stream carried an error: quota exhausted\",\"type\":\"server_error\",\"code\":\"upstream_error\"}}\n\n" +
		"data: [DONE]\n\n"

	rec := httptest.NewRecorder()
	start := time.Now()
	err := (&ChatHandler{}).handleGeminiStream(context.Background(), rec, strings.NewReader(upstreamBody), false, &streamMetrics{}, start)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: the upstream already committed the stream", rec.Code)
	}
	payloads, envelopes := parseGeminiStream(t, rec.Body.String())
	if len(payloads) != 0 {
		t.Fatalf("payload count = %d, want 0; body=%q", len(payloads), rec.Body.String())
	}
	if len(envelopes) != 1 {
		t.Fatalf("envelope count = %d, want 1; body=%q", len(envelopes), rec.Body.String())
	}
	got := envelopes[0]
	if got.Error.Code != http.StatusBadGateway || got.Error.Status != "UNAVAILABLE" {
		t.Fatalf("envelope = %+v, want code 502 status UNAVAILABLE", got)
	}
	if !strings.Contains(got.Error.Message, "quota exhausted") {
		t.Fatalf("message = %q, want the provider text", got.Error.Message)
	}
	// The turn failed, so the fallback layer must be able to see it.
	var failure *proxy.UpstreamError
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want an upstream failure the fallback layer locks on", err)
	}
}

// TestHandleGeminiStream_HealthyStreamUnchanged pins the other half: a healthy
// Gemini stream still ends with the OpenAI sentinel and no envelope.
func TestHandleGeminiStream_HealthyStreamUnchanged(t *testing.T) {
	const upstreamBody = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"pong\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":1,\"totalTokenCount\":4}}\n\n"

	rec := httptest.NewRecorder()
	err := (&ChatHandler{}).handleGeminiStream(context.Background(), rec, strings.NewReader(upstreamBody), false, &streamMetrics{}, time.Now())
	if err != nil {
		t.Fatalf("err = %v, want nil for a healthy stream", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, `"error"`) {
		t.Fatalf("healthy stream gained an error envelope: %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("healthy stream lost its sentinel: %q", body)
	}
	if !strings.Contains(body, "pong") {
		t.Fatalf("healthy stream lost its content: %q", body)
	}
}
