package assessment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/modelbreaker"
)

// fakeStore is an in-memory Store for engine tests.
type fakeStore struct {
	rows  map[string]*ModelAssessment
	saved []ModelAssessment
}

func newFakeStore() *fakeStore { return &fakeStore{rows: map[string]*ModelAssessment{}} }

func (s *fakeStore) GetAssessment(_ context.Context, provider, model string) (*ModelAssessment, error) {
	if a, ok := s.rows[PairID(provider, model)]; ok {
		cp := *a
		return &cp, nil
	}
	return nil, nil
}

func (s *fakeStore) UpsertAssessment(_ context.Context, a ModelAssessment) error {
	cp := a
	s.rows[a.ID] = &cp
	s.saved = append(s.saved, a)
	return nil
}

// fakeDispatch answers every probe with the canned status and body, counting calls.
type fakeDispatch struct {
	status int
	body   string
	err    error
	calls  int
	bodies []string
}

func (f *fakeDispatch) dispatch(_ context.Context, body []byte) (int, []byte, error) {
	f.calls++
	f.bodies = append(f.bodies, string(body))
	if f.err != nil {
		return 0, nil, f.err
	}
	return f.status, []byte(f.body), nil
}

const okBody = `{"choices":[{"message":{"content":"hi"}}],"usage":{"completion_tokens":1}}`

func TestClassifyProbeResponse(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		derr   error
		want   AssessmentStatus
	}{
		{"ok", 200, okBody, nil, StatusWorking},
		{"unauthorized", 401, `{"error":{"message":"bad key"}}`, nil, StatusAuthError},
		{"forbidden", 403, `{}`, nil, StatusAuthError},
		{"rate limited", 429, `{}`, nil, StatusRateLimited},
		{"bad request", 400, `{"error":{"message":"bad"}}`, nil, StatusBroken},
		{"server error", 500, `{}`, nil, StatusBroken},
		{"gateway timeout", 504, `{}`, nil, StatusTimeout},
		{"client closed", 499, `{}`, nil, StatusTimeout},
		{"dispatch error", 0, "", errors.New("dial refused"), StatusBroken},
		{"probe deadline", 0, "", context.DeadlineExceeded, StatusTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyProbeResponse(tt.status, []byte(tt.body), 5*time.Millisecond, tt.derr)
			if got.Status != tt.want {
				t.Fatalf("status = %q, want %q (error %q)", got.Status, tt.want, got.Error)
			}
		})
	}

	t.Run("working probe reads content and completion tokens", func(t *testing.T) {
		got := ClassifyProbeResponse(200, []byte(okBody), 5*time.Millisecond, nil)
		if got.Content != "hi" {
			t.Fatalf("content = %q, want %q", got.Content, "hi")
		}
		if !got.SupportsStreaming {
			t.Fatal("supportsStreaming = false, want true (completion tokens measured)")
		}
	})
	t.Run("bad request carries a body excerpt", func(t *testing.T) {
		got := ClassifyProbeResponse(400, []byte(`{"error":{"message":"nope"}}`), 1*time.Millisecond, nil)
		if !strings.Contains(got.Error, "Bad request") || !strings.Contains(got.Error, "nope") {
			t.Fatalf("error = %q, want a Bad request excerpt naming the body", got.Error)
		}
	})
}

func TestProbeBodyCarriesLevelBudget(t *testing.T) {
	for level, wantTokens := range map[ProbeLevel]int{
		ProbeLevelQuick:    3,
		ProbeLevelStandard: 100,
		ProbeLevelDeep:     50,
	} {
		body := probeBody("kiro/claude-sonnet-4.5", level)
		if !strings.Contains(body, fmt.Sprintf(`"max_tokens":%d`, wantTokens)) {
			t.Fatalf("level %s body = %s, want max_tokens %d", level, body, wantTokens)
		}
		if !strings.Contains(body, `"model":"kiro/claude-sonnet-4.5"`) {
			t.Fatalf("level %s body = %s, want the provider/model pair", level, body)
		}
	}
}

