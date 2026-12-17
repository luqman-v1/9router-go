package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/log"
)

// JobRegistry is the background job registry from issue #2708 (OmniRoute
// src/lib/jobRegistry): one tick loop drives every registered periodic job,
// records each run in job_runs, and GET /api/jobs reads the result. The
// registry owns *when*; each handler owns *how*, the same split the ping
// Scheduler uses.
//
// Jobs live in plain ticks, not a scheduler library. The store is injected
// (JobStore) so this package stays database-free — the same dependency
// direction scheduler.go already keeps.

const (
	JobStatusSuccess = "success"
	JobStatusFailure = "failure"
)

type JobType string

const (
	JobTypeInterval JobType = "interval"
	JobTypeCron     JobType = "cron"
)

// defaultJobIntervalMs matches upstream's startInterval fallback (60_000).
const defaultJobIntervalMs = 60000

const (
	// Run-history bounds, upstream pruneRuns defaults: keep the most recent
	// maxRuns rows per job AND anything younger than maxAge. A run is deleted
	// only when it is outside both.
	jobRunHistoryMax    = 100
	jobRunHistoryMaxAge = 30 * 24 * time.Hour
)

// JobHandler runs one job pass. recordsAffected carries the job-specific
// count the DTO exposes (rows pruned, snapshots written); err != nil records
// the run as a failure.
type JobHandler func(ctx context.Context) (recordsAffected int, err error)

// JobDef is one registration: the descriptor fields plus the live handler.
// The handler is never serialized — the wire DTO is JobRecord.
type JobDef struct {
	ID         string
	Type       JobType
	Cron       string
	IntervalMs int
	// EnvFlag names an env var that gates every run (EnvEnabled). Empty means
	// no gate.
	EnvFlag string
	// Config is a JSON object carried verbatim in the DTO; the envDefault
	// member is the EnvEnabled fallback when the flag is unset.
	Config  string
	Handler JobHandler
}

// JobRecord is the persisted job descriptor and the DTO whitelist: no
// handler, no timer, no live objects.
type JobRecord struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Cron       *string         `json:"cron"`
	IntervalMs *int            `json:"intervalMs"`
	Enabled    bool            `json:"enabled"`
	EnvFlag    *string         `json:"envFlag"`
	Config     json.RawMessage `json:"config"`
	CreatedAt  string          `json:"createdAt"`
	UpdatedAt  string          `json:"updatedAt"`
}

// JobRun is one recorded execution.
type JobRun struct {
	ID              int64   `json:"id"`
	JobID           string  `json:"jobId"`
	StartedAt       string  `json:"startedAt"`
	FinishedAt      *string `json:"finishedAt"`
	Status          string  `json:"status"`
	ErrorMessage    *string `json:"errorMessage"`
	RecordsAffected int     `json:"recordsAffected"`
	DurationMs      *int64  `json:"durationMs"`
}

// JobStore is the persistence the registry needs, satisfied by *db.Repo
// through a thin adapter. All timestamps are RFC3339 strings computed in Go.
type JobStore interface {
	UpsertJob(ctx context.Context, rec JobRecord) error
	GetJob(ctx context.Context, id string) (*JobRecord, error)
	ListJobs(ctx context.Context) ([]JobRecord, error)
	RecordJobRun(ctx context.Context, run JobRun) error
	LatestJobRun(ctx context.Context, jobID string) (*JobRun, error)
	PruneJobRuns(ctx context.Context, jobID string, maxRuns int, olderThan time.Time) error
}

