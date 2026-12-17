package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Persistence for the background job registry (issue #2708, OmniRoute
// src/lib/db/jobRegistryDb.ts): the `jobs` descriptor rows and the `job_runs`
// history. All statements are portable SQL — no INSERT OR IGNORE, no
// datetime('now'), timestamps computed in Go — so the same code runs on
// SQLite and PostgreSQL.

const jobRowColumns = `id, type, cron, interval_ms, enabled, env_flag, config, created_at, updated_at`
const jobRunRowColumns = `id, job_id, started_at, finished_at, status, error_message, records_affected, duration_ms`

// JobRow is one persisted job descriptor. Nullable columns carry the same
// null semantics as upstream: cron is NULL for interval jobs, interval_ms is
// NULL for cron jobs, env_flag is NULL when the job has no env gate.
type JobRow struct {
	ID         string
	Type       string
	Cron       *string
	IntervalMs *int
	Enabled    bool
	EnvFlag    *string
	Config     string
	CreatedAt  string
	UpdatedAt  string
}

// JobRunRow is one recorded execution.
type JobRunRow struct {
	ID              int64
	JobID           string
	StartedAt       string
	FinishedAt      *string
	Status          string
	ErrorMessage    *string
	RecordsAffected int
	DurationMs      *int64
}

func scanJobRow(s interface{ Scan(...any) error }) (*JobRow, error) {
	var j JobRow
	if err := s.Scan(&j.ID, &j.Type, &j.Cron, &j.IntervalMs, &j.Enabled, &j.EnvFlag, &j.Config, &j.CreatedAt, &j.UpdatedAt); err != nil {
		return nil, err
	}
	return &j, nil
}

func scanJobRunRow(s interface{ Scan(...any) error }) (*JobRunRow, error) {
	var run JobRunRow
	if err := s.Scan(&run.ID, &run.JobID, &run.StartedAt, &run.FinishedAt, &run.Status, &run.ErrorMessage, &run.RecordsAffected, &run.DurationMs); err != nil {
		return nil, err
	}
	return &run, nil
}

// UpsertJob registers a job idempotently: the scheduling fields refresh on
// every registration, but `enabled` (the operator's toggle) and `created_at`
// are never overwritten — the same column-level upsert upstream's upsertJob
// runs.
func (r *Repo) UpsertJob(ctx context.Context, j JobRow) error {
	if j.Config == "" {
		j.Config = "{}"
	}
	if j.CreatedAt == "" {
		j.CreatedAt = time.Now().UTC().Format(time.RFC3339)
		j.UpdatedAt = j.CreatedAt
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO jobs (id, type, cron, interval_ms, enabled, env_flag, config, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  type = excluded.type,
  cron = excluded.cron,
  interval_ms = excluded.interval_ms,
  env_flag = excluded.env_flag,
  config = excluded.config,
  updated_at = excluded.updated_at`,
		j.ID, j.Type, j.Cron, j.IntervalMs, j.Enabled, j.EnvFlag, j.Config, j.CreatedAt, j.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("upsert job %s: %w", j.ID, err)
	}
	return nil
}

// UpdateJobEnabled persists the operator's enable toggle. It is the only
// writer of that column besides the first registration seed.
func (r *Repo) UpdateJobEnabled(ctx context.Context, id string, enabled bool) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE jobs SET enabled = ?, updated_at = ? WHERE id = ?`,
		enabled, time.Now().UTC().Format(time.RFC3339), id,
	)
	if err != nil {
		return fmt.Errorf("update job %s enabled: %w", id, err)
	}
	return nil
}

// GetJob reads one job descriptor, nil when the id is unknown.
func (r *Repo) GetJob(ctx context.Context, id string) (*JobRow, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+jobRowColumns+` FROM jobs WHERE id = ?`, id,
	)
	j, err := scanJobRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get job %s: %w", id, err)
	}
	return j, nil
}

// ListJobs returns every registered job ordered by id.
func (r *Repo) ListJobs(ctx context.Context) ([]JobRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+jobRowColumns+` FROM jobs ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []JobRow{}
	for rows.Next() {
		j, err := scanJobRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan job: %w", err)
		}
		out = append(out, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	return out, nil
}

// RecordJobRun inserts one completed run. The id is assigned by the store;
// finished_at is NULL only for status='running' rows, which this registry
// never writes (runs are recorded once, completed).
func (r *Repo) RecordJobRun(ctx context.Context, run JobRunRow) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO job_runs (job_id, started_at, finished_at, status, error_message, records_affected, duration_ms, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		run.JobID, run.StartedAt, run.FinishedAt, run.Status, run.ErrorMessage, run.RecordsAffected, run.DurationMs, run.StartedAt,
	)
	if err != nil {
		return fmt.Errorf("record run for %s: %w", run.JobID, err)
	}
	return nil
}

// LatestJobRun returns the most recent run for a job, nil when the job has
// never run — the DTO maps that to lastRun: null.
func (r *Repo) LatestJobRun(ctx context.Context, jobID string) (*JobRunRow, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+jobRunRowColumns+` FROM job_runs WHERE job_id = ? ORDER BY started_at DESC, id DESC LIMIT 1`,
		jobID,
	)
	run, err := scanJobRunRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("latest run for %s: %w", jobID, err)
	}
	return run, nil
}

// PruneJobRuns keeps the most recent maxRuns rows per job AND anything
// younger than olderThan: a run is deleted only when it is outside both, so
// a job that runs rarely keeps its full history.
func (r *Repo) PruneJobRuns(ctx context.Context, jobID string, maxRuns int, olderThan time.Time) error {
	threshold := olderThan.UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx, `
DELETE FROM job_runs
 WHERE job_id = ?
   AND id NOT IN (
     SELECT id FROM job_runs WHERE job_id = ? ORDER BY started_at DESC LIMIT ?
   )
   AND started_at < ?`,
		jobID, jobID, maxRuns, threshold,
	)
	if err != nil {
		return fmt.Errorf("prune runs for %s: %w", jobID, err)
	}
	return nil
}
