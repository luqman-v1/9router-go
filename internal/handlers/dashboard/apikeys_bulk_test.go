package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// bulkDeleteKeys DELETEs a bulk body against /api/keys/bulk.
func bulkDeleteKeys(t *testing.T, router http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/keys/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// bulkDeleteResponse is the per-key result contract of DELETE /api/keys/bulk:
// successes in `deleted`, failures in `failed` — one bad id never aborts the
// rest (issue #2659, from the Pro source).
type bulkDeleteResponse struct {
	Deleted []string `json:"deleted"`
	Failed  []struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	} `json:"failed"`
}

// TestHandleBulkDeleteApiKeysPartialSuccess pins the partial-success contract:
// a batch with an unknown id in the middle still deletes the ids around it, and
// the response names the one it refused instead of failing the request.
func TestHandleBulkDeleteApiKeysPartialSuccess(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	first, _ := createTestKey(t, router, "First")
	second, _ := createTestKey(t, router, "Second")
	third, _ := createTestKey(t, router, "Survivor")

	raw, err := json.Marshal(map[string]any{"ids": []string{first, "no-such-key", second}})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	rec := bulkDeleteKeys(t, router, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk delete = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var resp bulkDeleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Deleted) != 2 || resp.Deleted[0] != first || resp.Deleted[1] != second {
		t.Errorf("deleted = %v, want [%s %s] in request order", resp.Deleted, first, second)
	}
	if len(resp.Failed) != 1 || resp.Failed[0].ID != "no-such-key" || resp.Failed[0].Error != "Key not found" {
		t.Errorf("failed = %+v, want [{id:no-such-key error:Key not found}]", resp.Failed)
	}

	// The two answered ids are gone from the store; the unselected one survives.
	for _, id := range []string{first, second} {
		row, err := repo.GetApiKeyByID(id)
		if err != nil {
			t.Fatalf("read key %s: %v", id, err)
		}
		if row != nil {
			t.Errorf("key %s survived the bulk delete", id)
		}
	}
	if row, err := repo.GetApiKeyByID(third); err != nil || row == nil {
		t.Errorf("unselected key %s must survive (row=%v err=%v)", third, row, err)
	}
}

// An empty or missing ids list is a 400, never a silent no-op: a caller whose
// body was malformed must learn it, or a client bug reads as a successful
// delete of nothing.
func TestHandleBulkDeleteApiKeysRequiresIDs(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	for name, body := range map[string]string{
		"missing ids":  `{}`,
		"empty ids":    `{"ids":[]}`,
		"invalid json": `{"ids":`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := bulkDeleteKeys(t, router, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d, want 400: %s", name, rec.Code, rec.Body.String())
			}
		})
	}
}

// Past the per-request cap the batch is refused up front with the limit named —
// partial success covers per-key outcomes, not a body the endpoint is not
// willing to process. At the cap the request is accepted and every unknown id
// is reported per-key.
func TestHandleBulkDeleteApiKeysCapsAt50(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	ids := make([]string, 0, 51)
	for i := 0; i < 51; i++ {
		ids = append(ids, fmt.Sprintf("id-%02d", i))
	}

	raw, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	rec := bulkDeleteKeys(t, router, string(raw))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("51 ids = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "50") {
		t.Errorf("the 400 must name the limit, got: %s", rec.Body.String())
	}

	raw, err = json.Marshal(map[string]any{"ids": ids[:50]})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	rec = bulkDeleteKeys(t, router, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("50 ids = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp bulkDeleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Deleted) != 0 || len(resp.Failed) != 50 {
		t.Errorf("deleted=%d failed=%d, want 0 deleted and 50 per-key failures", len(resp.Deleted), len(resp.Failed))
	}
}
