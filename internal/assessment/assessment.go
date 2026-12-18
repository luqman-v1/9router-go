// Package assessment implements the connection assessment engine (issue
// #2683, OmniRoute src/domain/assessment): it probes provider/model pairs
// through the chat lane, categorizes what each model is good at, and
// self-heals routing state from measured verdicts so the dashboard shows
// health the gateway measured rather than what the catalog promises.
//
// The package is deliberately engine-only: it owns the probe contract
// (levels, budgets, verdict classification, percentiles) and delegates the
// transport to a ProbeDispatch the caller wires to the chat lane, and
// persistence to a Store the caller wires to the database. Nothing here
// runs on the request hot path — a run is started by the dashboard's
// assess endpoint or a future scheduler.
package assessment

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AssessmentStatus is the probe verdict for one provider/model pair. The
// spellings are the OmniRoute contract and are rendered verbatim on the wire.
type AssessmentStatus string

const (
	StatusWorking     AssessmentStatus = "working"
	StatusBroken      AssessmentStatus = "broken"
	StatusRateLimited AssessmentStatus = "rate_limited"
	StatusTimeout     AssessmentStatus = "timeout"
	StatusAuthError   AssessmentStatus = "auth_error"
	StatusUnknown     AssessmentStatus = "unknown"
)

// ModelCategory is one measured capability class of a model.
type ModelCategory string

const (
	CategoryCoding           ModelCategory = "coding"
	CategoryReasoning        ModelCategory = "reasoning"
	CategoryReasoningDeep    ModelCategory = "reasoning_deep"
	CategoryChat             ModelCategory = "chat"
	CategoryFast             ModelCategory = "fast"
	CategoryVision           ModelCategory = "vision"
	CategoryToolCall         ModelCategory = "tool_call"
	CategoryStructuredOutput ModelCategory = "structured_output"
)

// ModelTier is the price-class a model id pattern assigns.
type ModelTier string

const (
	TierPremium  ModelTier = "premium"
	TierBalanced ModelTier = "balanced"
	TierFast     ModelTier = "fast"
	TierFree     ModelTier = "free"
)

// ProbeLevel bounds how many probes one assessment sends and how large they
// are. quick is one minimal probe; standard adds a small code prompt; deep
// adds an arithmetic probe on top.
type ProbeLevel string

const (
	ProbeLevelQuick    ProbeLevel = "quick"
	ProbeLevelStandard ProbeLevel = "standard"
	ProbeLevelDeep     ProbeLevel = "deep"
)

// LevelsFor returns the probe sequence one level stands for, in send order.
func LevelsFor(level ProbeLevel) []ProbeLevel {
	switch level {
	case ProbeLevelDeep:
		return []ProbeLevel{ProbeLevelQuick, ProbeLevelStandard, ProbeLevelDeep}
	case ProbeLevelStandard:
		return []ProbeLevel{ProbeLevelQuick, ProbeLevelStandard}
	default:
		return []ProbeLevel{ProbeLevelQuick}
	}
}

// AssessmentTrigger names what started a run. scheduled/on_error/on_provider_
// change are accepted spellings for callers that drive the endpoint from
// automation; this port itself only starts runs on demand.
type AssessmentTrigger string

const (
	TriggerOnDemand         AssessmentTrigger = "on_demand"
	TriggerScheduled        AssessmentTrigger = "scheduled"
	TriggerOnProviderChange AssessmentTrigger = "on_provider_change"
	TriggerOnError          AssessmentTrigger = "on_error"
	TriggerStartup          AssessmentTrigger = "startup"
)

// Scope types for an assessment run.
const (
	ScopeAll      = "all"
	ScopeProvider = "provider"
	ScopeModel    = "model"
)

// ProbeMessages are the probe prompts per level (OmniRoute PROBE_MESSAGES).
var ProbeMessages = map[ProbeLevel]string{
	ProbeLevelQuick:    "ok",
	ProbeLevelStandard: "Write a function that adds two numbers. Reply with just the function.",
	ProbeLevelDeep:     "What is 17 * 23? Reply with just the number.",
}

// ProbeMaxTokens bounds the completion budget per level (OmniRoute
// PROBE_MAX_TOKENS). A working model that spends its budget thinking still
// answers 200 and reads as working; the verdict comes from the status line.
var ProbeMaxTokens = map[ProbeLevel]int{
	ProbeLevelQuick:    3,
	ProbeLevelStandard: 100,
	ProbeLevelDeep:     50,
}

// Config bounds one assessment run.
type Config struct {
	// ProbeTimeoutMs bounds one probe. A provider that never answers reads
	// as timeout, never as broken.
	ProbeTimeoutMs int
	// ProbeIntervalMs is the minimum gap between two probes of a run, the
	// rate limit that keeps a sweep from bursting a provider.
	ProbeIntervalMs int
	// SelfHealEnabled gates the self-healer's write to routing state.
	SelfHealEnabled bool
}

// DefaultConfig returns the run defaults.
func DefaultConfig() Config {
	return Config{
		ProbeTimeoutMs:  30_000,
		ProbeIntervalMs: 250,
		SelfHealEnabled: true,
	}
}

