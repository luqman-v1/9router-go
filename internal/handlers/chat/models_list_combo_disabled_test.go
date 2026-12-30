package chat

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// TestHandleModels_DisabledCombo pins that a combo switched off on the Models
// page actually leaves /v1/models. The page writes combo names to the
// disabledModels bucket named CombosModelBucket, so the listing has to honour
// that bucket before it appends the combo.
func TestHandleModels_DisabledCombo(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM kv WHERE scope = 'disabledModels'`); err != nil {
		t.Fatalf("clear disabledModels: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES
		 ('combo-keep', 'combo-keep', NULL, '["ds/deepseek-chat"]', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z'),
		 ('combo-hide', 'combo-hide', 'llm', '["ds/deepseek-reasoner"]', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed combos: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('disabledModels', 'combos', '["combo-hide"]')`,
	); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	handler.HandleModels(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"id":"combo-keep"`) {
		t.Errorf("combo-keep must stay published, got: %s", body)
	}
	if strings.Contains(body, `"id":"combo-hide"`) {
		t.Errorf("combo-hide must leave /v1/models once disabled, got: %s", body)
	}
}
