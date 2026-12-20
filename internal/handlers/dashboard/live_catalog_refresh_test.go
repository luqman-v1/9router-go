package dashboard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

// The refresh endpoint is the operator's discovery trigger under the
// cache-only build; its failure cases must not answer 200.

func postRefresh(h *DashboardHandler, provider string) *httptest.ResponseRecorder {
	q := url.Values{}
	if provider != "" {
		q.Set("provider", provider)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/models/live-catalog/refresh?"+q.Encode(), nil)
	h.HandleRefreshLiveCatalogs(rec, req)
	return rec
}

func TestHandleRefreshLiveCatalogs_BadGatewayWhenEveryRefreshFails(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	// A live provider whose upstream is unreachable (nothing listens there).
	if _, err := repo.CreateProviderNode("openai-compatible-chat-refreshfail", "openai-compatible", "RefreshFail",
		`{"prefix":"reffail","apiType":"chat","baseUrl":"http://127.0.0.1:1/v1"}`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-refreshfail', 'openai-compatible-chat-refreshfail', 'apikey', 'RefreshFail', 1, 1, '{"apiKey":"sk-x"}', '2026-10-28T00:00:00Z', '2026-10-28T00:00:00Z')`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	h := &DashboardHandler{Repo: repo, ChatH: chat.NewChatHandler(repo)}
	rec := postRefresh(h, "openai-compatible-chat-refreshfail")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestHandleRefreshLiveCatalogs_SuccessReportsCounts(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[{"id":"ok-model","context_length":4096}]}`))
	}))
	defer srv.Close()

	if _, err := repo.CreateProviderNode("openai-compatible-chat-refreshok", "openai-compatible", "RefreshOK",
		`{"prefix":"refok","apiType":"chat","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-refreshok', 'openai-compatible-chat-refreshok', 'apikey', 'RefreshOK', 1, 1, '{"apiKey":"sk-x"}', '2026-10-28T00:00:00Z', '2026-10-28T00:00:00Z')`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	h := &DashboardHandler{Repo: repo, ChatH: chat.NewChatHandler(repo)}
	rec := postRefresh(h, "openai-compatible-chat-refreshok")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	kv, err := repo.GetKVScope("liveCatalogs")
	if err != nil || kv["conn-refreshok"] == "" {
		t.Fatalf("refresh must persist the catalog (kv err=%v)", err)
	}
}

func TestHandleRefreshLiveCatalogs_NoChatHandlerAnswersNotImplemented(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := &DashboardHandler{Repo: repo}
	rec := postRefresh(h, "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
}
