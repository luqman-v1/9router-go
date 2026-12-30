package chat

import (
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// seedRetryPolicyFixture wires deepseek to an upstream that always answers 503
// and groq to a healthy one, then stores the given per-provider retry policy
// for deepseek. It returns the stalled upstream's call counter, the database
// and the repo, so a test can seed its own combo.
func seedRetryPolicyFixture(t *testing.T, policy map[string]any) (*atomic.Int32, *sql.DB, *db.Repo) {
	t.Helper()

	var stalledCalls atomic.Int32
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stalledCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"service unavailable"}}`)
	}))
	t.Cleanup(stalled.Close)

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"healthy fallback response"}}]}`))
	}))
	t.Cleanup(healthy.Close)

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	clearSeededConns(t, database)

	dsData, _ := json.Marshal(map[string]any{"apiKey": "sk-test", "baseUrl": stalled.URL})
	gqData, _ := json.Marshal(map[string]any{"apiKey": "sk-test", "baseUrl": healthy.URL})

	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ds', 'deepseek', 'apikey', 'Stalled', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z'),
		('conn-gq', 'groq', 'apikey', 'Healthy', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(dsData), string(gqData)); err != nil {
		t.Fatalf("insert providerConnections: %v", err)
	}

	repo := db.NewRepo(database)
	if policy != nil {
		if err := repo.UpdateSettingsRaw(map[string]any{
			"providerOverrides": map[string]any{"deepseek": map[string]any{"retryPolicy": policy}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return &stalledCalls, database, repo
}

// A combo member's configured retry policy bounds the retries the member
// spends before the combo advances: attempts=1 means 1 initial + 1 retry,
// not the built-in 3 retries. The delay is small so the test pays it.
func TestComboProviderRetryPolicyCapsMemberRetries(t *testing.T) {
	stalledCalls, database, repo := seedRetryPolicyFixture(t, map[string]any{"attempts": 1, "delayMs": 10})

	comboModels, _ := json.Marshal([]string{"deepseek/deepseek-chat", "groq/qwen3-32b"})
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES
		('c-retry-policy', 'retry-policy-combo', 'llm', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(comboModels)); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	h := NewChatHandler(repo)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"retry-policy-combo","messages":[{"role":"user","content":"hello"}]}`))
	h.HandleChatCompletions(w, req)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "healthy fallback response") {
		t.Fatalf("status = %d body = %s, want the healthy fallback served", w.Code, w.Body.String())
	}
	// Load-bearing: the built-in policy would stall here 1 + 3 times (4 calls).
	if got := stalledCalls.Load(); got != 2 {
		t.Errorf("policy attempts=1 must give 2 stalled calls, got %d", got)
	}
}

// The account-fallback path (a direct provider/model request) honours the same
// policy — this is the wiring in handleAccountFallback.
func TestAccountFallbackProviderRetryPolicyCapsRetries(t *testing.T) {
	stalledCalls, _, repo := seedRetryPolicyFixture(t, map[string]any{"attempts": 1, "delayMs": 10})

	h := NewChatHandler(repo)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}]}`))
	h.HandleChatCompletions(w, req)

	if w.Code == http.StatusOK {
		t.Fatalf("an always-503 upstream must not be served as success: %s", w.Body.String())
	}
	if got := stalledCalls.Load(); got != 2 {
		t.Errorf("policy attempts=1 must give 2 stalled calls, got %d", got)
	}
}
