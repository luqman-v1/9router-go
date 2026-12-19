package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
)

// Model intelligence endpoints (issue #2678). This file names no new
// package symbols: the table is created with the same DDL the schema
// declarations carry, so the whole file compiles on a pristine base tree
// and fails there with the honest behavioural red — the routes do not
// exist yet, and the sync/override calls answer 404.

func intelFixtureTables(t *testing.T, repo *db.Repo) {
	t.Helper()
	// The fixture-local copy of the model_intelligence declarations
	// (internal/db/schema_declarations.go). PRIMARY KEY (model, source,
	// category) is the contract the endpoints upsert against.
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS model_intelligence (
			model TEXT NOT NULL,
			vendor TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL,
			rank INTEGER,
			score REAL NOT NULL,
			ci REAL,
			votes INTEGER,
			license TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL,
			synced_at TEXT NOT NULL,
			expires_at TEXT,
			PRIMARY KEY (model, source, category)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mi_model_category ON model_intelligence (model, category)`,
		`CREATE INDEX IF NOT EXISTS idx_mi_source ON model_intelligence (source)`,
	} {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("fixture table: %v", err)
		}
	}
}

func intelFixture(t *testing.T) chi.Router {
	t.Helper()
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	intelFixtureTables(t, repo)
	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))
	return router
}

func intelDo(t *testing.T, router chi.Router, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestIntelligenceSyncStatusRoute(t *testing.T) {
	router := intelFixture(t)
	rec := intelDo(t, router, http.MethodGet, "/api/intelligence/sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/intelligence/sync = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Enabled       bool     `json:"enabled"`
		IntervalMs    int      `json:"intervalMs"`
		Sources       []string `json:"sources"`
		SourcesDetail map[string]struct {
			Count int64 `json:"count"`
		} `json:"sourcesDetail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("status body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !body.Enabled {
		t.Fatalf("status = %s, want enabled:true by default", rec.Body.String())
	}
	if body.IntervalMs != 86400000 {
		t.Fatalf("intervalMs = %d, want the 86400000 daily default", body.IntervalMs)
	}
	if len(body.Sources) != 1 || body.Sources[0] != "arena_elo" {
		t.Fatalf("sources = %v, want [arena_elo]", body.Sources)
	}
	if _, ok := body.SourcesDetail["arena_elo"]; !ok {
		t.Fatalf("sourcesDetail missing arena_elo: %s", rec.Body.String())
	}
}

func TestIntelligenceOverrideSetListDeleteRoundTrip(t *testing.T) {
	router := intelFixture(t)

	rec := intelDo(t, router, http.MethodPost, "/api/intelligence/overrides",
		`{"model":"Kimi-K2.6","category":"Coding","score":5}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST override = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var setBody struct {
		Entry struct {
			Model    string  `json:"model"`
			Category string  `json:"category"`
			Score    float64 `json:"score"`
			Source   string  `json:"source"`
		} `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setBody); err != nil {
		t.Fatalf("set body unreadable: %v\n%s", err, rec.Body.String())
	}
	// The write normalizes like OmniRoute's route: lowercase model and
	// category, score clamped into [0,1].
	if setBody.Entry.Model != "kimi-k2.6" || setBody.Entry.Category != "coding" || setBody.Entry.Score != 1 {
		t.Fatalf("entry = %+v, want the normalized/clamped kimi-k2.6/coding/1", setBody.Entry)
	}
	if setBody.Entry.Source != "user_override" {
		t.Fatalf("source = %q, want user_override", setBody.Entry.Source)
	}

	rec = intelDo(t, router, http.MethodGet, "/api/intelligence/overrides", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET overrides = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var listBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("list body unreadable: %v\n%s", err, rec.Body.String())
	}
	if len(listBody.Data) != 1 {
		t.Fatalf("overrides = %s, want exactly the one row", rec.Body.String())
	}

	// Idempotent delete: the first clears, the second reports deleted=false.
	rec = intelDo(t, router, http.MethodDelete, "/api/intelligence/overrides?model=kimi-k2.6&category=coding", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE override = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var delBody struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &delBody); err != nil {
		t.Fatalf("delete body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !delBody.Deleted {
		t.Fatalf("first delete reported deleted=false: %s", rec.Body.String())
	}
	rec = intelDo(t, router, http.MethodDelete, "/api/intelligence/overrides?model=kimi-k2.6&category=coding", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second DELETE = %d, want 200", rec.Code)
	}
}

func TestIntelligenceOverrideValidation(t *testing.T) {
	router := intelFixture(t)
	// An unknown category is refused at the boundary (OmniRoute's closed set).
	rec := intelDo(t, router, http.MethodPost, "/api/intelligence/overrides",
		`{"model":"m","category":"vibes","score":0.5}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown category = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	// A missing model is refused too.
	rec = intelDo(t, router, http.MethodPost, "/api/intelligence/overrides",
		`{"category":"coding","score":0.5}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing model = %d, want 400", rec.Code)
	}
	// DELETE without model+category anywhere is 400.
	rec = intelDo(t, router, http.MethodDelete, "/api/intelligence/overrides", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bare DELETE = %d, want 400", rec.Code)
	}
}

func TestIntelligenceOverrideDeleteViaJSONBody(t *testing.T) {
	router := intelFixture(t)
	if rec := intelDo(t, router, http.MethodPost, "/api/intelligence/overrides",
		`{"model":"m-body","category":"default","score":0.5}`); rec.Code != http.StatusOK {
		t.Fatalf("POST override = %d: %s", rec.Code, rec.Body.String())
	}
	// The JSON-body form OmniRoute's route also accepts.
	rec := intelDo(t, router, http.MethodDelete, "/api/intelligence/overrides",
		`{"model":"m-body","category":"default"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE by body = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var delBody struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &delBody); err != nil {
		t.Fatalf("delete body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !delBody.Deleted {
		t.Fatalf("body-form delete reported deleted=false: %s", rec.Body.String())
	}
}

func TestIntelligenceSyncDeleteRoute(t *testing.T) {
	router := intelFixture(t)
	rec := intelDo(t, router, http.MethodDelete, "/api/intelligence/sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/intelligence/sync = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !body.Success {
		t.Fatalf("clear = %s, want success", rec.Body.String())
	}
}
