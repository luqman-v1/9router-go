package batches

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

func TestHandleCreateBatch_UnknownInputFile(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	body, _ := json.Marshal(map[string]any{
		"input_file_id":     "file_missing",
		"endpoint":          "/v1/chat/completions",
		"completion_window": "24h",
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/batches", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !containsString(rec.Body.String(), "Invalid file_id") {
		t.Errorf("body = %s, want an Invalid file_id error", rec.Body.String())
	}
}

func TestHandleCancelBatch_MissingBatchUsesSentinel(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	req := httptest.NewRequest(http.MethodPost, "/v1/batches/batch_missing/cancel", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}

func TestCancelBatchWrapsSentinel(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	err := repo.CancelBatch(context.Background(), "batch_missing")
	if !errors.Is(err, db.ErrBatchNotFound) {
		t.Fatalf("CancelBatch error = %v, want db.ErrBatchNotFound", err)
	}
}

func containsString(haystack, needle string) bool {
	return len(needle) == 0 || bytes.Contains([]byte(haystack), []byte(needle))
}
