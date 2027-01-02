package chat

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

func seedCompatibleAMDNode(t *testing.T, baseURL, settingsJSON string) *db.Repo {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)

	nodeData, err := json.Marshal(map[string]any{
		"prefix":  "amd",
		"apiType": "chat",
		"baseUrl": baseURL,
	})
	if err != nil {
		t.Fatalf("marshal node data: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES ('openai-compatible-chat-amd', 'openai-compatible', 'AMD', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(nodeData),
	); err != nil {
		t.Fatalf("seed providerNodes: %v", err)
	}

	connData, err := json.Marshal(map[string]any{
		"apiKey":                 "sk-amd-test",
		"allowPrivateNetworking": true,
	})
	if err != nil {
		t.Fatalf("marshal conn data: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-amd', 'openai-compatible-chat-amd', 'apikey', 'AMD Key', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(connData),
	); err != nil {
		t.Fatalf("seed providerConnections: %v", err)
	}

	if settingsJSON != "" {
		if _, err := database.Exec(
			`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
			settingsJSON,
		); err != nil {
			t.Fatalf("seed settings: %v", err)
		}
	}

	return db.NewRepo(database)
}

func TestCompatibleNodeProviderThinking(t *testing.T) {
	tests := []struct {
		name            string
		settingsJSON    string
		requestBody     map[string]any
		wantHasThinking bool
		wantHasEffort   bool
		wantEffort      string
	}{
		{
			name:         "custom non-reasoning model with providerThinking off omits thinking and reasoning_effort",
			settingsJSON: `{"providerThinking":{"openai-compatible-chat-amd":{"mode":"off"}}}`,
			requestBody: map[string]any{
				"model":    "amd/my-custom-model",
				"stream":   false,
				"messages": []map[string]any{{"role": "user", "content": "hi"}},
			},
			wantHasThinking: false,
			wantHasEffort:   false,
		},
		{
			name:         "openai-dialect reasoning model with providerThinking off maps to reasoning_effort none",
			settingsJSON: `{"providerThinking":{"openai-compatible-chat-amd":{"mode":"off"}}}`,
			requestBody: map[string]any{
				"model":    "amd/gpt-5",
				"stream":   false,
				"messages": []map[string]any{{"role": "user", "content": "hi"}},
			},
			wantHasThinking: false,
			wantHasEffort:   true,
			wantEffort:      "none",
		},
		{
			name:         "deepseek-named model on custom node drops vendor thinking dialect",
			settingsJSON: `{}`,
			requestBody: map[string]any{
				"model":    "amd/deepseek-v4-flash",
				"stream":   false,
				"thinking": map[string]any{"type": "enabled", "budget_tokens": 8000},
				"messages": []map[string]any{{"role": "user", "content": "hi"}},
			},
			wantHasThinking: false,
			wantHasEffort:   true,
			wantEffort:      "high",
		},
		{
			name:         "client thinking budget on openai-dialect model translates to reasoning_effort and strips thinking",
			settingsJSON: `{}`,
			requestBody: map[string]any{
				"model":    "amd/gpt-5",
				"stream":   false,
				"thinking": map[string]any{"type": "enabled", "budget_tokens": 8000},
				"messages": []map[string]any{{"role": "user", "content": "hi"}},
			},
			wantHasThinking: false,
			wantHasEffort:   true,
			wantEffort:      "medium",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var capturedPath string
			var capturedBody []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				capturedBody, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
			}))
			defer upstream.Close()

			repo := seedCompatibleAMDNode(t, upstream.URL+"/radeon/api/v1", tc.settingsJSON)

			handler := NewChatHandler(repo)
			rawReq, err := json.Marshal(tc.requestBody)
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawReq))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.HandleChatCompletions(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST /v1/chat/completions = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if !strings.HasSuffix(capturedPath, "/radeon/api/v1/chat/completions") {
				t.Fatalf("upstream path = %q, want suffix /radeon/api/v1/chat/completions", capturedPath)
			}

			var wire map[string]any
			if err := json.Unmarshal(capturedBody, &wire); err != nil {
				t.Fatalf("unmarshal captured wire body %s: %v", capturedBody, err)
			}
			if _, hasThinking := wire["thinking"]; hasThinking != tc.wantHasThinking {
				t.Errorf("wire has thinking = %v, want %v; wire=%s", hasThinking, tc.wantHasThinking, capturedBody)
			}
			effort, hasEffort := wire["reasoning_effort"]
			if hasEffort != tc.wantHasEffort {
				t.Fatalf("wire has reasoning_effort = %v (%v), want %v; wire=%s", hasEffort, effort, tc.wantHasEffort, capturedBody)
			}
			if tc.wantHasEffort && effort != tc.wantEffort {
				t.Errorf("wire reasoning_effort = %v, want %q; wire=%s", effort, tc.wantEffort, capturedBody)
			}
		})
	}
}

// A replaying client (Hermes and friends) echoes a reasoning field on the
// assistant turn of its history. AMD's chat-completions endpoint answers 400 to
// that echo and names the rejected parameter, so a multi-turn conversation to an
// AMD node used to hard-fail while a first turn worked — the strip must cover
// history, not just the top-level fields (#2116). The Claude wire goes through
// the same lane and must keep its own behaviour: it already drops the block
// during conversion, so it is asserted here as the guard on the other dialect.
func TestCompatibleNodeThinkingHistoryEcho(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint string
		body     map[string]any
	}{
		{
			name:     "openai wire echoing reasoning_content on the assistant turn",
			endpoint: "/v1/chat/completions",
			body: map[string]any{
				"model":  "amd/my-custom-model",
				"stream": false,
				"messages": []map[string]any{
					{"role": "user", "content": "hi"},
					{"role": "assistant", "content": "hello", "reasoning_content": "let me consider"},
					{"role": "user", "content": "again"},
				},
			},
		},
		{
			name:     "claude wire with a thinking block on the assistant turn",
			endpoint: "/v1/messages",
			body: map[string]any{
				"model":      "amd/my-custom-model",
				"max_tokens": 100,
				"thinking":   map[string]any{"type": "enabled", "budget_tokens": 8000},
				"messages": []map[string]any{
					{"role": "user", "content": []map[string]any{{"type": "text", "text": "hi"}}},
					{"role": "assistant", "content": []map[string]any{
						{"type": "thinking", "thinking": "let me consider", "signature": "sig"},
						{"type": "text", "text": "hello"},
					}},
					{"role": "user", "content": []map[string]any{{"type": "text", "text": "again"}}},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var capturedBody []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedBody, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
			}))
			defer upstream.Close()

			repo := seedCompatibleAMDNode(t, upstream.URL+"/radeon/api/v1", `{}`)

			handler := NewChatHandler(repo)
			rawReq, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, tc.endpoint, bytes.NewReader(rawReq))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.HandleChatCompletions(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s = %d, want 200: %s", tc.endpoint, rec.Code, rec.Body.String())
			}

			var wire map[string]any
			if err := json.Unmarshal(capturedBody, &wire); err != nil {
				t.Fatalf("unmarshal captured wire body %s: %v", capturedBody, err)
			}
			messages, _ := wire["messages"].([]any)
			for _, raw := range messages {
				msg, _ := raw.(map[string]any)
				for _, key := range []string{"reasoning_content", "reasoning", "reasoning_details"} {
					if _, has := msg[key]; has {
						t.Errorf("assistant message echoes %s; AMD answers 400 to the echo: %s", key, capturedBody)
					}
				}
			}
		})
	}
}
