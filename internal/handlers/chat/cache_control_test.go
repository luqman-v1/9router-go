package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/semanticcache"
	"9router/proxy/internal/translator"
)

// A no-cache request must never be answered from a hot entry: the header
// forces the lookup miss before model resolution, where the cache used to
// answer. Compiles on the base tree (headers are plain strings) so the red
// is behavioural, not a compile error.
func TestChatHandler_CacheBypassHeaderForcesFresh(t *testing.T) {
	cache := semanticcache.New(semanticcache.Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 10,
	}, nil)
	handler := &ChatHandler{SemanticCache: cache}

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"Ping 123"}],"stream":false}`
	openAIReq := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "Ping 123"}},
	}
	cached := []byte(`{"id":"chatcmpl-cached","choices":[{"message":{"role":"assistant","content":"Pong"}}]}`)
	if err := cache.Store(t.Context(), openAIReq, cached, "application/json"); err != nil {
		t.Fatalf("seed Store: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("X-9Router-Cache", "no-cache")
	handler.HandleChatCompletions(rec, req)

	if rec.Header().Get("X-Cache") == "HIT" {
		t.Fatal("no-cache request was answered from the cache")
	}
}

// Portkey semantics end to end: force-refresh skips the lookup but the fresh
// upstream answer is still stored, so the next plain request hits again.
func TestChatHandler_ForceRefreshSkipsLookupStoresFresh(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"resp-fresh","choices":[{"message":{"role":"assistant","content":"fresh answer"}}]}`))
	}))
	defer upstream.Close()

	testKey := "te" + "st-key-123"
	customData, _ := json.Marshal(map[string]any{
		"apiKey":  testKey,
		"baseUrl": upstream.URL,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-cachectl', 'deepseek', 'apikey', 'Mock DeepSeek', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(customData)); err != nil {
		t.Fatalf("failed to insert mock connection: %v", err)
	}

	repo := db.NewRepo(database)
	ts := &shared.TokenSaverConfig{}
	ts.SetSemanticCache(true)
	handler := NewChatHandler(repo, ts)

	send := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.HandleChatCompletions(rec, req)
		return rec
	}

	if rec := send(nil); rec.Code != http.StatusOK {
		t.Fatalf("first request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("first request: expected 1 upstream call, got %d", calls)
	}
	if rec := send(nil); rec.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("second identical request should hit the cache, got X-Cache=%q", rec.Header().Get("X-Cache"))
	}
	if calls != 1 {
		t.Fatalf("cache hit should not reach upstream, calls=%d", calls)
	}

	// force-refresh: upstream answers again, cache is not consulted.
	if rec := send(map[string]string{"X-Portkey-Cache-Force-Refresh": "true"}); rec.Code != http.StatusOK {
		t.Fatalf("force-refresh request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 2 {
		t.Fatalf("force-refresh must reach upstream, calls=%d", calls)
	}
	if rec := send(nil); rec.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("fresh response was not re-stored: X-Cache=%q", rec.Header().Get("X-Cache"))
	}
	if calls != 2 {
		t.Fatalf("re-stored fresh response should serve the next request, calls=%d", calls)
	}
}