// EnvEnabled is the boolean env-var gate used by cron jobs (upstream
// isEnvEnabled): no flag -> always enabled; flag set -> truthy check against
// 1/true/yes/on (case-insensitive); flag unset -> defaultWhenUnset.
func EnvEnabled(envFlag string, defaultWhenUnset bool) bool {
	if envFlag == "" {
		return true
	}
	v, ok := os.LookupEnv(envFlag)
	if !ok {
		return defaultWhenUnset
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// envDefaultFromConfig reads config.envDefault (absent -> true).
func envDefaultFromConfig(config json.RawMessage) bool {
	var cfg struct {
		EnvDefault *bool `json:"envDefault"`
	}
	if len(config) > 0 {
		_ = json.Unmarshal(config, &cfg)
	}
	return cfg.EnvDefault == nil || *cfg.EnvDefault
}

// JobRegistry drives registered jobs on one tick.
type JobRegistry struct {
	// Interval is the tick cadence, DefaultTickInterval when zero.
	Interval time.Duration
	Store    JobStore
	Now      func() time.Time

	mu              sync.Mutex
	handlers        map[string]JobHandler
	defs            map[string]JobRecord
	lastIntervalRun map[string]time.Time
	lastCronMinute  map[string]string
	running         map[string]bool
}

func NewJobRegistry(store JobStore) *JobRegistry {
	return &JobRegistry{
		Store:           store,
		Interval:        DefaultTickInterval,
		Now:             time.Now,
		handlers:        map[string]JobHandler{},
		defs:            map[string]JobRecord{},
		lastIntervalRun: map[string]time.Time{},
		lastCronMinute:  map[string]string{},
		running:         map[string]bool{},
	}
}

// Register persists the job and keeps its handler in memory. Re-registering
// an existing id refreshes the scheduling fields but never overwrites the
// stored enabled toggle nor createdAt.
func (r *JobRegistry) Register(ctx context.Context, def JobDef) error {
	if r == nil || r.Store == nil {
		return fmt.Errorf("job registry: nil store")
	}
	if def.ID == "" {
		return fmt.Errorf("job registry: job has no id")
	}
	if def.Handler == nil {
		return fmt.Errorf("job registry: job %q has no handler", def.ID)
	}
	if def.Type != JobTypeInterval && def.Type != JobTypeCron {
		return fmt.Errorf("job registry: job %q has unknown type %q", def.ID, def.Type)
	}
	if def.Type == JobTypeCron && strings.TrimSpace(def.Cron) == "" {
		return fmt.Errorf("job registry: cron job %q has no cron expression", def.ID)
	}
	intervalMs := def.IntervalMs
	if def.Type == JobTypeInterval && intervalMs <= 0 {
		intervalMs = defaultJobIntervalMs
	}
	config := strings.TrimSpace(def.Config)
	if config == "" {
		config = "{}"
	}
	var cfgCheck map[string]any
	if err := json.Unmarshal([]byte(config), &cfgCheck); err != nil {
		return fmt.Errorf("job registry: job %q config is not a JSON object: %w", def.ID, err)
	}

	// Timestamps are wall clock, not r.now(): a test clock drives the
	// schedule decisions, while createdAt/updatedAt stay real bookkeeping.
	now := time.Now().UTC().Format(time.RFC3339)
	existing, err := r.Store.GetJob(ctx, def.ID)
	if err != nil {
		return fmt.Errorf("job registry: read job %q: %w", def.ID, err)
	}
	// A first registration seeds enabled=true; a re-registration preserves
	// the stored toggle (the operator's), like upstream's upsert.
	enabled := true
	createdAt := now
	if existing != nil {
		enabled = existing.Enabled
		createdAt = existing.CreatedAt
	}
	var cronPtr, envPtr *string
	if def.Type == JobTypeCron {
		c := strings.TrimSpace(def.Cron)
		cronPtr = &c
	}
	if def.EnvFlag != "" {
		e := def.EnvFlag
		envPtr = &e
	}
	rec := JobRecord{
		ID: def.ID, Type: string(def.Type), Cron: cronPtr, IntervalMs: &intervalMs,
		Enabled: enabled, EnvFlag: envPtr, Config: json.RawMessage(config),
		CreatedAt: createdAt, UpdatedAt: now,
	}
	if err := r.Store.UpsertJob(ctx, rec); err != nil {
		return fmt.Errorf("job registry: persist job %q: %w", def.ID, err)
	}
	r.mu.Lock()
	r.handlers[def.ID] = def.Handler
	r.defs[def.ID] = rec
	r.mu.Unlock()
	return nil
}

// Tick runs one pass over the registered jobs. A cron job fires when its
// expression matches the current minute and has not fired for it; an interval
// job fires on the first tick and again once its interval has elapsed. The
// minute/last-run marks are written when the job comes due, so a slow handler
// cannot re-fire itself inside the same window — and a run skipped by the
// re-entrancy guard is still charged to its window.
func (r *JobRegistry) Tick(ctx context.Context) {
	if r == nil || r.Store == nil {
		return
	}
	now := r.now()

	r.mu.Lock()
	due := make([]string, 0, len(r.defs))
	for id, rec := range r.defs {
		if !rec.Enabled || r.handlers[id] == nil {
			continue
		}
		if rec.Type == string(JobTypeCron) {
			if rec.Cron == nil || !MatchesCron(*rec.Cron, now) {
				continue
			}
			key := now.Format("2006-01-02T15:04")
			if r.lastCronMinute[id] == key {
				continue
			}
			r.lastCronMinute[id] = key
		} else {
			interval := time.Duration(*rec.IntervalMs) * time.Millisecond
			if last, ok := r.lastIntervalRun[id]; ok && now.Sub(last) < interval {
				continue
			}
			r.lastIntervalRun[id] = now
		}
		due = append(due, id)
	}
	r.mu.Unlock()

	for _, id := range due {
		r.runJob(ctx, id, now)
	}
}

// runJob executes one due job with the re-entrancy guard, then records the
// run. Recording is best-effort: a persistence failure must not turn a
// completed handler into a failed job.
func (r *JobRegistry) runJob(ctx context.Context, id string, now time.Time) {
	r.mu.Lock()
	if r.running[id] {
		r.mu.Unlock()
		return
	}
	handler := r.handlers[id]
	rec := r.defs[id]
	r.running[id] = true
	r.mu.Unlock()
	if handler == nil {
		r.mu.Lock()
		delete(r.running, id)
		r.mu.Unlock()
		return
	}
	defer func() {
		r.mu.Lock()
		delete(r.running, id)
		r.mu.Unlock()
	}()

	if rec.EnvFlag != nil && !EnvEnabled(*rec.EnvFlag, envDefaultFromConfig(rec.Config)) {
		return
	}

	startedAt := now.UTC().Format(time.RFC3339)
	realStart := time.Now()
	records, runErr := runHandlerSafely(ctx, handler)
	duration := time.Since(realStart)

	finishedAt := now.Add(duration).UTC().Format(time.RFC3339)
	status := JobStatusSuccess
	var errMsg *string
	if runErr != nil {
		status = JobStatusFailure
		m := runErr.Error()
		errMsg = &m
	}
	durMs := duration.Milliseconds()
	run := JobRun{
		JobID: id, StartedAt: startedAt, FinishedAt: &finishedAt, Status: status,
		ErrorMessage: errMsg, RecordsAffected: records, DurationMs: &durMs,
	}
	if err := r.Store.RecordJobRun(ctx, run); err != nil {
		log.Warn("jobs", "run not recorded", "job", id, "error", err)
	}
	if err := r.Store.PruneJobRuns(ctx, id, jobRunHistoryMax, now.Add(-jobRunHistoryMaxAge)); err != nil {
		log.Warn("jobs", "runs not pruned", "job", id, "error", err)
	}
}

// runHandlerSafely turns a panicking handler into a failed run instead of
// killing the tick loop's goroutine.
func runHandlerSafely(ctx context.Context, handler JobHandler) (records int, err error) {
	defer func() {
		if p := recover(); p != nil {
			records, err = 0, fmt.Errorf("job panicked: %v", p)
		}
	}()
	return handler(ctx)
}

// Run ticks until ctx is cancelled. The first tick runs immediately so an
// interval job fires once at boot (the auto-backup boot-pass contract).
func (r *JobRegistry) Run(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	r.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Tick(ctx)
		}
	}
}

func (r *JobRegistry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
