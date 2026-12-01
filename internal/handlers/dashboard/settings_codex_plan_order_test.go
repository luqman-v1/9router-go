package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Codex tier list is ranked against a fixed label set, so the write path
// must store only labels the router can rank: an unknown label would sit in the
// row forever, ranking nothing, and still be echoed back as if configured.

func TestApplyCodexPlanOrderUpdateNormalizes(t *testing.T) {
	updates := map[string]any{
		"codexPlanOrderTiers": []any{"Pro", " free ", "pro", "bogus", "", "go", 42},
	}
	applyCodexPlanOrderUpdate(updates)

	got, ok := updates["codexPlanOrderTiers"].([]string)
	if !ok {
		t.Fatalf("codexPlanOrderTiers = %T, want []string", updates["codexPlanOrderTiers"])
	}
	want := []string{"pro", "free", "go"}
	if len(got) != len(want) {
		t.Fatalf("tiers = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tiers = %v, want %v", got, want)
		}
	}
}

func TestApplyCodexPlanOrderUpdateLeavesAbsentListAlone(t *testing.T) {
	updates := map[string]any{"codexPlanOrderEnabled": true}
	applyCodexPlanOrderUpdate(updates)
	if _, ok := updates["codexPlanOrderTiers"]; ok {
		t.Fatalf("a partial update invented codexPlanOrderTiers: %v", updates)
	}
}

func TestApplyCodexPlanOrderUpdateDropsNonArray(t *testing.T) {
	updates := map[string]any{"codexPlanOrderTiers": "pro,plus"}
	applyCodexPlanOrderUpdate(updates)
	if _, ok := updates["codexPlanOrderTiers"]; ok {
		t.Fatalf("a non-array tier list was stored: %v", updates)
	}
}

// TestSettingsEndpointPersistsCodexPlanOrder drives the real handler, so the
// contract the dashboard depends on is pinned end to end: PUT stores the two
// keys and GET returns them.
func TestSettingsEndpointPersistsCodexPlanOrder(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	body := `{"codexPlanOrderEnabled":true,"codexPlanOrderTiers":["pro","free"]}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings status = %d, body = %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, `"codexPlanOrderEnabled":true`) {
		t.Errorf("GET body missing the toggle: %s", got)
	}
	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if !settings.CodexPlanOrderEnabled || len(settings.CodexPlanOrderTiers) != 2 {
		t.Errorf("stored settings = %+v, want the toggle on and two tiers", settings)
	}
}
