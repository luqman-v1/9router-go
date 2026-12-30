package media

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// Upstream parity (decolua/9router ec669280): a search failure lock is scoped
// to the search lane (websearch:<provider>), so a search provider that shares
// its connection with chat can never park the chat key. The antigravity search
// seat runs on gemini-2.5-flash — a real chat model — so an unscoped lock takes
// antigravity chat offline for it.
func TestSearchFailureLockIsScopedToTheSearchLane(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"rate limited"}}`))
	}))
	defer upstream.Close()

	ag := providers.KnownProviders["antigravity"]
	origBase := ag.BaseURL
	ag.BaseURL = upstream.URL
	providers.KnownProviders["antigravity"] = ag
	defer func() {
		ag.BaseURL = origBase
		providers.KnownProviders["antigravity"] = ag
	}()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	// One connection only: with two, the chat availability check would pass
	// even with the shared model parked, and the test would miss the bug.
	connData, _ := json.Marshal(map[string]any{"apiKey": "ag-token-conn-ag-1", "projectId": "test-project-id"})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ag-1', 'antigravity', 'oauth', 'AG', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"ag","query":"latest AI news"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 to reach the client, got %d: %s", rec.Code, rec.Body.String())
	}

	const chatModel = "gemini-2.5-flash"

	searchLocked, err := repo.IsConnectionModelLocked(context.Background(), "conn-ag-1", "websearch:antigravity")
	if err != nil {
		t.Fatalf("search lock check: %v", err)
	}
	if !searchLocked {
		t.Errorf("expected the failure lock under websearch:antigravity")
	}

	chatLocked, err := repo.IsConnectionModelLocked(context.Background(), "conn-ag-1", chatModel)
	if err != nil {
		t.Fatalf("chat lock check: %v", err)
	}
	if chatLocked {
		t.Errorf("connection carries modelLock_%s after a SEARCH failure: search must not park the shared chat model", chatModel)
	}

	if !repo.IsProviderAvailable(context.Background(), "antigravity", chatModel) {
		t.Errorf("antigravity/%s reads unavailable after a search failure: chat was taken offline by search", chatModel)
	}
}
