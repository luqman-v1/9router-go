package media

import (
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// The combo lane must dispatch the same dedicated uc-web image lane as the
// direct lane, not fall through to the generic forwarder that cannot reach it.
func TestHandleImagesComboDispatchesUcWebLane(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS combos (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		kind TEXT,
		models TEXT NOT NULL,
		strategy TEXT DEFAULT 'fallback',
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL,
		matchRules TEXT DEFAULT '',
		customPrompt TEXT DEFAULT ''
	)`); err != nil {
		t.Fatalf("create combos table: %v", err)
	}

	repo := db.NewRepo(database)
	if err := repo.CreateCombo("uc-combo", "uc-combo", "image", `["uc-web/not-a-model"]`, "fallback", ""); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"uc-combo","prompt":"a cat"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleImages(rec, req)

	if !strings.Contains(rec.Body.String(), "Unknown UC image model") {
		t.Fatalf("status = %d, want the uc-web lane to answer; got: %s", rec.Code, rec.Body.String())
	}
}
