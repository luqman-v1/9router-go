package assessment

import (
	"context"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/modelbreaker"
)

// Assessor runs probes over provider/model pairs and folds the verdicts into
// persisted ModelAssessment rows.
type Assessor struct {
	Dispatch ProbeDispatch
	Store    Store
	Config   Config
	Heal     *SelfHealer
	now      func() time.Time
}

// NewAssessor builds an assessor. A nil dispatch or store yields an assessor
// whose runs do nothing — the failure direction of a half-wired engine is to
// probe nothing, not to panic.
func NewAssessor(dispatch ProbeDispatch, store Store, cfg Config) *Assessor {
	return &Assessor{
		Dispatch: dispatch,
		Store:    store,
		Config:   cfg,
		Heal:     &SelfHealer{Config: cfg},
		now:      time.Now,
	}
}

// Run is the record of one assessment sweep.
type Run struct {
	ID                string            `json:"id"`
	StartedAt         string            `json:"startedAt"`
	CompletedAt       *string           `json:"completedAt"`
	ModelsTested      int               `json:"modelsTested"`
	ModelsPassed      int               `json:"modelsPassed"`
	ModelsFailed      int               `json:"modelsFailed"`
	ModelsRateLimited int               `json:"modelsRateLimited"`
	DurationMs        int64             `json:"durationMs"`
	Trigger           AssessmentTrigger `json:"trigger"`
}

// ProbeModel sends one probe of the given level and classifies the answer.
func (a *Assessor) ProbeModel(ctx context.Context, provider, model string, level ProbeLevel) ProbeResult {
	if a.Dispatch == nil {
		return ProbeResult{Status: StatusUnknown, Error: "no probe transport"}
	}
	body := probeBody(PairID(provider, model), level)
	pctx, cancel := context.WithTimeout(ctx, a.Config.Timeout())
	defer cancel()
	start := a.now()
	status, respBody, derr := a.Dispatch(pctx, []byte(body))
	return ClassifyProbeResponse(status, respBody, a.now().Sub(start), derr)
}

// AssessModel probes one pair at the given level, folds the results with the
// prior row, categorizes, self-heals, and persists. The probe sequence stops
// early once a probe answers auth_error or broken — further levels would only
// re-ask the same dead pair.
func (a *Assessor) AssessModel(ctx context.Context, provider, model string, level ProbeLevel) (ModelAssessment, error) {
	id := PairID(provider, model)
	now := a.now().UTC().Format(time.RFC3339)

	prior, err := a.prior(ctx, provider, model)
	if err != nil {
		return ModelAssessment{}, err
	}

	var results []ProbeResult
	for i, lv := range LevelsFor(level) {
		if i > 0 {
			if !sleep(ctx, a.Config.Interval()) {
				break
			}
		}
		result := a.ProbeModel(ctx, provider, model, lv)
		results = append(results, result)
		if result.Status == StatusAuthError || result.Status == StatusBroken {
			break
		}
	}
	if len(results) == 0 {
		return ModelAssessment{}, nil
	}

	// The best answer is the first working probe, else the first verdict.
	best := results[0]
	for _, r := range results {
		if r.Status == StatusWorking {
			best = r
			break
		}
	}

	var latencies []int64
	working := 0
	for _, r := range results {
		if r.Status == StatusWorking {
			working++
			latencies = append(latencies, r.LatencyMs)
		}
	}

	assessment := ModelAssessment{
		ID:                id,
		ProviderID:        provider,
		ModelID:           model,
		Status:            best.Status,
		SuccessRate:       float64(working) / float64(len(results)),
		SupportsStreaming: best.SupportsStreaming,
		LastError:         best.Error,
		LastTested:        &now,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if len(latencies) > 0 {
		p50 := percentile(latencies, 50)
		p95 := percentile(latencies, 95)
		assessment.LatencyP50 = &p50
		assessment.LatencyP95 = &p95
	}
	if best.Status == StatusWorking {
		assessment.ConsecutiveFails = 0
	} else {
		assessment.ConsecutiveFails = prior.ConsecutiveFails + 1
	}
	assessment.ProbeCount = prior.ProbeCount + len(results)
	if prior.CreatedAt != "" {
		assessment.CreatedAt = prior.CreatedAt
	}

	// Self-heal before persisting: a pair the probe proved alive must route
	// again even if an earlier outage had escalated it all the way to
	// disabled, which the chat lane alone never undoes.
	a.Heal.Apply(provider, model, best)

	categorize(&assessment)
	if a.Store != nil {
		if err := a.Store.UpsertAssessment(ctx, assessment); err != nil {
			return assessment, err
		}
	}
	return assessment, nil
}

// RunAssessment probes every target in sequence and counts the verdicts.
// Probes are paced by Config.Interval so a sweep never bursts a provider.
func (a *Assessor) RunAssessment(ctx context.Context, targets []Target, level ProbeLevel, trigger AssessmentTrigger) (Run, error) {
	run := Run{
		ID:        newRunID(a.now()),
		StartedAt: a.now().UTC().Format(time.RFC3339),
		Trigger:   trigger,
	}
	start := a.now()
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		if target.Provider == "" || target.Model == "" {
			continue
		}
		assessment, err := a.AssessModel(ctx, target.Provider, target.Model, level)
		if err != nil {
			return run, err
		}
		run.ModelsTested++
		switch assessment.Status {
		case StatusWorking:
			run.ModelsPassed++
		case StatusRateLimited:
			run.ModelsRateLimited++
		default:
			run.ModelsFailed++
		}
	}
	completed := a.now().UTC().Format(time.RFC3339)
	run.CompletedAt = &completed
	run.DurationMs = a.now().Sub(start).Milliseconds()
	return run, nil
}

