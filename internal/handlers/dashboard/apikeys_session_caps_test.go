package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The per-session cap fields (#2721) ride PUT /api/keys/{id} like every other
// governance column: an omitted field keeps what is stored, an explicit
// 0/false clears the axis, and a negative value is refused.

func putSessionCaps(t *testing.T, router http.Handler, id string, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPut, "/api/keys/"+id, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func sessionCapsFromList(t *testing.T, router http.Handler) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list keys: status %d: %s", rec.Code, rec.Body.String())
	}
	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal keys: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected 1 key, got %d", len(listed))
	}
	return listed[0]
}

// TestUpdateApiKeyAcceptsSessionCaps proves the operator can set the
// per-session budget, the iteration ceiling and the require-session-id
// toggle from the policy API, and read them back off the listing.
func TestUpdateApiKeyAcceptsSessionCaps(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)
	id, _ := createTestKey(t, router, "Capped")

	if rec := putSessionCaps(t, router, id, map[string]any{
		"maxBudgetPerSession": 2_500_000,
		"maxIterations":       200,
		"requireSessionID":    true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("update = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row := sessionCapsFromList(t, router)
	if got := row["maxBudgetPerSession"]; intFromJSON(got) != 2_500_000 {
		t.Errorf("maxBudgetPerSession = %v, want 2500000", got)
	}
	if got := intFromJSON(row["maxIterations"]); got != 200 {
		t.Errorf("maxIterations = %d, want 200", got)
	}
	if got, _ := row["requireSessionID"].(bool); !got {
		t.Errorf("requireSessionID = %v, want true", row["requireSessionID"])
	}

	// A partial update leaves the stored caps alone.
	if rec := putSessionCaps(t, router, id, map[string]any{"name": "Renamed"}); rec.Code != http.StatusOK {
		t.Fatalf("partial update = %d, want 200", rec.Code)
	}
	row = sessionCapsFromList(t, router)
	if got := intFromJSON(row["maxIterations"]); got != 200 {
		t.Errorf("maxIterations after partial update = %d, want 200 (omitted keeps stored)", got)
	}

	// An explicit zero clears the axis; a negative value is refused.
	if rec := putSessionCaps(t, router, id, map[string]any{"maxBudgetPerSession": 0}); rec.Code != http.StatusOK {
		t.Fatalf("clear update = %d, want 200", rec.Code)
	}
	row = sessionCapsFromList(t, router)
	if got := intFromJSON(row["maxBudgetPerSession"]); got != 0 {
		t.Errorf("maxBudgetPerSession after clear = %d, want 0", got)
	}
	if rec := putSessionCaps(t, router, id, map[string]any{"maxIterations": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative maxIterations = %d, want 400", rec.Code)
	}
}
