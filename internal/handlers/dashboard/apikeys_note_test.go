package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// putKeyNote PUTs a partial update body against /api/keys/{id}.
func putKeyNote(t *testing.T, router http.Handler, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/keys/"+id, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestHandleUpdateApiKeyNoteRoundTrips pins the note field of
// PUT /api/keys/{id} (issue #2318): an operator can annotate a key without
// recreating it, an omitted note leaves the stored one alone, an empty note
// clears it, and the field is bounded like name.
func TestHandleUpdateApiKeyNoteRoundTrips(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	id, _ := createTestKey(t, router, "CI Key")

	rec := putKeyNote(t, router, id, map[string]any{"note": "for the ci pipeline"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT note = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row := listKeys(t, router)
	if got, _ := row["note"].(string); got != "for the ci pipeline" {
		t.Fatalf("stored note = %q, want %q", got, "for the ci pipeline")
	}

	// An omitted field is left alone.
	rec = putKeyNote(t, router, id, map[string]any{"name": "Renamed"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT name = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row = listKeys(t, router)
	if got, _ := row["note"].(string); got != "for the ci pipeline" {
		t.Fatalf("omitted note must not clear the stored one, got %q", got)
	}

	// An empty note is a deliberate clear.
	rec = putKeyNote(t, router, id, map[string]any{"note": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT empty note = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row = listKeys(t, router)
	if got, _ := row["note"].(string); got != "" {
		t.Fatalf("empty note must clear the stored one, got %q", got)
	}
}

func TestHandleUpdateApiKeyNoteIsCapped(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	id, _ := createTestKey(t, router, "CI Key")

	rec := putKeyNote(t, router, id, map[string]any{"note": strings.Repeat("a", maxAPIKeyNoteLen+1)})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized note = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleUpdateApiKeyNoteUnknownID(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	rec := putKeyNote(t, router, "no-such-key", map[string]any{"note": "x"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
