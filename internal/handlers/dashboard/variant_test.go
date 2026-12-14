package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// A variant is created, edited and deleted through its own endpoints, and
// every write keeps the generated single-member combo in sync.
func TestVariantEndpointsKeepComboSynced(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	rec := postJSON(t, router, "/api/variants", map[string]any{
		"name":   "gpt4o-artful",
		"model":  "openai/gpt-4o",
		"prompt": "VARIANT PROMPT",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create variant expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	combo := mustCombo(t, repo, variantComboID(t, repo, "gpt4o-artful"))
	if combo == nil || combo.Name != "gpt4o-artful" {
		t.Fatalf("create did not generate the combo: %+v", combo)
	}
	if combo.Kind == nil || *combo.Kind != "variant" {
		t.Fatalf("generated combo kind = %v, want variant", combo.Kind)
	}
	members, err := comboModels(combo.Models)
	if err != nil {
		t.Fatalf("comboModels: %v", err)
	}
	if len(members) != 1 || members[0] != "openai/gpt-4o" {
		t.Fatalf("generated combo members = %v, want [openai/gpt-4o]", members)
	}

	// Re-backing rewrites the single member.
	rec = putJSON(t, router, "/api/variants/gpt4o-artful", map[string]any{
		"model": "openai/gpt-4o-mini",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("rebind expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	members, err = comboModels(mustCombo(t, repo, variantComboID(t, repo, "gpt4o-artful")).Models)
	if err != nil {
		t.Fatalf("comboModels after rebind: %v", err)
	}
	if len(members) != 1 || members[0] != "openai/gpt-4o-mini" {
		t.Fatalf("rebound members = %v, want [openai/gpt-4o-mini]", members)
	}

	// Renaming moves the combo name with it.
	rec = putJSON(t, router, "/api/variants/gpt4o-artful", map[string]any{
		"name": "gpt4o-vivid",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("rename expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if combo, _ := repo.GetComboByName("gpt4o-vivid"); combo == nil {
		t.Fatal("rename did not move the combo")
	}
	if combo, _ := repo.GetComboByName("gpt4o-artful"); combo != nil {
		t.Fatal("old combo name survived the rename")
	}

	// Deleting the variant deletes its combo with it.
	req := httptest.NewRequest(http.MethodDelete, "/api/variants/gpt4o-vivid", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if combo, _ := repo.GetComboByName("gpt4o-vivid"); combo != nil {
		t.Fatalf("combo survived the variant delete: %+v", combo)
	}
}

// A variant name is a bare model address, so it takes the same collision
// guards a combo name takes: no shadowing alias, no duplicate variant.
func TestVariantEndpointValidation(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	if _, err := repo.RawDB().Exec(`INSERT INTO kv (scope, key, value) VALUES ('modelAliases', 'taken-name', 'openai/gpt-4o')`); err != nil {
		t.Fatalf("seed alias: %v", err)
	}
	if _, err := repo.RawDB().Exec(`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt)
		VALUES ('cx', 'combo-x', '', '["openai/gpt-4o"]', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	rec := postJSON(t, router, "/api/variants", map[string]any{
		"name":   "gpt4o-artful",
		"model":  "openai/gpt-4o",
		"prompt": "VARIANT PROMPT",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, router, "/api/variants", map[string]any{
		"name":   "gpt4o-artful",
		"model":  "openai/gpt-4o",
		"prompt": "OTHER",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, router, "/api/variants", map[string]any{
		"name":   "taken-name",
		"model":  "openai/gpt-4o",
		"prompt": "X",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("alias collision expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, router, "/api/variants", map[string]any{
		"name":   "combo-backed",
		"model":  "combo-x",
		"prompt": "X",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("combo backing expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, router, "/api/variants", map[string]any{
		"model":  "openai/gpt-4o",
		"prompt": "X",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing name expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, router, "/api/variants", map[string]any{
		"name":   "no-prompt",
		"model":  "openai/gpt-4o",
		"prompt": "  ",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty prompt expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Editing a name that another variant already owns is refused, and the
	// rename that follows a collision keeps both stores untouched.
	rec = postJSON(t, router, "/api/variants", map[string]any{
		"name":   "second",
		"model":  "openai/gpt-4o",
		"prompt": "Y",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("second create expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = putJSON(t, router, "/api/variants/second", map[string]any{"name": "gpt4o-artful"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("rename onto an existing variant expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	if combo, _ := repo.GetComboByName("second"); combo == nil {
		t.Fatal("refused rename must leave the combo alone")
	}

	// Deleting an unknown variant is a 404, not a silent ok.
	req := httptest.NewRequest(http.MethodDelete, "/api/variants/does-not-exist", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete unknown expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

// variantComboID resolves the generated combo's row id by its bare name.
func variantComboID(t *testing.T, repo *db.Repo, name string) string {
	t.Helper()
	combo, err := repo.GetComboByName(name)
	if err != nil {
		t.Fatalf("GetComboByName(%s): %v", name, err)
	}
	if combo == nil {
		t.Fatalf("combo %s not found", name)
	}
	return combo.ID
}
