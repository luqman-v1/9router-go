package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// The registry tests drive a fake in-memory JobStore so the tick, gate and
// recording behaviour is proven without a database. The SQL side has its own
// tests in internal/db.

type fakeJobStore struct {
	mu         sync.Mutex
	jobs       map[string]JobRecord
	runs       []JobRun
	upserts    []JobRecord
	pruned     []string
	nextRunID  int64
	failUpsert bool
}

func newFakeJobStore() *fakeJobStore {
	return &fakeJobStore{jobs: map[string]JobRecord{}}
}

func (f *fakeJobStore) UpsertJob(_ context.Context, rec JobRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUpsert {
		return errors.New("upsert failed")
	}
	f.upserts = append(f.upserts, rec)
	f.jobs[rec.ID] = rec
	return nil
}

func (f *fakeJobStore) GetJob(_ context.Context, id string) (*JobRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.jobs[id]; ok {
		cp := rec
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeJobStore) ListJobs(_ context.Context) ([]JobRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]JobRecord, 0, len(f.jobs))
	for _, rec := range f.jobs {
		out = append(out, rec)
	}
	return out, nil
}

func (f *fakeJobStore) RecordJobRun(_ context.Context, run JobRun) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextRunID++
	run.ID = f.nextRunID
	f.runs = append(f.runs, run)
	return nil
}

func (f *fakeJobStore) LatestJobRun(_ context.Context, jobID string) (*JobRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var latest *JobRun
	for i := range f.runs {
		if f.runs[i].JobID == jobID {
			cp := f.runs[i]
			latest = &cp
		}
	}
	return latest, nil
}

func (f *fakeJobStore) PruneJobRuns(_ context.Context, jobID string, _ int, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruned = append(f.pruned, jobID)
	return nil
}

func (f *fakeJobStore) runsFor(jobID string) []JobRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []JobRun
	for _, run := range f.runs {
		if run.JobID == jobID {
			out = append(out, run)
		}
	}
	return out
}

// fixedClock walks a scripted list of instants: the n-th call to Now returns
// the n-th entry, and the last entry repeats afterwards.
type fixedClock struct {
	mu    sync.Mutex
	steps []time.Time
	n     int
}

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n >= len(c.steps) {
		return c.steps[len(c.steps)-1]
	}
	at := c.steps[c.n]
	c.n++
	return at
}

