package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

// Review blocker: the Sync Models button (POST /api/models/sync) must also
// drive live-catalog discovery under the cache-only build — it is the only
// operator-facing discovery trigger the dashboard has. Proven with a
// compatible node whose baseUrl points at the test feed, the same way the
// live-catalog resolver reaches it.
func TestHandleSyncProviderModels_TriggersLiveCatalogRefresh(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[{"id":"node-model","context_length":8192}]}`))
	}))
	defer srv.Close()

	nodeData := `{"prefix":"syncnode","apiType":"chat","baseUrl":"` + srv.URL + `"}`
	if _, err := repo.CreateProviderNode("openai-compatible-chat-syncnode", "openai-compatible", "SyncNode", nodeData); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-syncnode', 'openai-compatible-chat-syncnode', 'apikey', 'SyncNode', 1, 1, '{"apiKey":"sk-x"}', '2026-10-28T00:00:00Z', '2026-10-28T00:00:00Z')`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	h := &DashboardHandler{Repo: repo, ChatH: chat.NewChatHandler(repo)}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/sync?provider=openai-compatible-chat-syncnode", nil)
	h.HandleSyncProviderModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	kv, err := repo.GetKVScope("liveCatalogs")
	if err != nil {
		t.Fatalf("kv scope: %v", err)
	}
	if kv["conn-syncnode"] == "" {
		t.Fatal("sync must refresh the provider's live catalog (persisted record missing)")
	}
}
