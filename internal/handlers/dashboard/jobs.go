package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/modelintel"
	"9router/proxy/internal/schedule"
)

// ModelIntelSyncJobID is the background job registry id of the Arena ELO
// model intelligence sync (issue #2678).
const ModelIntelSyncJobID = "model_intelligence_sync"

// Background job registry (issue #2708, OmniRoute src/app/api/jobs/route.ts):
// the registry runs every registered periodic job on one tick and records
// each run in job_runs; this file is the read side (GET /api/jobs), the
// adapter that lets the in-memory registry persist through *db.Repo, and the
// boot wiring that registers the first job (the daily auto-backup).

// HandleGetJobs handles GET /api/jobs: every registered job with its last
// run. The DTO is a whitelist — no handler, no timer — so a job row serializes
// its descriptor fields plus lastRun, which is null before the first run.
func (h *DashboardHandler) HandleGetJobs(w http.ResponseWriter, r *http.Request) {
	rows, err := h.Repo.ListJobs(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	data := make([]jobsEntry, 0, len(rows))
	for _, row := range rows {
		entry := jobsEntry{JobRecord: jobRecordOf(row)}
		run, err := h.Repo.LatestJobRun(r.Context(), row.ID)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if run != nil {
			lastRun := jobRunOf(*run)
			entry.LastRun = &lastRun
		}
		data = append(data, entry)
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

// jobsEntry is one element of the { data: [...] } response: the descriptor
// fields flattened, lastRun alongside.
type jobsEntry struct {
	schedule.JobRecord
	LastRun *schedule.JobRun `json:"lastRun"`
}

func jobRecordOf(row db.JobRow) schedule.JobRecord {
	return schedule.JobRecord{
		ID: row.ID, Type: row.Type, Cron: row.Cron, IntervalMs: row.IntervalMs,
		Enabled: row.Enabled, EnvFlag: row.EnvFlag,
		Config: jsonRaw(row.Config), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func jobRunOf(run db.JobRunRow) schedule.JobRun {
	return schedule.JobRun{
		ID: run.ID, JobID: run.JobID, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
		Status: run.Status, ErrorMessage: run.ErrorMessage, RecordsAffected: run.RecordsAffected,
		DurationMs: run.DurationMs,
	}
}

// jsonRaw keeps an empty config column marshalable: an empty raw message
// would render an invalid JSON document.
func jsonRaw(config string) json.RawMessage {
	if config == "" {
		return json.RawMessage("{}")
	}
	return json.RawMessage(config)
}

// repoJobs adapts *db.Repo to schedule.JobStore, so the registry stays
// database-free (the same dependency direction scheduler.go keeps).
type repoJobs struct {
	repo *db.Repo
}

func (s repoJobs) UpsertJob(ctx context.Context, rec schedule.JobRecord) error {
	return s.repo.UpsertJob(ctx, db.JobRow{
		ID: rec.ID, Type: rec.Type, Cron: rec.Cron, IntervalMs: rec.IntervalMs,
		Enabled: rec.Enabled, EnvFlag: rec.EnvFlag, Config: string(rec.Config),
		CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
	})
}

func (s repoJobs) GetJob(ctx context.Context, id string) (*schedule.JobRecord, error) {
	row, err := s.repo.GetJob(ctx, id)
	if err != nil || row == nil {
		return nil, err
	}
	rec := jobRecordOf(*row)
	return &rec, nil
}

func (s repoJobs) ListJobs(ctx context.Context) ([]schedule.JobRecord, error) {
	rows, err := s.repo.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]schedule.JobRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, jobRecordOf(row))
	}
	return out, nil
}

func (s repoJobs) RecordJobRun(ctx context.Context, run schedule.JobRun) error {
	return s.repo.RecordJobRun(ctx, db.JobRunRow{
		JobID: run.JobID, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
		Status: run.Status, ErrorMessage: run.ErrorMessage, RecordsAffected: run.RecordsAffected,
		DurationMs: run.DurationMs,
	})
}

func (s repoJobs) LatestJobRun(ctx context.Context, jobID string) (*schedule.JobRun, error) {
	row, err := s.repo.LatestJobRun(ctx, jobID)
	if err != nil || row == nil {
		return nil, err
	}
	run := jobRunOf(*row)
	return &run, nil
}

func (s repoJobs) PruneJobRuns(ctx context.Context, jobID string, maxRuns int, olderThan time.Time) error {
	return s.repo.PruneJobRuns(ctx, jobID, maxRuns, olderThan)
}

// StartJobRegistry starts the background job registry loop: it registers the
// jobs this gateway runs on the registry and ticks until ctx is cancelled.
// The auto-backup is the first registered job — its pass was previously its
// own goroutine (StartAutoBackupLoop), now it runs through the registry so
// GET /api/jobs shows its schedule and last-run status.
func StartJobRegistry(ctx context.Context, repo *db.Repo) {
	if repo == nil || ctx == nil {
		return
	}
	reg := schedule.NewJobRegistry(repoJobs{repo: repo})
	if err := reg.Register(ctx, schedule.JobDef{
		ID:         AutoBackupJobID,
		Type:       schedule.JobTypeInterval,
		IntervalMs: AutoBackupIntervalMs,
		Handler: func(ctx context.Context) (int, error) {
			return RunAutoBackupPass(ctx, repo)
		},
	}); err != nil {
		log.Warn("dashboard", "job registration failed", "job", AutoBackupJobID, "error", err)
		return
	}
	// Model intelligence sync (issue #2678, OmniRoute arenaEloSync): daily
	// Arena ELO leaderboard refresh into model_intelligence. The env flag is
	// the existing registry gate — ARENA_ELO_SYNC_ENABLED reads at run time,
	// default on, set false to opt out; a disabled sync writes nothing, and
	// reads at ordering time never consult the flag, so the kill switch
	// never blocks a request.
	if err := reg.Register(ctx, schedule.JobDef{
		ID:         ModelIntelSyncJobID,
		Type:       schedule.JobTypeInterval,
		IntervalMs: modelintel.SyncIntervalMs(),
		EnvFlag:    "ARENA_ELO_SYNC_ENABLED",
		Config:     `{"envDefault":true}`,
		Handler: func(ctx context.Context) (int, error) {
			result := modelintel.Sync(ctx, repo, false)
			if !result.Success {
				return 0, fmt.Errorf("model intelligence sync: %s", result.Error)
			}
			return result.ModelCount, nil
		},
	}); err != nil {
		log.Warn("dashboard", "job registration failed", "job", ModelIntelSyncJobID, "error", err)
	}
	go reg.Run(ctx)
}