func TestAssessModelRunsProbesAndFoldsResults(t *testing.T) {
	d := &fakeDispatch{status: 200, body: okBody}
	store := newFakeStore()
	eng := NewAssessor(d.dispatch, store, Config{ProbeTimeoutMs: 1000, ProbeIntervalMs: 0, SelfHealEnabled: false})

	got, err := eng.AssessModel(context.Background(), "kiro", "claude-sonnet-4.5", ProbeLevelStandard)
	if err != nil {
		t.Fatalf("AssessModel: %v", err)
	}
	if d.calls != 2 {
		t.Fatalf("probe calls = %d, want 2 (quick + standard)", d.calls)
	}
	if got.ID != "kiro/claude-sonnet-4.5" {
		t.Fatalf("id = %q, want provider/model", got.ID)
	}
	if got.Status != StatusWorking {
		t.Fatalf("status = %q, want working", got.Status)
	}
	if got.SuccessRate != 1 {
		t.Fatalf("successRate = %v, want 1", got.SuccessRate)
	}
	if got.LatencyP50 == nil || got.LatencyP95 == nil {
		t.Fatalf("latencyP50/P95 = %v/%v, want measured", got.LatencyP50, got.LatencyP95)
	}
	if got.MaxContextWindow != nil {
		t.Fatalf("maxContextWindow = %v, want null (never guessed)", got.MaxContextWindow)
	}
	if got.LastTested == nil || got.CreatedAt == "" || got.UpdatedAt == "" {
		t.Fatalf("timestamps not set: %+v", got)
	}
	if len(got.Categories) == 0 {
		t.Fatalf("categories empty, want at least one")
	}

	// A second run carries the counters forward instead of resetting them.
	store.rows[got.ID] = &got
	second, err := eng.AssessModel(context.Background(), "kiro", "claude-sonnet-4.5", ProbeLevelQuick)
	if err != nil {
		t.Fatalf("AssessModel 2: %v", err)
	}
	if second.ProbeCount != 3 {
		t.Fatalf("probeCount = %d, want 3 (2 + 1)", second.ProbeCount)
	}
	if second.ConsecutiveFails != 0 {
		t.Fatalf("consecutiveFails = %d, want 0 after a working probe", second.ConsecutiveFails)
	}
}

func TestAssessModelStopsEarlyOnAuthError(t *testing.T) {
	d := &fakeDispatch{status: 401, body: `{"error":{"message":"no"}}`}
	eng := NewAssessor(d.dispatch, newFakeStore(), Config{ProbeIntervalMs: 0, SelfHealEnabled: false})
	got, err := eng.AssessModel(context.Background(), "p", "m", ProbeLevelDeep)
	if err != nil {
		t.Fatalf("AssessModel: %v", err)
	}
	if d.calls != 1 {
		t.Fatalf("probe calls = %d, want 1 (early stop on auth_error)", d.calls)
	}
	if got.Status != StatusAuthError {
		t.Fatalf("status = %q, want auth_error", got.Status)
	}
	if got.ConsecutiveFails != 1 {
		t.Fatalf("consecutiveFails = %d, want 1", got.ConsecutiveFails)
	}
	if got.SuccessRate != 0 {
		t.Fatalf("successRate = %v, want 0", got.SuccessRate)
	}
}

func TestAssessModelCarriesFailureStreak(t *testing.T) {
	d := &fakeDispatch{status: 500, body: `{}`}
	store := newFakeStore()
	prior := ModelAssessment{ID: "p/m", ProviderID: "p", ModelID: "m", ConsecutiveFails: 2, ProbeCount: 4}
	store.rows["p/m"] = &prior
	eng := NewAssessor(d.dispatch, store, Config{ProbeIntervalMs: 0, SelfHealEnabled: false})
	got, err := eng.AssessModel(context.Background(), "p", "m", ProbeLevelQuick)
	if err != nil {
		t.Fatalf("AssessModel: %v", err)
	}
	if got.ConsecutiveFails != 3 {
		t.Fatalf("consecutiveFails = %d, want 3 (2 prior + this run)", got.ConsecutiveFails)
	}
	if got.ProbeCount != 5 {
		t.Fatalf("probeCount = %d, want 5", got.ProbeCount)
	}
	if got.LatencyP50 != nil {
		t.Fatalf("latencyP50 = %v, want null when no probe worked", got.LatencyP50)
	}
}

func TestRunAssessmentCountsAndPersists(t *testing.T) {
	d := &fakeDispatch{status: 429, body: `{}`}
	store := newFakeStore()
	eng := NewAssessor(d.dispatch, store, Config{ProbeIntervalMs: 0, SelfHealEnabled: false})
	run, err := eng.RunAssessment(context.Background(), []Target{
		{Provider: "p", Model: "ok"},
		{Provider: "p", Model: "limited"},
	}, ProbeLevelQuick, TriggerOnDemand)
	if err != nil {
		t.Fatalf("RunAssessment: %v", err)
	}
	if run.ModelsTested != 2 || run.ModelsRateLimited != 2 {
		t.Fatalf("run = tested %d limited %d, want 2/2", run.ModelsTested, run.ModelsRateLimited)
	}
	if run.Trigger != TriggerOnDemand || run.CompletedAt == nil || run.DurationMs < 0 {
		t.Fatalf("run record incomplete: %+v", run)
	}
	if len(store.saved) != 2 {
		t.Fatalf("saved rows = %d, want 2", len(store.saved))
	}
}

func TestPercentile(t *testing.T) {
	values := []int64{10, 20, 30, 40}
	if got := percentile(values, 50); got != 20 {
		t.Fatalf("p50 = %d, want 20", got)
	}
	if got := percentile(values, 95); got != 40 {
		t.Fatalf("p95 = %d, want 40", got)
	}
	if got := percentile(nil, 50); got != 0 {
		t.Fatalf("p50 of empty = %d, want 0", got)
	}
}

