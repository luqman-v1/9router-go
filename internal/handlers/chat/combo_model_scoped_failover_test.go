package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

func TestIsModelScopedError_PaymentRequiredVariants(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "insufficient balance",
			body: "Insufficient balance. This request requires up to 64,197 tokens reserved.",
			want: true,
		},
		{
			name: "subscription gated model",
			body: "This model is currently available only with a subscription. Buy a subscription to use it.",
			want: true,
		},
		{
			name: "plan gated model",
			body: "This model requires an active plan.",
			want: true,
		},
		{
			name: "tier gated model",
			body: "This model is restricted to paid tier accounts.",
			want: true,
		},
		{
			name: "credits exhausted stays account scoped",
			body: "Your credits are exhausted for this billing cycle.",
			want: false,
		},
		{
			name: "spending limit stays account scoped",
			body: "Monthly spending limit reached.",
			want: false,
		},
		{
			name: "insufficient balance with spending limit stays account scoped",
			body: "Insufficient balance because spending limit is reached.",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isModelScopedError(http.StatusPaymentRequired, tt.body, "free/claude-sonnet-4.6"); got != tt.want {
				t.Errorf("isModelScopedError(402, %q) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}

func TestComboModelScoped402FailsOverToSiblingModelOnSameConnection(t *testing.T) {
	endpoints := []string{"chat", "messages"}

	for _, ep := range endpoints {
		t.Run(ep, func(t *testing.T) {
			database, cleanupDB := setupChatTestDB(t)
			defer cleanupDB()

			if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
				t.Fatalf("clear connections: %v", err)
			}
			if _, err := database.Exec(`DELETE FROM combos`); err != nil {
				t.Fatalf("clear combos: %v", err)
			}

			var requestedModels []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var payload struct {
					Model string `json:"model"`
				}
				_ = json.Unmarshal(raw, &payload)
				requestedModels = append(requestedModels, payload.Model)

				if payload.Model == "paid-sub-model" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusPaymentRequired)
					_, _ = w.Write([]byte(`{"error":{"message":"This model is currently available only with a subscription.","type":"billing_error"}}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"chatcmpl-free","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"free model answered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
			}))
			defer upstream.Close()

			connData, _ := json.Marshal(map[string]any{
				"apiKey":  "sk-single",
				"baseUrl": upstream.URL,
			})
			if _, err := database.Exec(
				`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-single', 'deepseek', 'apikey', 'Single', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
				string(connData),
			); err != nil {
				t.Fatalf("insert connection: %v", err)
			}

			comboModels, _ := json.Marshal([]string{"deepseek/paid-sub-model", "deepseek/free-model"})
			if _, err := database.Exec(
				`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-sub-free', 'combo-sub-free', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
				string(comboModels),
			); err != nil {
				t.Fatalf("insert combo: %v", err)
			}

			repo := db.NewRepo(database)
			h := NewChatHandler(repo)

			// First request: paid-sub-model returns 402 -> failover to free-model on same connection.
			rec1, _ := dispatchComboCooldownRequest(h, ep, "combo-sub-free")
			if rec1.Code != http.StatusOK {
				t.Fatalf("first request status = %d, want 200; body=%s", rec1.Code, rec1.Body.String())
			}
			if !strings.Contains(rec1.Body.String(), "free model answered") {
				t.Errorf("first request missing sibling answer: %s", rec1.Body.String())
			}

			locked, err := repo.IsConnectionModelLocked(context.Background(), "conn-single", "paid-sub-model")
			if err != nil || !locked {
				t.Errorf("paid-sub-model locked = %v (err=%v), want true", locked, err)
			}
			var rawData string
			if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'conn-single'`).Scan(&rawData); err != nil {
				t.Fatalf("read connection data: %v", err)
			}
			if until, ok := db.ConnectionCooldownUntil(rawData); ok {
				t.Errorf("rateLimitedUntil unexpectedly set to %v after model-scoped 402", until)
			}

			// Second request: paid-sub-model is already model-locked, skipped via tried,
			// and free-model still succeeds on conn-single without hitting paid-sub-model.
			beforeSecond := len(requestedModels)
			rec2, _ := dispatchComboCooldownRequest(h, ep, "combo-sub-free")
			if rec2.Code != http.StatusOK {
				t.Fatalf("second request status = %d, want 200; body=%s", rec2.Code, rec2.Body.String())
			}
			secondHits := requestedModels[beforeSecond:]
			if len(secondHits) != 1 || secondHits[0] != "free-model" {
				t.Errorf("second request upstream models = %v, want [free-model] only", secondHits)
			}
		})
	}
}
