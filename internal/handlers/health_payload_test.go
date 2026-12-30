package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
)

// The public /health answer must name the starvation it served through:
// OmniRoute's healthz contract ("HTTP 200 is not healthy; busy != ready")
// keeps the stall counters readable from the endpoint, and a probe that
// lands during a stall is the moment an operator learns it.
func TestHealthPayloadReportsStallCounters(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	r := chi.NewRouter()
	SetupServerRouter(r, db.NewRepo(database), nil)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200", rec.Code)
	}

	var payload struct {
		Status string `json:"status"`
		Stall  *struct {
			Count int   `json:"count"`
			MaxMs int64 `json:"maxMs"`
		} `json:"stall"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("GET /health body is not JSON: %v (%s)", err, rec.Body.String())
	}
	if payload.Status != "ok" {
		t.Errorf("status = %q, want ok", payload.Status)
	}
	if payload.Stall == nil {
		t.Fatalf("GET /health body carries no stall counters: %s", rec.Body.String())
	}
	if payload.Stall.Count < 0 || payload.Stall.MaxMs < 0 {
		t.Errorf("stall counters must stay non-negative, got %+v", payload.Stall)
	}
}

// The local-node health cache needs a reader, or the sweep writes numbers
// nobody can see: the monitoring endpoint is that seam (OmniRoute's
// getAllHealthStatuses), and it lives behind dashboard auth rather than on
// the public probe.
func TestDashboardHealthNodesRoute(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	r := chi.NewRouter()
	SetupDashboardRoutes(r, db.NewRepo(database), nil)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health/nodes = %d, want 200", rec.Code)
	}
	var payload struct {
		LocalNodes []map[string]any `json:"localNodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("GET /api/health/nodes body is not JSON: %v (%s)", err, rec.Body.String())
	}
}
