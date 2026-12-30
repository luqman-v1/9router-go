package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

func TestHandleGetRoutableModels_PublishesConnectedIdsAndCombos(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-ds", "deepseek", "apikey", "DeepSeek", nil, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if err := repo.SetKV("disabledModels", "ds", `["deepseek-chat"]`); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}
	if err := repo.CreateCombo("combo-e2e", "combo-e2e", "llm", `["ds/deepseek-reasoner"]`, "fallback", ""); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	h := NewDashboardHandler(repo)
	rec := httptest.NewRecorder()
	h.HandleGetRoutableModels(rec, httptest.NewRequest(http.MethodGet, "/api/models/routable", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	have := make(map[string]bool, len(out.Models))
	for _, id := range out.Models {
		have[id] = true
	}
	if !have["combo-e2e"] || !have["ds/deepseek-reasoner"] {
		t.Fatalf("routable list must carry the combo and the enabled connected model, got %v", out.Models)
	}
	if have["ds/deepseek-chat"] {
		t.Fatalf("disabled model must not be suggested, got %v", out.Models)
	}
	if have["deepseek/deepseek-reasoner"] {
		t.Fatalf("published ids use the configured alias, not the canonical provider id, got %v", out.Models)
	}
}

func TestHandleCheckModelRoute_ReportsVerdictAndValidatesID(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	rec := httptest.NewRecorder()
	h.HandleCheckModelRoute(rec, httptest.NewRequest(http.MethodGet, "/api/models/route-check", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without id, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.HandleCheckModelRoute(rec, httptest.NewRequest(http.MethodGet, "/api/models/route-check?id=deepseek/deepseek-v4.1-flash-1214", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out chat.ModelRouteCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Routable || out.Reason != chat.ModelRouteNoActiveConnection || out.Provider != "deepseek" {
		t.Fatalf("expected no_active_connection for deepseek, got %+v", out)
	}

	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-ds", "deepseek", "apikey", "DeepSeek", nil, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	rec = httptest.NewRecorder()
	h.HandleCheckModelRoute(rec, httptest.NewRequest(http.MethodGet, "/api/models/route-check?id=deepseek/deepseek-v4.1-flash-1214", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !out.Routable || out.Provider != "deepseek" {
		t.Fatalf("expected routable after connecting deepseek, got %+v", out)
	}
}
