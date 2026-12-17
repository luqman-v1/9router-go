package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
)

// jobsFixtureTables creates the two registry tables the handler reads. The
// statements are the fixture-local copy of the jobRegistryTables declarations,
// the same way setupTestDB carries fixture-local copies of the core tables.
func jobsFixtureTables(t *testing.T, repo *db.Repo) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS jobs (
			id TEXT PRIMARY KEY,
			type TEXT NOT NULL DEFAULT 'interval',
			cron TEXT,
			interval_ms INTEGER,
			enabled INTEGER NOT NULL DEFAULT 1,
			env_flag TEXT,
			config TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS job_runs (
			id INTEGER PRIMARY KEY,
			job_id TEXT NOT NULL,
			started_at TEXT NOT NULL,
			finished_at TEXT,
			status TEXT NOT NULL DEFAULT 'running',
			error_message TEXT,
			records_affected INTEGER DEFAULT 0,
			duration_ms INTEGER,
			created_at TEXT NOT NULL
		)`,
	} {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("fixture table: %v", err)
		}
	}
}

// TestJobsRouteAnswersDataEnvelope pins the route itself: GET /api/jobs is
// registered on the dashboard router and answers the { data: [...] } envelope
// even with no jobs registered — an empty registry is `[]`, never null.
func TestJobsRouteAnswersDataEnvelope(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	jobsFixtureTables(t, repo)

	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs = %d, want 200 (route registered)", rec.Code)
	}
	var body struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response body is not a { data: [...] } envelope: %v\n%s", err, rec.Body.String())
	}
	if body.Data == nil {
		t.Fatalf("data = null, want []: %s", rec.Body.String())
	}
	if len(body.Data) != 0 {
		t.Fatalf("data = %s, want an empty list", rec.Body.String())
	}
}

// TestJobsHandlerContract pins the OmniRoute /api/jobs DTO whitelist: every
// job carries the descriptor fields plus lastRun, which is null before the
// first run and the latest recorded run afterwards.
func TestJobsHandlerContract(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	jobsFixtureTables(t, repo)
	ctx := context.Background()

	interval := 3600000
	if err := repo.UpsertJob(ctx, db.JobRow{ID: "auto_backup", Type: "interval", IntervalMs: &interval, Enabled: true, Config: "{}", CreatedAt: "2026-03-15T09:00:00Z", UpdatedAt: "2026-03-15T09:00:00Z"}); err != nil {
		t.Fatalf("seed job: %v", err)
	}

	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs = %d, want 200", rec.Code)
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if len(body.Data) != 1 {
		t.Fatalf("data = %s, want exactly one job", rec.Body.String())
	}
	job := body.Data[0]
	for _, field := range []string{"id", "type", "cron", "intervalMs", "enabled", "envFlag", "config", "createdAt", "updatedAt", "lastRun"} {
		if _, ok := job[field]; !ok {
			t.Errorf("job DTO is missing %q (whitelist contract): %s", field, rec.Body.String())
		}
	}
	if job["lastRun"] != nil {
		t.Errorf("lastRun before the first run = %v, want null", job["lastRun"])
	}
	if job["intervalMs"] != float64(interval) {
		t.Errorf("intervalMs = %v, want %d", job["intervalMs"], interval)
	}

	fin := "2026-03-15T09:30:05Z"
	dur := int64(5000)
	if err := repo.RecordJobRun(ctx, db.JobRunRow{JobID: "auto_backup", StartedAt: "2026-03-15T09:30:00Z", FinishedAt: &fin, Status: "success", RecordsAffected: 1, DurationMs: &dur}); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	run, ok := body.Data[0]["lastRun"].(map[string]any)
	if !ok {
		t.Fatalf("lastRun after the first run = %v, want a run object: %s", body.Data[0]["lastRun"], rec.Body.String())
	}
	if run["status"] != "success" || run["startedAt"] != "2026-03-15T09:30:00Z" {
		t.Errorf("lastRun = %v, want the recorded success run", run)
	}
}