func TestCategorizerPortsModelPatterns(t *testing.T) {
	c := Categorizer{}
	tests := []struct {
		model     string
		wantTier  ModelTier
		wantOneOf []ModelCategory
	}{{
		model:     "claude-opus-4.5",
		wantTier:  TierPremium,
		wantOneOf: []ModelCategory{CategoryReasoningDeep, CategoryCoding},
	}, {
		model:     "claude-3-5-haiku-20241022",
		wantTier:  TierFast,
		wantOneOf: []ModelCategory{CategoryFast},
	}, {
		model:     "gpt-5.1",
		wantTier:  TierPremium,
		wantOneOf: []ModelCategory{CategoryCoding, CategoryChat},
	}, {
		model:     "totally-unknown-model",
		wantTier:  TierBalanced,
		wantOneOf: []ModelCategory{CategoryChat},
	}}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			a := ModelAssessment{ModelID: tt.model}
			got := c.CategorizeModel(&a)
			if tier := c.AssignTier(&a); tier != tt.wantTier {
				t.Fatalf("tier = %q, want %q", tier, tt.wantTier)
			}
			for _, want := range tt.wantOneOf {
				if !containsCategory(got, want) {
					t.Fatalf("categories = %v, want %q among them", got, want)
				}
			}
		})
	}

	t.Run("measured traits and latency join the categories", func(t *testing.T) {
		latency := int64(1500)
		a := ModelAssessment{ModelID: "mystery-model", LatencyP50: &latency, SupportsToolCall: true, SupportsVision: true}
		got := c.CategorizeModel(&a)
		for _, want := range []ModelCategory{CategoryFast, CategoryToolCall, CategoryVision} {
			if !containsCategory(got, want) {
				t.Fatalf("categories = %v, want %q among them", got, want)
			}
		}
		if containsCategory(got, CategoryChat) {
			t.Fatalf("categories = %v, want no chat fallback once measured traits matched", got)
		}
	})
}

func containsCategory(list []ModelCategory, want ModelCategory) bool {
	for _, c := range list {
		if c == want {
			return true
		}
	}
	return false
}

func TestFitnessScoresStayBounded(t *testing.T) {
	c := Categorizer{}
	latency := int64(1200)
	a := ModelAssessment{ModelID: "claude-sonnet-4.5", LatencyP50: &latency, SuccessRate: 0.9, Status: StatusWorking}
	a.Categories = c.CategorizeModel(&a)
	a.Tier = c.AssignTier(&a)
	scores := c.CalculateAllFitness(&a)
	if len(scores) == 0 {
		t.Fatal("no fitness scores computed")
	}
	for cat, score := range scores {
		if score < 0 || score > 1 {
			t.Fatalf("fitness[%s] = %v, want within 0..1", cat, score)
		}
	}
}

func TestSelfHealRevivesDisabledPair(t *testing.T) {
	const provider, model = "testprov", "reviveme"
	modelbreaker.ResetAll()
	b := modelbreaker.BreakerFor(provider, model, modelbreaker.Options{})
	for i := 0; i < 15; i++ { // 5 failures x 3 cooldown cycles disables the pair
		b.RecordFailure()
	}
	if b.State() != modelbreaker.StateDisabled {
		t.Fatalf("state = %q, want disabled after full escalation", b.State())
	}

	healer := &SelfHealer{Config: Config{SelfHealEnabled: true}}
	ok := ClassifyProbeResponse(200, []byte(okBody), time.Millisecond, nil)
	healer.Apply(provider, model, ok)
	if b.State() != modelbreaker.StateClosed {
		t.Fatalf("state = %q, want closed after an assessment probe proved the pair works", b.State())
	}
}

func TestSelfHealChargesNothingForFailures(t *testing.T) {
	const provider, model = "testprov", "lanecharges"
	modelbreaker.ResetAll()
	healer := &SelfHealer{Config: Config{SelfHealEnabled: true}}
	for _, res := range []ProbeResult{
		{Status: StatusBroken, Error: "HTTP 500"},
		{Status: StatusAuthError, Error: "Auth failed: 401"},
		{Status: StatusRateLimited, Error: "Rate limited"},
		{Status: StatusTimeout, Error: "Probe timed out"},
	} {
		healer.Apply(provider, model, res)
	}
	if got := modelbreaker.BreakerFor(provider, model, modelbreaker.Options{}).State(); got != modelbreaker.StateClosed {
		t.Fatalf("state = %q, want closed: failure charging belongs to the chat lane's single classification point", got)
	}
}

func TestSelfHealDisabledDoesNothing(t *testing.T) {
	const provider, model = "testprov", "healoff"
	modelbreaker.ResetAll()
	b := modelbreaker.BreakerFor(provider, model, modelbreaker.Options{})
	healer := &SelfHealer{Config: Config{SelfHealEnabled: false}}
	b.RecordFailure()
	ok := ClassifyProbeResponse(200, []byte(okBody), time.Millisecond, nil)
	healer.Apply(provider, model, ok)
	if b.State() != modelbreaker.StateClosed {
		t.Fatalf("state = %q, want closed (single failure never opens)", b.State())
	}
}
