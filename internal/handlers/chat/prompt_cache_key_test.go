package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/promptcache"
)

// The exact-prompt key must cover every request field that changes the
// answer (#2825): response_format, stop and the X-9Router-Cache namespace.
// Two requests differing only in one of those used to share one entry, so a
// json_object request was served the text-mode body cached for its twin.
func TestChatHandler_PromptCacheSeparatesResponseShape(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"resp-shape","choices":[{"message":{"role":"assistant","content":"answer"}}]}`))
	}))
	defer upstream.Close()

	testKey := "te" + "st-key-123"
	customData, _ := json.Marshal(map[string]any{
		"apiKey":  testKey,
		"baseUrl": upstream.URL,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-promptshape', 'deepseek', 'apikey', 'Mock DeepSeek', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(customData)); err != nil {
		t.Fatalf("failed to insert mock connection: %v", err)
	}

	repo := db.NewRepo(database)
	ts := &shared.TokenSaverConfig{}
	ts.SetPromptCache(true)
	handler := NewChatHandler(repo, ts)
	handler.PromptCache = promptcache.New(100, time.Minute)

	send := func(extra string, headers map[string]string) *httptest.ResponseRecorder {
		body := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}]` + extra + `,"stream":false}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.HandleChatCompletions(rec, req)
		return rec
	}

	if rec := send(`,"response_format":{"type":"json_object"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("seed request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("seed: expected 1 upstream call, got %d", calls)
	}

	// Same messages, no response_format: a different answer shape, so the
	// json_object entry must not serve it.
	if rec := send("", nil); rec.Code != http.StatusOK {
		t.Fatalf("plain request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 2 {
		t.Fatalf("a body without response_format must miss the json_object entry, upstream calls=%d", calls)
	}

	// Same messages, different stop: different sampling, must miss too.
	if rec := send(`,"stop":["END"]`, nil); rec.Code != http.StatusOK {
		t.Fatalf("stop request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 3 {
		t.Fatalf("a different stop must miss, upstream calls=%d", calls)
	}

	// Identical body, different X-9Router-Cache namespace: another tenant's
	// entry must not answer.
	if rec := send("", map[string]string{"X-9Router-Cache-Namespace": "tenant-b"}); rec.Code != http.StatusOK {
		t.Fatalf("namespace request: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if calls != 4 {
		t.Fatalf("a different cache namespace must miss, upstream calls=%d", calls)
	}
}