// Timeout bounds one probe as a time.Duration, with the default applied.
func (c Config) Timeout() time.Duration {
	if c.ProbeTimeoutMs <= 0 {
		return 30 * time.Second
	}
	return time.Duration(c.ProbeTimeoutMs) * time.Millisecond
}

// Interval is the pacing gap between probes, with the default applied.
func (c Config) Interval() time.Duration {
	if c.ProbeIntervalMs < 0 {
		return 0
	}
	return time.Duration(c.ProbeIntervalMs) * time.Millisecond
}

// ModelAssessment is one provider/model pair's measured state. The JSON
// spellings are the OmniRoute contract; latency and context-window fields
// are null whenever they were not measured — never guessed.
type ModelAssessment struct {
	ID         string `json:"id"` // providerId/modelId
	ModelID    string `json:"modelId"`
	ProviderID string `json:"providerId"`

	Status AssessmentStatus `json:"status"`

	LatencyP50 *int64 `json:"latencyP50"`
	LatencyP95 *int64 `json:"latencyP95"`
	// SuccessRate over this run's probes, 0..1.
	SuccessRate float64 `json:"successRate"`

	SupportsVision           bool `json:"supportsVision"`
	SupportsToolCall         bool `json:"supportsToolCall"`
	SupportsStreaming        bool `json:"supportsStreaming"`
	SupportsStructuredOutput bool `json:"supportsStructuredOutput"`

	MaxContextWindow *int64 `json:"maxContextWindow"`
	MaxOutputTokens  *int64 `json:"maxOutputTokens"`

	Categories    []ModelCategory           `json:"categories"`
	FitnessScores map[ModelCategory]float64 `json:"fitnessScores"`
	Tier          ModelTier                 `json:"tier"`

	LastTested *string `json:"lastTested"`
	LastError  string  `json:"lastError"`

	ConsecutiveFails int `json:"consecutiveFails"`
	ProbeCount       int `json:"probeCount"`

	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// ProbeResult is one probe's verdict before it is folded into a row.
type ProbeResult struct {
	Status            AssessmentStatus
	LatencyMs         int64
	Error             string
	Content           string
	SupportsStreaming bool
}

// Target is one provider/model pair a run may probe.
type Target struct {
	Provider string
	Model    string
}

// PairID renders the assessment id: providerId/modelId.
func PairID(provider, model string) string {
	return provider + "/" + model
}

// ProbeDispatch sends one chat-completions body and reports the wire verdict.
// The caller owns the transport — the production adapter dispatches through
// the chat lane, tests install a canned one.
type ProbeDispatch func(ctx context.Context, body []byte) (status int, respBody []byte, err error)

// Store persists assessment rows. GetAssessment returns (nil, nil) when the
// pair has never been assessed.
type Store interface {
	GetAssessment(ctx context.Context, provider, model string) (*ModelAssessment, error)
	UpsertAssessment(ctx context.Context, a ModelAssessment) error
}

// probeBody builds one probe's chat-completions body. Deterministic so a
// repeated probe reuses the same bytes end to end.
func probeBody(model string, level ProbeLevel) string {
	payload := map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": ProbeMessages[level]}},
		"max_tokens": ProbeMaxTokens[level],
		"stream":     false,
	}
	encoded, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// ClassifyProbeResponse turns one dispatch outcome into a ProbeResult. The
// mapping is the OmniRoute contract: 401/403 auth_error, 429 rate_limited,
// 400 and every other non-200 broken, a probe that outran its deadline
// timeout, and a 200 that produced a body working.
func ClassifyProbeResponse(status int, body []byte, latency time.Duration, derr error) ProbeResult {
	result := ProbeResult{LatencyMs: latency.Milliseconds()}
	switch {
	case derr != nil:
		if errors.Is(derr, context.DeadlineExceeded) {
			result.Status = StatusTimeout
			result.Error = "Probe timed out"
			return result
		}
		result.Status = StatusBroken
		result.Error = truncateErr(derr.Error())
		return result
	case status == 401 || status == 403:
		result.Status = StatusAuthError
		result.Error = "Auth failed: " + strconv.Itoa(status)
		return result
	case status == 429:
		result.Status = StatusRateLimited
		result.Error = "Rate limited"
		return result
	case status == 499 || status == 504:
		// The chat lane maps a client hangup to 499 and its own end-to-end
		// deadline to 504; from the probe's seat both mean "no answer in time".
		result.Status = StatusTimeout
		result.Error = "Probe timed out"
		return result
	case status == 400:
		result.Status = StatusBroken
		result.Error = "Bad request: " + truncateErr(string(body))
		return result
	case status != 200:
		result.Status = StatusBroken
		result.Error = "HTTP " + strconv.Itoa(status)
		return result
	}

	result.Status = StatusWorking
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		result.Content = strings.TrimSpace(parsed.Choices[0].Message.Content)
		result.SupportsStreaming = parsed.Usage.CompletionTokens > 0
	}
	return result
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// percentile returns the p-th percentile of values, ceil-indexed the way the
// OmniRoute assessor reads it, 0 for no values.
func percentile(values []int64, p int) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	slices.Sort(sorted)
	idx := (p*len(sorted)+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	return sorted[idx]
}
