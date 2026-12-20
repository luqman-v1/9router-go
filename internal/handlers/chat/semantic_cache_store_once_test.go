package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/semanticcache"
)

// putSpy counts Store's writes into the backing store: the capture defer in
// HandleChatCompletions and the direct Store in handleJSONResponse used to
// write the same response bytes twice per cacheable request (#2830).
type putSpy struct {
	*semanticcache.LRUStore
	puts     atomic.Int32
	lastBody []byte
}

func (s *putSpy) Put(ctx context.Context, key string, e semanticcache.Entry) error {
	s.puts.Add(1)
	s.lastBody = e.ResponseBody
	return s.LRUStore.Put(ctx, key, e)
}

// One cacheable non-stream request must store exactly once. The lane chosen
// here is a custom openai-compatible node: with no registered executor it
// reaches handleJSONResponse's !translate branch, where the direct Store
// duplicated the write the capture defer in HandleChatCompletions already
// performs.
func TestChatHandler_SemanticCacheStoresOnce(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"auto","choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`))
	}))
	defer upstream.Close()

	// A custom openai-compatible node has no registered executor, so the
	// request reaches the forwardRequest lane and handleJSONResponse.
	const nodeID = "openai-compatible-chat-storeonce"
	nodeData := `{"prefix":"storeonce","apiType":"chat","baseUrl":"` + upstream.URL + `"}`
	if _, err := database.Exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES
		(?, 'openai-compatible', 'StoreOnce', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		nodeID, nodeData); err != nil {
		t.Fatalf("failed to insert mock node: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-storeonce', ?, 'apikey', 'StoreOnce', 1, 1, '{"apiKey":"sk-storeonce"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		nodeID); err != nil {
		t.Fatalf("failed to insert mock connection: %v", err)
	}

	repo := db.NewRepo(database)
	ts := &shared.TokenSaverConfig{}
	ts.SetSemanticCache(true)
	handler := NewChatHandler(repo, ts)

	spy := &putSpy{LRUStore: semanticcache.NewLRUStore(100, time.Hour)}
	handler.SemanticCache = semanticcache.New(semanticcache.Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 100,
	}, spy)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"storeonce/auto","messages":[{"role":"user","content":"hello"}],"stream":false}`))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if got := spy.puts.Load(); got != 1 {
		t.Fatalf("one cacheable non-stream request must store once, got %d stores (double-store)", got)
	}
	if !strings.Contains(string(spy.lastBody), "answer") {
		t.Errorf("stored body %q does not carry the response content", spy.lastBody)
	}
}
