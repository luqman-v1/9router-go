package dashboard

import (
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/providers"
)

// Regression (review of PR #2758 at head 37b9f52d0): the discovery-pass reuse
// path keyed RefreshedCatalogModelIDs ids raw, but RetainLiveModels matches
// DeprecationKey(provider, model) — so a Gone badge for a model the refreshed
// catalogue still lists survived every sync with revived:0. The reuse path
// must key the live set the same way the proxy-path fetch does.
func TestHandleSyncProviderModels_ReviveDeprecationFromRefreshedCatalog(t *testing.T) {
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

	const provider = "openai-compatible-chat-syncnode"
	if err := repo.RecordModelDeprecation(providers.ModelDeprecation{
		Provider:   provider,
		Model:      "node-model",
		Status:     providers.DeprecationGone,
		Message:    "upstream 410",
		DetectedAt: "2026-12-20T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed deprecation: %v", err)
	}

	h := &DashboardHandler{Repo: repo, ChatH: chat.NewChatHandler(repo)}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/sync?provider="+provider, nil)
	h.HandleSyncProviderModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	var resp struct {
		Synced  int `json:"synced"`
		Revived int `json:"revived"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode sync response %q: %v", rec.Body.String(), err)
	}
	if resp.Revived != 1 {
		t.Fatalf("revived = %d, want 1 — the refreshed catalogue still lists node-model (response: %s)", resp.Revived, rec.Body.String())
	}
	if _, err := repo.GetModelDeprecation(provider, "node-model"); !errors.Is(err, db.ErrModelNotDeprecated) {
		t.Fatalf("Gone badge survived a sync whose catalogue still lists the model: %v", err)
	}
}