func (a *Assessor) prior(ctx context.Context, provider, model string) (ModelAssessment, error) {
	if a.Store == nil {
		return ModelAssessment{}, nil
	}
	stored, err := a.Store.GetAssessment(ctx, provider, model)
	if err != nil {
		return ModelAssessment{}, err
	}
	if stored == nil {
		return ModelAssessment{}, nil
	}
	return *stored, nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func newRunID(now time.Time) string {
	return "assess-" + now.UTC().Format("20060102T150405.000000000")
}

// categorize fills categories, tier and fitness scores in place.
func categorize(a *ModelAssessment) {
	c := Categorizer{}
	a.Categories = c.CategorizeModel(a)
	a.Tier = c.AssignTier(a)
	a.FitnessScores = c.CalculateAllFitness(a)
}

// SelfHealer folds measured verdicts back into routing state.
//
// Division of labour with the chat lane (issue #2683 seam): a probe travels
// the same dispatch real traffic uses, so a model-scoped failure on the wire
// is charged to internal/modelbreaker exactly once, at the lane's own
// classification point (chat.modelBreakerFailure). This healer deliberately
// does NOT charge failures again — double-charging would double the breaker's
// escalation rate for evidence the lane already counted. Account-scoped
// verdicts (rate_limited, auth_error) belong to the connection-rotation
// layer for the same reason.
//
// What the lane cannot do is the restore side: RecordSuccess is refused on a
// DISABLED pair by design ("a disabled model receives no traffic"), but an
// assessment probe bypasses that gate on purpose — it is the operator's
// deliberate re-test, and a full round trip that answered 200 is exactly the
// evidence an operator Reset exists to honour. A working verdict here
// revives a disabled pair and clears any cooldown a stray path left behind.
type SelfHealer struct {
	Config Config
}

// Apply folds one probe verdict into the pair's breaker state.
func (h *SelfHealer) Apply(provider, model string, result ProbeResult) {
	if h == nil || !h.Config.SelfHealEnabled || result.Status != StatusWorking {
		return
	}
	if provider == "" || model == "" {
		return
	}
	b := modelbreaker.BreakerFor(provider, model, modelbreaker.Options{})
	if b.State() != modelbreaker.StateDisabled {
		b.RecordSuccess()
		return
	}
	b.Reset()
	log.Info("assessment", "self-heal revived disabled model pair",
		"provider", provider, "model", model, "latencyMs", result.LatencyMs)
}
