package chat

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
)

// A streaming request whose single model's upstream fails with a 429 must be
// answered as an event stream — the combo dispatch paths frame terminal errors
// as `data: {error}` + `data: [DONE]`, and a strict SSE reader cannot split a
// bare JSON document into events (#2935). A non-streaming request keeps the
// bare JSON document.
func TestSingleModelTerminalErrorStreamingFramedAsSSE(t *testing.T) {
	tests := []struct {
		name          string
		stream        bool
		wantCT        string
		wantSSEFrames bool
	}{
		{
			name:          "streaming request gets SSE-framed error",
			stream:        true,
			wantCT:        constants.ContentTypeEventStream,
			wantSSEFrames: true,
		},
		{
			name:          "non-streaming request keeps bare JSON",
			stream:        false,
			wantCT:        constants.ContentTypeJSON,
			wantSSEFrames: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A fresh DB per subtest: the 429 records per-connection locks,
			// and a second request against a locked connection would answer
			// with a different error than the upstream one under test.
			database, cleanup := setupChatTestDB(t)
			defer cleanup()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
			}))
			defer upstream.Close()

			if _, err := database.Exec(`UPDATE providerConnections SET isActive = 0 WHERE provider = 'deepseek'`); err != nil {
				t.Fatalf("failed to deactivate connections: %v", err)
			}
			mockData, _ := json.Marshal(map[string]any{
				"apiKey":  "sk-key",
				"baseUrl": upstream.URL,
			})
			if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
				('conn-rl-single', 'deepseek', 'apikey', 'RL Single', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
				string(mockData)); err != nil {
				t.Fatalf("failed to insert connection: %v", err)
			}

			handler := NewChatHandler(db.NewRepo(database))

			reqBody := `{"model":"deepseek/deepseek-chat","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":` + map[bool]string{true: "true", false: "false"}[tt.stream] + `}`
			req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(reqBody))
			rec := httptest.NewRecorder()
			handler.HandleMessages(rec, req)

			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429 (body: %s)", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get(constants.HeaderContentType); ct != tt.wantCT {
				t.Fatalf("Content-Type = %q, want %q (body: %s)", ct, tt.wantCT, rec.Body.String())
			}

			got := rec.Body.String()
			if tt.wantSSEFrames {
				if !strings.Contains(got, "rate limited") {
					t.Fatalf("SSE body %q must carry the upstream error object", got)
				}
				if !strings.HasPrefix(got, "data: ") {
					t.Fatalf("SSE body %q must frame the error as a data event", got)
				}
				if !strings.Contains(got, "data: [DONE]") {
					t.Fatalf("SSE body %q must end with the [DONE] sentinel", got)
				}
			} else {
				var doc map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
					t.Fatalf("non-streaming body %q must stay a bare JSON document", got)
				}
			}
		})
	}
}
