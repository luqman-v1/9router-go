package chat

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

func dispatchComboCooldownRequest(handler *ChatHandler, endpoint, comboName string) (*httptest.ResponseRecorder, time.Duration) {
	before := time.Now()
	rec := httptest.NewRecorder()
	if endpoint == "chat" {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"`+comboName+`","messages":[{"role":"user","content":"hi"}],"stream":false}`))
		handler.HandleChatCompletions(rec, req)
	} else {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages",
			strings.NewReader(`{"model":"`+comboName+`","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"stream":false}`))
		handler.HandleMessages(rec, req)
	}
	return rec, time.Since(before)
}

func TestComboCooldownReturns429WithRetryAfter(t *testing.T) {
	endpoints := []struct {
		name     string
		endpoint string
	}{
		{name: "chat", endpoint: "chat"},
		{name: "messages", endpoint: "messages"},
	}

	t.Run("account cooldown", func(t *testing.T) {
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				database, cleanupDB := setupChatTestDB(t)
				defer cleanupDB()

				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear connections: %v", err)
				}
				if _, err := database.Exec(`DELETE FROM combos`); err != nil {
					t.Fatalf("clear combos: %v", err)
				}

				deadUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("cooling connection must not dial upstream")
					w.WriteHeader(http.StatusInternalServerError)
				}))
				defer deadUpstream.Close()

				resetAt := time.Now().UTC().Add(45 * time.Second).Format(time.RFC3339)
				connData, _ := json.Marshal(map[string]any{
					"apiKey":           "sk-cooling",
					"baseUrl":          deadUpstream.URL,
					"rateLimitedUntil": resetAt,
				})
				if _, err := database.Exec(
					`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-cooling', 'deepseek', 'apikey', 'Cooling', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(connData),
				); err != nil {
					t.Fatalf("insert cooling connection: %v", err)
				}

				comboModels, _ := json.Marshal([]string{"deepseek/deepseek-chat"})
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('combo-cd', 'combo-cooldown', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(comboModels),
				); err != nil {
					t.Fatalf("insert combo: %v", err)
				}

				handler := NewChatHandler(db.NewRepo(database))
				rec, elapsed := dispatchComboCooldownRequest(handler, ep.endpoint, "combo-cooldown")

				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429; body: %s", rec.Code, rec.Body.String())
				}
				if elapsed >= 2*time.Second {
					t.Errorf("elapsed = %v, must not sleep on a 45s cooldown", elapsed)
				}

				raHeader := rec.Header().Get("Retry-After")
				secs, err := strconv.Atoi(raHeader)
				if err != nil || secs < 1 || secs > 46 {
					t.Fatalf("Retry-After header = %q, want integer in [1, 46]: %v", raHeader, err)
				}

				var envelope struct {
					Error struct {
						Type       string `json:"type"`
						Message    string `json:"message"`
						ResetAt    string `json:"reset_at"`
						RetryAfter *int   `json:"retry_after"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
					t.Fatalf("unmarshal error body: %v; body: %s", err, rec.Body.String())
				}
				if envelope.Error.Type != "rate_limit_error" {
					t.Errorf("error.type = %q, want rate_limit_error", envelope.Error.Type)
				}
				if envelope.Error.RetryAfter == nil || *envelope.Error.RetryAfter <= 0 {
					t.Errorf("error.retry_after = %v, want > 0", envelope.Error.RetryAfter)
				}
				if envelope.Error.ResetAt == "" {
					t.Errorf("error.reset_at is empty, want RFC3339 timestamp")
				}
			})
		}
	})

	t.Run("canonical model lock", func(t *testing.T) {
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				database, cleanupDB := setupChatTestDB(t)
				defer cleanupDB()

				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear connections: %v", err)
				}
				if _, err := database.Exec(`DELETE FROM combos`); err != nil {
					t.Fatalf("clear combos: %v", err)
				}

				deadUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Error("model-locked connection must not dial upstream")
					w.WriteHeader(http.StatusInternalServerError)
				}))
				defer deadUpstream.Close()

				// Lock only the canonical model key (gemini-3.7-flash-tiered),
				// leaving the raw key unlocked so ProviderAvailableForRequest
				// does not short-circuit before getBestConnectionWithContext.
				lockUntil := time.Now().UTC().Add(60 * time.Second).Format(time.RFC3339)
				connData, _ := json.Marshal(map[string]any{
					"apiKey":                            "tok-ag",
					"accessToken":                       "tok-ag",
					"baseUrl":                           deadUpstream.URL,
					"projectId":                         "test-proj-lock",
					"modelLock_gemini-3.7-flash-tiered": lockUntil,
					"providerSpecificData": map[string]any{
						"projectId": "test-proj-lock",
					},
				})
				if _, err := database.Exec(
					`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-ag-lock', 'antigravity', 'oauth', 'AG Lock', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(connData),
				); err != nil {
					t.Fatalf("insert antigravity connection: %v", err)
				}

				comboModels, _ := json.Marshal([]string{"antigravity/gemini-3.7-flash-low"})
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('combo-lock', 'combo-model-lock', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(comboModels),
				); err != nil {
					t.Fatalf("insert combo: %v", err)
				}

				handler := NewChatHandler(db.NewRepo(database))
				rec, elapsed := dispatchComboCooldownRequest(handler, ep.endpoint, "combo-model-lock")

				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429; body: %s", rec.Code, rec.Body.String())
				}
				if elapsed >= 2*time.Second {
					t.Errorf("elapsed = %v, must not sleep on a 60s model lock", elapsed)
				}

				raHeader := rec.Header().Get("Retry-After")
				secs, err := strconv.Atoi(raHeader)
				if err != nil || secs < 1 || secs > 61 {
					t.Fatalf("Retry-After header = %q, want integer in [1, 61]: %v", raHeader, err)
				}

				var envelope struct {
					Error struct {
						Type string `json:"type"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
					t.Fatalf("unmarshal error body: %v; body: %s", err, rec.Body.String())
				}
				if envelope.Error.Type != "rate_limit_error" {
					t.Errorf("error.type = %q, want rate_limit_error", envelope.Error.Type)
				}
			})
		}
	})

	t.Run("fallback combo reached when primary in cooldown", func(t *testing.T) {
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				database, cleanupDB := setupChatTestDB(t)
				defer cleanupDB()

				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear connections: %v", err)
				}
				if _, err := database.Exec(`DELETE FROM combos`); err != nil {
					t.Fatalf("clear combos: %v", err)
				}

				healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"backup answered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
				}))
				defer healthyUpstream.Close()

				resetAt := time.Now().UTC().Add(45 * time.Second).Format(time.RFC3339)
				coolingData, _ := json.Marshal(map[string]any{
					"apiKey":           "sk-cool",
					"baseUrl":          "http://127.0.0.1:1",
					"rateLimitedUntil": resetAt,
				})
				if _, err := database.Exec(
					`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-pri', 'openai', 'apikey', 'Pri', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(coolingData),
				); err != nil {
					t.Fatalf("insert primary connection: %v", err)
				}

				healthyData, _ := json.Marshal(map[string]any{
					"apiKey":  "sk-ok",
					"baseUrl": healthyUpstream.URL,
				})
				if _, err := database.Exec(
					`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-fb', 'deepseek', 'apikey', 'Backup', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(healthyData),
				); err != nil {
					t.Fatalf("insert backup connection: %v", err)
				}

				priModels, _ := json.Marshal([]string{"openai/gpt-4o"})
				fbModels, _ := json.Marshal([]string{"deepseek/deepseek-chat"})
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-pri', 'combo-primary', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(priModels),
				); err != nil {
					t.Fatalf("insert primary combo: %v", err)
				}
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-fb', 'combo-backup', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(fbModels),
				); err != nil {
					t.Fatalf("insert backup combo: %v", err)
				}

				repo := db.NewRepo(database)
				if err := repo.SetComboStrategy("combo-primary", db.ComboStrategy{
					Strategy:       "fallback",
					FallbackCombos: []string{"combo-backup"},
				}); err != nil {
					t.Fatalf("set combo strategy: %v", err)
				}

				handler := NewChatHandler(repo)
				rec, _ := dispatchComboCooldownRequest(handler, ep.endpoint, "combo-primary")

				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200 from fallback combo; body: %s", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), "backup answered") {
					t.Errorf("unexpected body: %s", rec.Body.String())
				}
			})
		}
	})

	t.Run("no valid entries still returns 502", func(t *testing.T) {
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				database, cleanupDB := setupChatTestDB(t)
				defer cleanupDB()

				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear connections: %v", err)
				}
				if _, err := database.Exec(`DELETE FROM combos`); err != nil {
					t.Fatalf("clear combos: %v", err)
				}

				comboModels, _ := json.Marshal([]string{"deepseek/deepseek-chat"})
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('combo-empty', 'combo-no-entries', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(comboModels),
				); err != nil {
					t.Fatalf("insert combo: %v", err)
				}

				handler := NewChatHandler(db.NewRepo(database))
				rec, _ := dispatchComboCooldownRequest(handler, ep.endpoint, "combo-no-entries")

				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status = %d, want 502; body: %s", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), "all combo models failed: no valid entries") {
					t.Errorf("unexpected body: %s", rec.Body.String())
				}
			})
		}
	})

	t.Run("oauth reauth park not misreported as 429", func(t *testing.T) {
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				database, cleanupDB := setupChatTestDB(t)
				defer cleanupDB()

				if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
					t.Fatalf("clear connections: %v", err)
				}
				if _, err := database.Exec(`DELETE FROM combos`); err != nil {
					t.Fatalf("clear combos: %v", err)
				}

				parkedUntil := time.Now().UTC().Add(45 * time.Second).Format(time.RFC3339)
				connData, _ := json.Marshal(map[string]any{
					"apiKey":           "sk-reauth",
					"baseUrl":          "http://127.0.0.1:1",
					"oauthLockedUntil": parkedUntil,
					"testStatus":       "reauth_required",
				})
				if _, err := database.Exec(
					`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-reauth', 'deepseek', 'oauth', 'Reauth', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(connData),
				); err != nil {
					t.Fatalf("insert reauth connection: %v", err)
				}

				comboModels, _ := json.Marshal([]string{"deepseek/deepseek-chat"})
				if _, err := database.Exec(
					`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('combo-reauth', 'combo-reauth-park', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
					string(comboModels),
				); err != nil {
					t.Fatalf("insert combo: %v", err)
				}

				handler := NewChatHandler(db.NewRepo(database))
				rec, _ := dispatchComboCooldownRequest(handler, ep.endpoint, "combo-reauth-park")

				if rec.Code == http.StatusTooManyRequests {
					t.Fatalf("status = 429, OAuth reauth park must not be misreported as 429; body: %s", rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), "rate_limit_error") {
					t.Errorf("OAuth reauth park must not return rate_limit_error; body: %s", rec.Body.String())
				}
			})
		}
	})
}
