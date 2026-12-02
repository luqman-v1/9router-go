package chat

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// geminiAPIError is the bare Google RPC envelope a Gemini SDK client decodes as
// *genai.APIError: one `error` member with an integer code and a status.
type geminiAPIError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// TestGeminiGenerateContent_PostCommitErrorIsOneEnvelope drives the real /v1beta
// client boundary: HandleGeminiGenerateContent relays the Chat pipeline, the
// pipeline commits 200 and streams content, then the provider kills the turn
// with an in-band error event. The client must see exactly one correctly framed
// Google RPC envelope and no [DONE].
//
// Prior art: CLIProxyAPI 249ea68d71857bcdbca41f65d5d9bc4ed9db96ee.
func TestGeminiGenerateContent_PostCommitErrorIsOneEnvelope(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"some-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"upstream event stream carried an error: quota exhausted\",\"type\":\"server_error\",\"code\":\"upstream_error\"}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	if _, err := database.Exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES
		('openai-compatible-chat-gemini-pc', 'openai-compatible', 'Gemini PC Node',
			'{"prefix":"gpc","apiType":"openai-compatible","baseUrl":"` + upstream.URL + `/v1/chat/completions"}',
			'2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	nodeData, _ := json.Marshal(map[string]any{"apiKey": "sk-node-key"})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-gemini-pc', 'openai-compatible-chat-gemini-pc', 'apikey', 'Gemini PC Node', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(nodeData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.HandleGeminiGenerateContent(w, r)
	}))
	defer gateway.Close()

	req, err := http.NewRequest("POST", gateway.URL+"/v1beta/models/gpc/some-model:streamGenerateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST gateway: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: the upstream already committed the stream", resp.StatusCode)
	}

	var body strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		body.WriteString(scanner.Text())
		body.WriteString("\n")
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read stream: %v", err)
	}

	raw := body.String()
	if strings.Contains(raw, "[DONE]") {
		t.Fatalf("unexpected [DONE] sentinel in a Gemini stream: %q", raw)
	}
	if strings.Contains(raw, "event: error") {
		t.Fatalf("unexpected OpenAI event: error frame: %q", raw)
	}
	if !strings.Contains(raw, "partial") {
		t.Fatalf("stream lost the content that preceded the error: %q", raw)
	}

	envelopes := 0
	var got geminiAPIError
	for _, frame := range strings.Split(raw, "\n\n") {
		frame = strings.TrimSpace(frame)
		if frame == "" {
			continue
		}
		// The SDK's iterateResponseStream reads a `data:` frame as a payload
		// and anything else as one APIError object, so the envelope must be
		// bare — a `data:` prefix would make it a payload.
		if strings.HasPrefix(frame, "data:") {
			continue
		}
		var wrapper geminiAPIError
		if err := json.Unmarshal([]byte(frame), &wrapper); err != nil || wrapper.Error.Code == 0 {
			t.Fatalf("iterateResponseStream: invalid stream chunk: %q (err=%v)", frame, err)
		}
		envelopes++
		got = wrapper
	}
	if envelopes != 1 {
		t.Fatalf("envelope count = %d, want exactly 1; body=%q", envelopes, raw)
	}
	if got.Error.Code != http.StatusBadGateway || got.Error.Status != "UNAVAILABLE" {
		t.Fatalf("envelope = %+v, want code 502 status UNAVAILABLE", got)
	}
	if !strings.Contains(got.Error.Message, "quota exhausted") {
		t.Fatalf("message = %q, want the provider text", got.Error.Message)
	}
}
