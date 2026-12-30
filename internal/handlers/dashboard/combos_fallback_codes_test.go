package dashboard

import (
	"context"
	"net/http"
	"testing"
)

// TestComboFallbackCodesAPI pins the dashboard write path for the per-combo
// fallback trigger override (issue #2690): create stores the validated list,
// update replaces it, an absent field preserves it, an empty list clears it,
// and a code outside the HTTP range is refused before anything is written.
func TestComboFallbackCodesAPI(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	rec := postJSON(t, router, "/api/combos", map[string]any{
		"id":                  "c-fb-api",
		"name":                "c-fb-api",
		"models":              []string{"openai/gpt-4o"},
		"strategy":            "fallback",
		"fallbackStatusCodes": []int{400, 429},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create with codes: status = %d: %s", rec.Code, rec.Body.String())
	}
	if raw, err := repo.ComboFallbackStatusCodesByName(context.Background(), "c-fb-api"); err != nil || raw != "[400,429]" {
		t.Fatalf("stored override = %q, err %v; want [400,429]", raw, err)
	}

	// An update without the field preserves the stored override.
	rec = putJSON(t, router, "/api/combos/c-fb-api", map[string]any{
		"name": "c-fb-api",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update without field: status = %d: %s", rec.Code, rec.Body.String())
	}
	if raw, _ := repo.ComboFallbackStatusCodesByName(context.Background(), "c-fb-api"); raw != "[400,429]" {
		t.Fatalf("override after fieldless update = %q; want [400,429]", raw)
	}

	// An explicit empty list clears it.
	rec = putJSON(t, router, "/api/combos/c-fb-api", map[string]any{
		"name":                "c-fb-api",
		"fallbackStatusCodes": []int{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update with empty list: status = %d: %s", rec.Code, rec.Body.String())
	}
	if raw, _ := repo.ComboFallbackStatusCodesByName(context.Background(), "c-fb-api"); raw != "" {
		t.Fatalf("override after empty-list update = %q; want \"\"", raw)
	}

	// A code outside the HTTP status range is refused.
	rec = postJSON(t, router, "/api/combos", map[string]any{
		"id":                  "c-fb-bad",
		"name":                "c-fb-bad",
		"models":              []string{"openai/gpt-4o"},
		"strategy":            "fallback",
		"fallbackStatusCodes": []int{99},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create with code 99: status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if combo, _ := repo.GetComboById("c-fb-bad"); combo != nil {
		t.Fatal("combo with invalid code was written")
	}
}
