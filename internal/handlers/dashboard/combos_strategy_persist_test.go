package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A strategy the API accepted must survive. POST/PUT used to write it with an
// UPDATE against a nonexistent combos.strategy column; the error was swallowed
// by `_, _ =` and the combo silently routed on the global default instead of
// what the caller asked for.
func TestComboStrategyRoundTrip(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	rec := postJSON(t, router, "/api/combos", map[string]any{
		"id":       "combo-1",
		"name":     "My Combo",
		"models":   []string{"bzl/auto:free"},
		"strategy": "round-robin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	get := func() []map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/combos", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("get combos = %d: %s", rec.Code, rec.Body.String())
		}
		var combos []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &combos); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return combos
	}
	strategyOf := func(combos []map[string]any) any {
		for _, c := range combos {
			if c["name"] == "My Combo" {
				return c["strategy"]
			}
		}
		t.Fatalf("combo My Combo not found in GET response: %v", combos)
		return nil
	}

	if got := strategyOf(get()); got != "round-robin" {
		t.Fatalf("POST strategy: combo reports strategy %v, want round-robin", got)
	}

	rec = putJSON(t, router, "/api/combos/combo-1", map[string]any{
		"strategy": "random",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := strategyOf(get()); got != "random" {
		t.Fatalf("PUT strategy: combo reports strategy %v, want random", got)
	}

	// Cleanup asserts the db-level regression too: the settings entry, not a
	// combos column, is where the strategy now has to live.
	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	entry, ok := settings.ComboStrategies["My Combo"]
	if !ok || entry.Strategy != "random" {
		t.Fatalf("settings.ComboStrategies[My Combo] = %+v (present=%v), want strategy random", entry, ok)
	}
}
