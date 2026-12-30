package dashboard

import (
	"net/http"
	"strings"
	"testing"
)

// TestImportApiKeyNoteRoundTrips pins the note on POST /api/keys/import
// (issue #2626): a note written on one instance survives the export/import
// move to the next one instead of being dropped at the door. The response
// echoes the stored note, GET /api/keys serves it, and a replay of the same
// body — the idempotent retry a scripted importer makes — leaves it alone.
func TestImportApiKeyNoteRoundTrips(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	id := "550e8400-e29b-41d4-a716-446655440111"
	body := map[string]any{
		"id":   id,
		"key":  importHandlerKey,
		"name": "Imported",
		"note": "runs the nightly billing batch",
	}

	rec := postImport(t, router, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import with note = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	created := decodeImport(t, rec)
	if got, _ := created["note"].(string); got != "runs the nightly billing batch" {
		t.Errorf("imported note = %q, want %q", got, "runs the nightly billing batch")
	}

	// The list serves the note, which is what the dashboard renders.
	row := listKeys(t, router)
	if got, _ := row["note"].(string); got != "runs the nightly billing batch" {
		t.Errorf("listed note = %q, want %q", got, "runs the nightly billing batch")
	}

	// A replay is the idempotent retry, so it must not rewrite the note.
	rec = postImport(t, router, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("replay = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row = listKeys(t, router)
	if got, _ := row["note"].(string); got != "runs the nightly billing batch" {
		t.Errorf("replayed note = %q, want it left alone", got)
	}
}

// TestImportApiKeyNoteIsBounded keeps the note on the same 400 contract as
// the name: an oversized note is refused rather than silently truncated,
// because a truncated annotation reads as the operator's own words.
func TestImportApiKeyNoteIsBounded(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	rec := postImport(t, router, map[string]any{
		"id":   "550e8400-e29b-41d4-a716-446655440112",
		"key":  importHandlerKey,
		"name": "Imported",
		"note": strings.Repeat("a", maxAPIKeyNoteLen+1),
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized note = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// TestApiKeyNoteSurvivesExportAndRestore is the round trip the issue names:
// a note written on this instance travels through the database export and the
// matching restore, so a key moved between instances keeps its annotation.
func TestApiKeyNoteSurvivesExportAndRestore(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	id, _ := createTestKey(t, router, "Noted")
	rec := putKeyNote(t, router, id, map[string]any{"note": "billing for team beta"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT note = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	payload := exportDatabaseRequest(t, repo, "?scope=apiKeys")
	keys, _ := payload["apiKeys"].([]any)
	var exported map[string]any
	for _, item := range keys {
		if row, ok := item.(map[string]any); ok && row["id"] == id {
			exported = row
		}
	}
	if exported == nil {
		t.Fatalf("exported payload carries no row for %s: %v", id, payload["apiKeys"])
	}
	if got, _ := exported["note"].(string); got != "billing for team beta" {
		t.Fatalf("exported note = %q, want %q", got, "billing for team beta")
	}

	importRec := importDatabasePayload(t, repo, payload)
	if importRec.Code != http.StatusOK {
		t.Fatalf("restore = %d, want 200: %s", importRec.Code, importRec.Body.String())
	}
	row := listKeys(t, router)
	if got, _ := row["note"].(string); got != "billing for team beta" {
		t.Errorf("restored note = %q, want %q", got, "billing for team beta")
	}
}
