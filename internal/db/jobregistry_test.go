package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The jobs/job_runs persistence layer must be portable SQL (both engines) and
// preserve the operator's enabled toggle and the original createdAt across
// re-registration, the way OmniRoute's upsertJob does.

func setupJobStoreDB(t *testing.T) *Repo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, err := OpenDatabase(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	return NewRepo(database)
}

func TestJobUpsertPreservesEnabledAndCreatedAt(t *testing.T) {
	repo := setupJobStoreDB(t)
	ctx := context.Background()

	cron := "0 7 * * *"
	first := JobRow{ID: "warmup", Type: "cron", Cron: &cron, Enabled: true, Config: "{}", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"}
	if err := repo.UpsertJob(ctx, first); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// A second boot re-registers the job: scheduling fields refresh, but the
	// operator's enabled toggle and the original createdAt survive.
	updated := JobRow{ID: "warmup", Type: "cron", Cron: &cron, Enabled: true, Config: `{"timezone":"UTC"}`, CreatedAt: "2099-01-01T00:00:00Z", UpdatedAt: "2026-03-15T09:00:00Z"}
	if err := repo.UpsertJob(ctx, updated); err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	got, err := repo.GetJob(ctx, "warmup")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatal("job row missing after upsert")
	}
	if !got.Enabled {
		t.Errorf("enabled = false, want true (first register seeds enabled)")
	}
	if got.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("createdAt = %q, want the original", got.CreatedAt)
	}
	if got.Config != `{"timezone":"UTC"}` {
		t.Errorf("config = %q, want the refreshed value", got.Config)
	}
	if got.UpdatedAt != "2026-03-15T09:00:00Z" {
		t.Errorf("updatedAt = %q, want the refreshed value", got.UpdatedAt)
	}
}

func TestJobUpsertDisabledStaysDisabled(t *testing.T) {
	repo := setupJobStoreDB(t)
	ctx := context.Background()
	interval := 60000
	if err := repo.UpsertJob(ctx, JobRow{ID: "sweep", Type: "interval", IntervalMs: &interval, Enabled: true, Config: "{}", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := repo.UpdateJobEnabled(ctx, "sweep", false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	// Re-register after the operator disabled it: enabled stays false.
	if err := repo.UpsertJob(ctx, JobRow{ID: "sweep", Type: "interval", IntervalMs: &interval, Enabled: true, Config: "{}", CreatedAt: "2099-01-01T00:00:00Z", UpdatedAt: "2026-03-15T09:00:00Z"}); err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	got, _ := repo.GetJob(ctx, "sweep")
	if got == nil || got.Enabled {
		t.Fatalf("enabled = %+v, want false after the operator toggle", got)
	}
}

func TestJobRunsRecordLatestAndPrune(t *testing.T) {
	repo := setupJobStoreDB(t)
	ctx := context.Background()

	fin := "2026-03-15T09:00:05Z"
	dur := int64(5000)
	if err := repo.RecordJobRun(ctx, JobRunRow{JobID: "sweep", StartedAt: "2026-03-15T09:00:00Z", FinishedAt: &fin, Status: "success", RecordsAffected: 2, DurationMs: &dur}); err != nil {
		t.Fatalf("record: %v", err)
	}
	failFin := "2026-03-15T09:10:02Z"
	failMsg := "upstream refused"
	if err := repo.RecordJobRun(ctx, JobRunRow{JobID: "sweep", StartedAt: "2026-03-15T09:10:00Z", FinishedAt: &failFin, Status: "failure", ErrorMessage: &failMsg, DurationMs: &dur}); err != nil {
		t.Fatalf("record 2: %v", err)
	}

	latest, err := repo.LatestJobRun(ctx, "sweep")
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if latest == nil || latest.Status != "failure" || latest.ErrorMessage == nil || *latest.ErrorMessage != failMsg {
		t.Fatalf("latest run = %+v, want the failure row", latest)
	}
	if latest.ID == 0 {
		t.Errorf("run id must be assigned by the store, got 0")
	}

	// A job with no runs reads as nil — the DTO maps that to lastRun: null.
	none, err := repo.LatestJobRun(ctx, "never_ran")
	if err != nil {
		t.Fatalf("latest for unknown job: %v", err)
	}
	if none != nil {
		t.Fatalf("latest for a job with no runs = %+v, want nil", none)
	}

	// Prune keeps the most recent maxRuns rows per job.
	for i := 0; i < 150; i++ {
		started := time.Date(2026, 3, 1, 0, i%60, 0, 0, time.UTC).Format(time.RFC3339)
		if err := repo.RecordJobRun(ctx, JobRunRow{JobID: "noisy", StartedAt: started, FinishedAt: &started, Status: "success"}); err != nil {
			t.Fatalf("record noisy %d: %v", i, err)
		}
	}
	if err := repo.PruneJobRuns(ctx, "noisy", 100, time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(1) FROM job_runs WHERE job_id = 'noisy'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 100 {
		t.Fatalf("runs kept after prune = %d, want 100", count)
	}
	// Pruning one job leaves the other's history untouched.
	latest, _ = repo.LatestJobRun(ctx, "sweep")
	if latest == nil {
		t.Fatal("pruning 'noisy' deleted 'sweep' runs")
	}
}
