package chat

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// A requested model name is copied into outbound HTTP header values (the
// gemini-cli User-Agent, freebuff's x-freebuff-model, autoclaw's
// X-Request-Model), so a name carrying a control character must be refused
// at request validation with a 400 before any upstream dispatch. Prior art:
// agent-router 102b6e11c2 (httpguts.ValidHeaderFieldValue).
func TestHandleRequest_InvalidModelHeaderValue(t *testing.T) {
	tests := []struct {
		name string
		// model is the raw JSON string literal for the model field.
		model string
		// wantValidationMessage is set when the request must be refused by
		// the model-name validation itself; the JSON layer refuses the other
		// control characters first, which is still a 400 before dispatch.
		wantValidationMessage bool
	}{
		{"carriage return", `"bn/claude-sonnet-4.5\r"`, true},
		{"line feed", `"bn/claude-sonnet-4.5\n"`, true},
		{"NUL", `"bn/claude-sonnet-4.5\x00"`, false},
		{"vertical tab", `"bn/claude-sonnet-4.5\x0b"`, false},
		{"unit separator", `"bn/claude-sonnet-4.5\x1f"`, false},
		{"DEL", `"bn/claude-sonnet-4.5\x7f"`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("upstream must not be reached for model %s", tt.model)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
			}))
			defer upstream.Close()

			body := fmt.Sprintf(`{"model":%s,"messages":[{"role":"user","content":"hi"}]}`, tt.model)

			for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
				database, cleanup := setupChatTestDB(t)
				seedConnDB(t, database, "bn", "conn-invalid-model", "sk-bn", upstream.URL)
				handler := NewChatHandler(db.NewRepo(database))

				req := httptest.NewRequest("POST", path, bytes.NewReader([]byte(body)))
				rec := httptest.NewRecorder()
				switch path {
				case "/v1/chat/completions":
					handler.HandleChatCompletions(rec, req)
				case "/v1/messages":
					handler.HandleMessages(rec, req)
				case "/v1/responses":
					handler.HandleResponses(rec, req)
				}
				cleanup()

				if rec.Code != http.StatusBadRequest {
					t.Fatalf("%s: expected HTTP 400, got %d: %s", path, rec.Code, rec.Body.String())
				}
				if tt.wantValidationMessage && !strings.Contains(rec.Body.String(), "invalid characters") {
					t.Errorf("%s: error should name the invalid characters, got: %s", path, rec.Body.String())
				}
			}
		})
	}
}

// Valid model ids must keep routing: the "(level)" suffix, ":free", "@cf/..."
// and provider-prefixed ids all stay valid header values.
func TestHandleRequest_ValidModelStillRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":4}}`))
	}))
	defer upstream.Close()

	models := []string{
		"bn/claude-sonnet-4.5(high)",
		"bn/claude-sonnet-4.5:free",
		"bn/@cf/meta/llama-3",
	}
	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			seedConnDB(t, database, "bn", "conn-valid-model", "sk-bn", upstream.URL)
			handler := NewChatHandler(db.NewRepo(database))

			body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, model)
			req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(body)))
			rec := httptest.NewRecorder()
			handler.HandleChatCompletions(rec, req)

			if rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "invalid characters") {
				t.Fatalf("valid model %q was rejected as malformed: %s", model, rec.Body.String())
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("valid model %q should route, got %d: %s", model, rec.Code, rec.Body.String())
			}
		})
	}
}