func TestJobRegistryIntervalJobFiresOnFirstTickAndAfterInterval(t *testing.T) {
	store := newFakeJobStore()
	base := time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local)
	clock := &fixedClock{steps: []time.Time{
		base,
		base.Add(30 * time.Second), // inside the interval: must not fire
		base.Add(61 * time.Minute), // past the interval: fires again
	}}
	reg := NewJobRegistry(store)
	reg.Interval = time.Hour // test tick cadence; the job interval is 10m
	reg.Now = clock.Now
	runs := 0
	if err := reg.Register(context.Background(), JobDef{
		ID:         "sweep",
		Type:       JobTypeInterval,
		IntervalMs: 10 * 60 * 1000,
		Handler:    func(context.Context) (int, error) { runs++; return 3, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	reg.Tick(context.Background())
	reg.Tick(context.Background())
	reg.Tick(context.Background())

	if runs != 2 {
		t.Fatalf("handler ran %d times over three ticks (first, in-window, past-interval), want 2", runs)
	}
	got := store.runsFor("sweep")
	if len(got) != 2 {
		t.Fatalf("recorded %d runs, want 2", len(got))
	}
	if got[0].Status != JobStatusSuccess || got[0].RecordsAffected != 3 {
		t.Errorf("run 0 = %+v, want status success with 3 records affected", got[0])
	}
	if got[0].FinishedAt == nil || *got[0].FinishedAt == "" {
		t.Errorf("a finished run must carry finishedAt, got %+v", got[0])
	}
	if got[0].DurationMs == nil {
		t.Errorf("a finished run must carry durationMs, got %+v", got[0])
	}
}

func TestJobRegistryCronJobFiresOncePerMinute(t *testing.T) {
	store := newFakeJobStore()
	base := time.Date(2026, 3, 15, 9, 7, 0, 0, time.Local)
	clock := &fixedClock{steps: []time.Time{
		base,
		base.Add(20 * time.Second), // same minute: the cron window already fired
		base.Add(61 * time.Second), // next minute, still inside 09:08? no — 09:08:01, cron "7 * * * *" misses
		base.Add(60 * time.Second), // 09:09:01 — still not minute 7
	}}
	reg := NewJobRegistry(store)
	reg.Interval = time.Second
	reg.Now = clock.Now
	runs := 0
	if err := reg.Register(context.Background(), JobDef{
		ID:      "hourly",
		Type:    JobTypeCron,
		Cron:    "7 * * * *",
		Handler: func(context.Context) (int, error) { runs++; return 0, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Five ticks: 09:07:00 fires, 09:07:20 is the same minute (no fire),
	// 09:08:01 and 09:09:01 miss the "7" minute.
	for i := 0; i < 4; i++ {
		reg.Tick(context.Background())
	}
	if runs != 1 {
		t.Fatalf("cron handler ran %d times, want 1 (once per matching minute)", runs)
	}

	// Jump to the next matching minute: fires again.
	clock.steps = append(clock.steps, time.Date(2026, 3, 15, 10, 7, 0, 0, time.Local))
	reg.Tick(context.Background())
	if runs != 2 {
		t.Fatalf("cron handler ran %d times after advancing to the next matching minute, want 2", runs)
	}
}

func TestJobRegistryCronJobNeverFiresOnInvalidExpression(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 7, 0, 0, time.Local) }
	runs := 0
	if err := reg.Register(context.Background(), JobDef{
		ID:      "broken",
		Type:    JobTypeCron,
		Cron:    "banana * * * *",
		Handler: func(context.Context) (int, error) { runs++; return 0, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	reg.Tick(context.Background())
	reg.Tick(context.Background())
	if runs != 0 {
		t.Fatalf("a malformed cron expression must silently never fire, ran %d times", runs)
	}
}

func TestJobRegistryRecordsFailureWithError(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local) }
	if err := reg.Register(context.Background(), JobDef{
		ID:         "flaky",
		Type:       JobTypeInterval,
		IntervalMs: 60000,
		Handler:    func(context.Context) (int, error) { return 0, errors.New("upstream refused") },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	reg.Tick(context.Background())
	got := store.runsFor("flaky")
	if len(got) != 1 {
		t.Fatalf("recorded %d runs, want 1", len(got))
	}
	if got[0].Status != JobStatusFailure {
		t.Errorf("status = %q, want %q", got[0].Status, JobStatusFailure)
	}
	if got[0].ErrorMessage == nil || *got[0].ErrorMessage != "upstream refused" {
		t.Errorf("errorMessage = %v, want \"upstream refused\"", got[0].ErrorMessage)
	}
}

func TestJobRegistryDisabledJobNeverFires(t *testing.T) {
	store := newFakeJobStore()
	// A previous boot disabled the job; the row carries enabled=false.
	store.jobs["sweep"] = JobRecord{ID: "sweep", Type: string(JobTypeInterval), Enabled: false, CreatedAt: "2026-01-01T00:00:00Z"}
	reg := NewJobRegistry(store)
	reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local) }
	runs := 0
	if err := reg.Register(context.Background(), JobDef{
		ID:         "sweep",
		Type:       JobTypeInterval,
		IntervalMs: 60000,
		Handler:    func(context.Context) (int, error) { runs++; return 0, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	reg.Tick(context.Background())
	if runs != 0 {
		t.Fatalf("a disabled job must not fire, ran %d times", runs)
	}
	if rec := store.jobs["sweep"]; rec.Enabled {
		t.Errorf("re-registering a disabled job must preserve enabled=false, got %+v", rec)
	}
	if rec := store.jobs["sweep"]; rec.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("re-registering must preserve the original createdAt, got %q", rec.CreatedAt)
	}
}

func TestJobRegistryEnvFlagGatesTheRun(t *testing.T) {
	tests := []struct {
		name     string
		envFlag  string
		envValue string
		envSet   bool
		config   string
		want     bool
	}{
		{"no flag always runs", "", "", false, "{}", true},
		{"flag unset defaults on", "JOBS_GATE", "", false, "{}", true},
		{"flag unset with envDefault false", "JOBS_GATE", "", false, `{"envDefault":false}`, false},
		{"flag truthy", "JOBS_GATE", "1", true, "{}", true},
		{"flag truthy word", "JOBS_GATE", "yes", true, "{}", true},
		{"flag falsy", "JOBS_GATE", "0", true, "{}", false},
		{"flag empty string is falsy", "JOBS_GATE", "", true, "{}", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeJobStore()
			reg := NewJobRegistry(store)
			reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local) }
			runs := 0
			def := JobDef{
				ID:         "gated",
				Type:       JobTypeInterval,
				IntervalMs: 60000,
				EnvFlag:    tt.envFlag,
				Config:     tt.config,
				Handler:    func(context.Context) (int, error) { runs++; return 0, nil },
			}
			if tt.envSet {
				t.Setenv(tt.envFlag, tt.envValue)
			}
			if err := reg.Register(context.Background(), def); err != nil {
				t.Fatalf("register: %v", err)
			}
			reg.Tick(context.Background())
			if (runs > 0) != tt.want {
				t.Errorf("job ran = %v, want %v", runs > 0, tt.want)
			}
		})
	}
}

func TestJobRegistryEnvEnabled(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{"1", true}, {"true", true}, {"TRUE", true}, {" yes ", true}, {"on", true},
		{"0", false}, {"false", false}, {"no", false}, {"off", false}, {"banana", false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Setenv("JOBS_ENV_PROBE", tt.value)
			if got := EnvEnabled("JOBS_ENV_PROBE", true); got != tt.want {
				t.Errorf("EnvEnabled with %q = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
	if EnvEnabled("JOBS_ENV_UNSET_PROBE", true) != true {
		t.Errorf("an unset flag must fall back to defaultWhenUnset=true")
	}
	if EnvEnabled("JOBS_ENV_UNSET_PROBE", false) != false {
		t.Errorf("an unset flag must fall back to defaultWhenUnset=false")
	}
	if !EnvEnabled("", true) {
		t.Errorf("an empty flag means no gate and must always be enabled")
	}
}

func TestJobRegistryPrunesRunsAfterEachRun(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local) }
	if err := reg.Register(context.Background(), JobDef{
		ID:         "sweep",
		Type:       JobTypeInterval,
		IntervalMs: 60000,
		Handler:    func(context.Context) (int, error) { return 0, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	reg.Tick(context.Background())
	if len(store.pruned) != 1 || store.pruned[0] != "sweep" {
		t.Errorf("prune calls = %v, want one for sweep", store.pruned)
	}
}

func TestJobRegistryRunJobGuardsReEntrancy(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	now := time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local)
	reg.Now = func() time.Time { return now }
	if err := reg.Register(context.Background(), JobDef{
		ID:         "recursive",
		Type:       JobTypeInterval,
		IntervalMs: 60000,
		Handler: func(ctx context.Context) (int, error) {
			// A path that re-enters the same job while it is still running
			// (an indirect call back into the registry) must not run it a
			// second time.
			reg.runJob(ctx, "recursive", now)
			return 0, nil
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	reg.Tick(context.Background())
	got := store.runsFor("recursive")
	if len(got) != 1 {
		t.Fatalf("a re-entrant run must be skipped by the running guard, recorded %d runs", len(got))
	}
}

func TestJobRegistryUpsertErrorSurfaces(t *testing.T) {
	store := newFakeJobStore()
	store.failUpsert = true
	reg := NewJobRegistry(store)
	err := reg.Register(context.Background(), JobDef{
		ID:         "sweep",
		Type:       JobTypeInterval,
		IntervalMs: 60000,
		Handler:    func(context.Context) (int, error) { return 0, nil },
	})
	if err == nil {
		t.Fatalf("an upsert failure must surface from Register, got nil")
	}
}

func TestJobRegisterRejectsUnknownType(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	err := reg.Register(context.Background(), JobDef{ID: "weird", Type: "yearly", Handler: func(context.Context) (int, error) { return 0, nil }})
	if err == nil {
		t.Fatalf("an unknown job type must be rejected at registration")
	}
}

func TestJobRegisterRequiresHandler(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	err := reg.Register(context.Background(), JobDef{ID: "nohandler", Type: JobTypeInterval, IntervalMs: 1000})
	if err == nil {
		t.Fatalf("a nil handler must be rejected at registration")
	}
}

func TestJobRegistryRunStopsOnCancelledContext(t *testing.T) {
	store := newFakeJobStore()
	reg := NewJobRegistry(store)
	reg.Interval = time.Millisecond
	reg.Now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, time.Local) }
	if err := reg.Register(context.Background(), JobDef{
		ID:         "sweep",
		Type:       JobTypeInterval,
		IntervalMs: 1,
		Handler:    func(context.Context) (int, error) { return 0, nil },
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		reg.Run(ctx)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not return after the context was cancelled")
	}
}

func TestJobRecordDTOWhitelist(t *testing.T) {
	// The wire contract: exactly the whitelisted fields, with null for the
	// nullable ones (cron on an interval job, intervalMs on a cron job).
	cron := "0 7 * * *"
	rec := JobRecord{ID: "warmup", Type: string(JobTypeCron), Cron: &cron, Enabled: true, Config: []byte(`{"timezone":"UTC"}`), CreatedAt: "2026-03-15T09:00:00Z", UpdatedAt: "2026-03-15T09:00:00Z"}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"id":"warmup","type":"cron","cron":"0 7 * * *","intervalMs":null,"enabled":true,"envFlag":null,"config":{"timezone":"UTC"},"createdAt":"2026-03-15T09:00:00Z","updatedAt":"2026-03-15T09:00:00Z"}`
	if string(raw) != want {
		t.Errorf("JobRecord wire shape:\n got %s\nwant %s", raw, want)
	}
}

func TestJobRunDTOShape(t *testing.T) {
	fin := "2026-03-15T09:00:05Z"
	dur := int64(5000)
	run := JobRun{ID: 1, JobID: "sweep", StartedAt: "2026-03-15T09:00:00Z", FinishedAt: &fin, Status: JobStatusSuccess, RecordsAffected: 2, DurationMs: &dur}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"id":1,"jobId":"sweep","startedAt":"2026-03-15T09:00:00Z","finishedAt":"2026-03-15T09:00:05Z","status":"success","errorMessage":null,"recordsAffected":2,"durationMs":5000}`
	if string(raw) != want {
		t.Errorf("JobRun wire shape:\n got %s\nwant %s", raw, want)
	}
}
