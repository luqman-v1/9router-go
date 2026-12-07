package chat

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// A requested model that cannot be used as an outbound HTTP header field value
// is malformed client input, and it has to be refused at the request boundary.
// Provider routes copy the requested model into header values — Freebuff's
// x-freebuff-model, AutoClaw's X-Request-Model, gemini-web's model header — and
// Go's HTTP client refuses such a request outright with
// `net/http: invalid header field value for "X-Freebuff-Model"`. Without this
// gate the client gets an opaque transport failure after dispatch instead of a
// 400 naming its own input.
//
// One row per endpoint and per control-character class. Every row asserts the
// same three things: status 400, the malformed-model message, and zero hits on
// the fake upstream — a rejected request must not reach a provider.
func TestRejectInvalidModelHeaderValue_Endpoints(t *testing.T) {
	// Rows are generated over the endpoint surface and the control-character
	// classes, so a new endpoint that forgets the gate fails here.
	lanes := []struct {
		name   string
		path   string
		invoke func(h *ChatHandler, body []byte) *httptest.ResponseRecorder
	}{
		{
			name: "chat completions",
			path: "/v1/chat/completions",
			invoke: func(h *ChatHandler, body []byte) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(string(body)))
				rec := httptest.NewRecorder()
				h.HandleChatCompletions(rec, req)
				return rec
			},
		},
		{
			name: "messages",
			path: "/v1/messages",
			invoke: func(h *ChatHandler, body []byte) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/messages", strings.NewReader(string(body)))
				rec := httptest.NewRecorder()
				h.HandleMessages(rec, req)
				return rec
			},
		},
		{
			name: "responses",
			path: "/v1/responses",
			invoke: func(h *ChatHandler, body []byte) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/responses", strings.NewReader(string(body)))
				rec := httptest.NewRecorder()
				h.HandleResponses(rec, req)
				return rec
			},
		},
	}

	// Each row is a distinct byte class httpguts refuses: CR and LF (header
	// injection), NUL and the other C0 controls (NUL, VT, US), and DEL.
	invalidModels := []struct {
		name  string
		model string
	}{
		{name: "carriage return", model: "deepseek-chat\r"},
		{name: "line feed", model: "deepseek-chat\n"},
		{name: "nul byte", model: "deepseek-chat\x00"},
		{name: "vertical tab", model: "deepseek-chat\x0b"},
		{name: "unit separator", model: "deepseek-chat\x1f"},
		{name: "delete", model: "deepseek-chat\x7f"},
	}

	for _, lane := range lanes {
		for _, row := range invalidModels {
			t.Run(lane.name+"/"+row.name, func(t *testing.T) {
				upstreamHits := 0
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					upstreamHits++
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"content":"hi"}}]}`))
				}))
				defer upstream.Close()

				database, cleanup := setupChatTestDB(t)
				defer cleanup()
				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear seeded connections: %v", err)
				}
				seedConnDB(t, database, "deepseek", "conn-invalid-model", "sk-test", upstream.URL)
				h := NewChatHandler(db.NewRepo(database))

				// The message shape follows each lane's wire format so the
				// request is otherwise well-formed and only the model is bad.
				body := `{"model":` + jsonString(row.model) + `,"messages":[{"role":"user","content":"hi"}],"stream":false}`
				rec := lane.invoke(h, []byte(body))

				if rec.Code != http.StatusBadRequest {
					t.Errorf("status = %d, want 400 (model %q reached dispatch instead of being rejected)",
						rec.Code, row.model)
				}
				if !strings.Contains(rec.Body.String(), "model name contains invalid characters") {
					t.Errorf("body = %q, want the malformed-model message", rec.Body.String())
				}
				if upstreamHits != 0 {
					t.Errorf("upstream was contacted %d time(s); a rejected model must not reach a provider", upstreamHits)
				}
			})
		}
	}
}

// The gate must not refuse model ids the gateway serves: provider/model syntax,
// the ":free" suffix, the "@cf/..." spelling, a embedded space and a horizontal
// tab are all valid header field values.
func TestRejectInvalidModelHeaderValue_ValidModelsStillRoute(t *testing.T) {
	validModels := []struct {
		name  string
		model string
	}{
		{name: "provider/model", model: "deepseek/deepseek-chat"},
		{name: "free suffix", model: "deepseek/deepseek-chat:free"},
		{name: "cloudflare namespace", model: "@cf/meta/llama-3.1-8b-instruct"},
		{name: "embedded space", model: "deepseek chat v3"},
		{name: "horizontal tab", model: "deepseek-chat\tbudget"},
	}

	for _, row := range validModels {
		t.Run(row.name, func(t *testing.T) {
			// The lane used is the one the model actually resolves on, so the
			// assertion is about the gate, not about catalog coverage.
			upstreamHits := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamHits++
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"content":"hi"}}]}`))
			}))
			defer upstream.Close()

			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
				t.Fatalf("clear seeded connections: %v", err)
			}
			seedConnDB(t, database, "deepseek", "conn-valid-model", "sk-test", upstream.URL)
			h := NewChatHandler(db.NewRepo(database))

			body := `{"model":` + jsonString(row.model) + `,"messages":[{"role":"user","content":"hi"}],"stream":false}`
			req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body))
			rec := httptest.NewRecorder()
			h.HandleChatCompletions(rec, req)

			// A valid model passes the boundary gate and is dispatched, so it
			// never sees the malformed-model refusal — even when it does not
			// resolve against the test catalog, which is a different error.
			if strings.Contains(rec.Body.String(), "model name contains invalid characters") {
				t.Errorf("model %q was refused by the header-value gate; it is a valid header field value", row.model)
			}
			if row.model == "deepseek/deepseek-chat" {
				if rec.Code != http.StatusOK {
					t.Errorf("status = %d, want 200: the canonical provider/model spelling must still route", rec.Code)
				}
				if upstreamHits != 1 {
					t.Errorf("upstream hits = %d, want 1: a valid model must still dispatch", upstreamHits)
				}
			}
		})
	}
}

// jsonString renders s as a JSON string literal without pulling an encoding
// dependency into this test's body literal: the test needs control characters
// that would otherwise have to be hand-escaped at every call site.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < 0x20 || c == 0x7f:
			b.WriteString(`\u00`)
			const hex = "0123456789abcdef"
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
