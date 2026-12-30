package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

// Partial failure: one refreshable connection up, one dead. The endpoint must
// answer 200 with counts — a single dead upstream must not read as a broken
// sync (review round 4, blocker 2).

func TestHandleRefreshLiveCatalogs_PartialFailureReportsCounts(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[{"id":"ok-model","context_length":4096}]}`))
	}))
	defer srv.Close()

	if _, err := repo.CreateProviderNode("openai-compatible-chat-partial", "openai-compatible", "Partial",
		`{"prefix":"partx","apiType":"chat"}`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	seeds := [][2]string{
		{"conn-partok", srv.URL},
		{"conn-partdead", "http://127.0.0.1:1/v1"},
	}
	for _, s := range seeds {
		if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
			('` + s[0] + `', 'openai-compatible-chat-partial', 'apikey', 'Part', 1, 1, '{"apiKey":"sk-x","baseUrl":"` + s[1] + `"}', '2026-10-28T00:00:00Z', '2026-10-28T00:00:00Z')`); err != nil {
			t.Fatalf("seed connection %s: %v", s[0], err)
		}
	}

	h := &DashboardHandler{Repo: repo, ChatH: chat.NewChatHandler(repo)}
	rec := postRefresh(h, "openai-compatible-chat-partial")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 on partial failure (body: %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, `"refreshed":1`) || !strings.Contains(got, `"failed":1`) {
		t.Fatalf("body must report 1 refreshed + 1 failed, got: %s", rec.Body.String())
	}
}
