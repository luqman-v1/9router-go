package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// newReorderTestRouter mounts only the reorder handler so the test targets the
// exact route/behavior without dragging in the full dashboard route table.
func newReorderTestRouter(h *DashboardHandler) chi.Router {
	r := chi.NewRouter()
	r.Post("/api/connections/{id}/reorder", h.HandleReorderConnection)
	return r
}

// TestHandleReorderConnection_NoPanicOnReorderError covers the blocking bug:
// the failure branch once called err.Error() on a nil err (err was reassigned
// by the successful lookup), which panicked for any reorder failure such as an
// unknown target peer. It must instead return a JSON error response.
func TestHandleReorderConnection_NoPanicOnReorderError(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := newReorderTestRouter(NewDashboardHandler(repo))

	// Seed two connections in the same provider.
	if err := repo.CreateProviderConnection(context.Background(), "conn-a", "deepseek", "apikey", "a", "sk-a"); err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if err := repo.CreateProviderConnection(context.Background(), "conn-b", "deepseek", "apikey", "b", "sk-b"); err != nil {
		t.Fatalf("seed b: %v", err)
	}

	// targetId that is not in the pool -> ReorderProviderConnectionsBetween
	// returns an error; the handler must respond with JSON, not panic.
	req := httptest.NewRequest(http.MethodPost, "/api/connections/conn-a/reorder",
		bytes.NewReader([]byte(`{"direction":"up","targetId":"does-not-exist"}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// A panic would fail this test anyway; assert we got a JSON error body.
	if rec.Code < 400 || rec.Code >= 600 {
		t.Fatalf("expected 4xx/5xx for unknown target, got %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("error")) {
		t.Errorf("expected a JSON error body, got %s", rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, rec.Body.String())
	}
}

// TestHandleReorderConnection_WrongProviderTarget ensures a target that exists
// but belongs to another provider is rejected as an error (not a partial swap),
// again without panicking.
func TestHandleReorderConnection_WrongProviderTarget(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := newReorderTestRouter(NewDashboardHandler(repo))

	if err := repo.CreateProviderConnection(context.Background(), "conn-a", "deepseek", "apikey", "a", "sk-a"); err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if err := repo.CreateProviderConnection(context.Background(), "conn-x", "openai", "apikey", "x", "sk-x"); err != nil {
		t.Fatalf("seed x: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/connections/conn-a/reorder",
		bytes.NewReader([]byte(`{"direction":"up","targetId":"conn-x"}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code < 400 || rec.Code >= 600 {
		t.Fatalf("expected 4xx/5xx for cross-provider target, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, rec.Body.String())
	}
}

// TestHandleReorderConnection_InvalidDirectionRejected ensures the strict
// boundary: an explicit garbage direction is rejected with 400 even when
// targetId is present (previously the default branch only rejected when
// targetId was empty, so {"direction":"sideways","targetId":"x"} slipped
// through).
func TestHandleReorderConnection_InvalidDirectionRejected(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := newReorderTestRouter(NewDashboardHandler(repo))

	if err := repo.CreateProviderConnection(context.Background(), "conn-a", "deepseek", "apikey", "a", "sk-a"); err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if err := repo.CreateProviderConnection(context.Background(), "conn-b", "deepseek", "apikey", "b", "sk-b"); err != nil {
		t.Fatalf("seed b: %v", err)
	}

	cases := map[string]string{
		"garbage direction with target": `{"direction":"sideways","targetId":"conn-b"}`,
		"garbage direction only":        `{"direction":"sideways"}`,
		"unknown direction token":       `{"direction":"sideways","targetId":""}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/connections/conn-a/reorder",
				bytes.NewReader([]byte(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d: %s", body, rec.Code, rec.Body.String())
			}
		})
	}
}
