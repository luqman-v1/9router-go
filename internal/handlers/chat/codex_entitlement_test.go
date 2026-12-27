package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/modelbreaker"
)

// A free ChatGPT account refuses a paid model with a 400 model_not_found. That
// is a verdict on the account: the next account must serve the turn, the free
// one must not be redialled, and the breaker shared by every account must stay
// closed.
func TestCodexUnentitledAccountDoesNotBlockTheModel(t *testing.T) {
	const model = codexAstra + "(fast)"
	lanes := map[string]func(h *ChatHandler, rec *httptest.ResponseRecorder) error{
		"single provider": func(h *ChatHandler, rec *httptest.ResponseRecorder) error {
			body := []byte(`{"model":"` + model + `","input":[{"role":"user","content":"hi"}]}`)
			return h.handleAccountFallback(context.Background(), rec, "codex", model, "", body, false, false, "/v1/responses")
		},
		"chat combo": func(h *ChatHandler, rec *httptest.ResponseRecorder) error {
			body := []byte(`{"model":"c","messages":[{"role":"user","content":"hi"}]}`)
			h.handleComboFallback(context.Background(), rec, body, []string{"codex/" + model}, "fallback", false, false, "c", 0)
			return nil
		},
		"messages combo": func(h *ChatHandler, rec *httptest.ResponseRecorder) error {
			req := map[string]any{"model": "c", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
			h.handleMessagesComboFallback(context.Background(), rec, req, []string{"codex/" + model}, "fallback", false, "c", 0)
			return nil
		},
	}
	for name, send := range lanes {
		t.Run(name, func(t *testing.T) {
			var freeHits, teamHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.Header.Get("Authorization"), "conn-free") {
					freeHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"The '` + codexAstra + `' model is not supported when using Codex with a ChatGPT account.","code":"model_not_found"}}`))
					return
				}
				teamHits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
					"event: response.completed\ndata: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"))
			}))
			defer srv.Close()

			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			clearSeededConns(t, database)
			seedCodexConn(t, database, "conn-free", "top", nil, srv.URL+"/v1/responses")
			seedCodexConn(t, database, "conn-team", "top", nil, srv.URL+"/v1/responses")
			if _, err := database.Exec(`UPDATE providerConnections SET priority = 2 WHERE id = 'conn-team'`); err != nil {
				t.Fatalf("set priority: %v", err)
			}

			// One charged failure is enough to park the pair.
			modelbreaker.ResetAll()
			t.Cleanup(modelbreaker.ResetAll)
			breaker := modelbreaker.BreakerFor("codex", model, oneFailureOptions)

			h := NewChatHandler(db.NewRepo(database))
			for i := range 2 {
				rec := httptest.NewRecorder()
				if err := send(h, rec); err != nil {
					t.Fatalf("request %d: %v", i+1, err)
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("request %d: status = %d, want 200; body=%s", i+1, rec.Code, rec.Body.String())
				}
			}
			if got := freeHits.Load(); got != 1 {
				t.Errorf("free account dialled %d times, want 1", got)
			}
			if got := teamHits.Load(); got != 2 {
				t.Errorf("team account served %d requests, want 2", got)
			}
			if got := breaker.State(); got != modelbreaker.StateClosed {
				t.Errorf("breaker state = %v, want closed", got)
			}
		})
	}
}

// Upstream validation errors can echo client input, so a request carrying the
// refusal sentence must not lock the model on an account other clients share.
func TestCodexEchoedRefusalDoesNotLockTheAccount(t *testing.T) {
	const refusal = "The '" + codexAstra + "' model is not supported when using Codex with a ChatGPT account."
	bodies := map[string]string{
		"echoed inside another error": `{"error":{"message":"Invalid value: \"` + refusal + `\"","code":"invalid_value"}}`,
		"exact sentence, other code":  `{"error":{"message":"` + refusal + `","code":"invalid_value"}}`,
		"echoed with the right code":  `{"error":{"message":"No tool named ` + refusal + `","code":"model_not_found"}}`,
		"another model":               `{"error":{"message":"The '` + codexLuna + `' model is not supported when using Codex with a ChatGPT account.","code":"model_not_found"}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			clearSeededConns(t, database)
			seedCodexConn(t, database, "conn-cx", "top", nil, "")
			h := NewChatHandler(db.NewRepo(database))
			ue := &upstreamError{StatusCode: http.StatusBadRequest, Body: []byte(body)}
			if h.parkUnentitledCodexAccount(context.Background(), "codex", codexAstra+"(fast)", "conn-cx", ue) {
				t.Error("treated as a plan refusal")
			}
			var data string
			if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'conn-cx'`).Scan(&data); err != nil {
				t.Fatalf("read connection: %v", err)
			}
			if strings.Contains(data, "modelLock_") {
				t.Errorf("account was locked: %s", data)
			}
		})
	}
}
