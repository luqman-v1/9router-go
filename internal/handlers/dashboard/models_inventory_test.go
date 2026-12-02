package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

// The Models page reads one endpoint, and that endpoint must answer with the
// disabled state the /v1/models listing enforces. A handler built without the
// boot's chat handler still has the repo, so the fallback has to produce the
// same inventory rather than an empty page.
func TestHandleGetModelInventory_ReportsDisabledState(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-ds", "deepseek", "apikey", "DeepSeek", nil, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if err := repo.SetKV("disabledModels", "ds", `["deepseek-chat"]`); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}

	h := NewDashboardHandler(repo)
	rec := httptest.NewRecorder()
	h.HandleGetModelInventory(rec, httptest.NewRequest(http.MethodGet, "/api/models/inventory", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var out struct {
		Providers []chat.ModelVisibilityProvider `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode inventory: %v", err)
	}

	var found bool
	for _, p := range out.Providers {
		if p.Provider != "ds" {
			continue
		}
		found = true
		if !p.Connected || !p.Active {
			t.Errorf("deepseek must report connected+active, got connected=%v active=%v", p.Connected, p.Active)
		}
		state := map[string]bool{}
		for _, m := range p.Models {
			state[m.ID] = m.Disabled
		}
		if !state["deepseek-chat"] {
			t.Errorf("deepseek-chat must be disabled, got %v", state)
		}
		if state["deepseek-reasoner"] {
			t.Errorf("deepseek-reasoner must stay enabled, got %v", state)
		}
	}
	if !found {
		t.Fatalf("provider ds missing from inventory: %+v", out.Providers)
	}
}
