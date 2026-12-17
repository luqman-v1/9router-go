package chat

import (
	"context"
	"fmt"
	"strings"
)

// RouteDecisionFactor is one recorded routing fact for a request: the recorded
// value plus the scorer's own weight and contribution numbers. The dispatch
// path records them with the request, so the explain endpoint replays them
// verbatim instead of recomputing from live state — a query-time recompute is
// the drift bug issue #2709 forbids. The weight table follows the OmniRoute
// routeExplain.ts factor table this API ports.
type RouteDecisionFactor struct {
	Name         string  `json:"name"`
	Value        string  `json:"value"`
	Status       string  `json:"status"` // positive | warning | negative | neutral
	Weight       float64 `json:"weight"`
	Contribution float64 `json:"contribution"`
}

// recordRouteDecision captures the combo dispatch's routing decision — the
// strategy that ordered the candidates and the final order — onto the
// request's recorder. Call it after every ordering stage has run, so the
// recorded order is the one the fallback loop actually walks. A System One
// decision carried on the context adds its own factor with the recorded
// confidence.
func recordRouteDecision(ctx context.Context, comboName, strategy string, candidates, ordered []string) {
	rec := FallbackAttemptRecorderFrom(ctx)
	if rec == nil {
		return
	}
	value := fmt.Sprintf("%s · strategy=%s · candidates=%d · order=%s",
		comboName, strategy, len(candidates), strings.Join(ordered, ","))
	rec.RecordDecisionFactor(RouteDecisionFactor{
		Name:         "Combo routing",
		Value:        truncateDetailText(value, 300, "…"),
		Status:       "positive",
		Weight:       0.25,
		Contribution: 0.25,
	})
	if state := smartRouteStateFrom(ctx); state != nil {
		recordSmartRouteFactor(rec, state)
	}
	if prefs := providerPreferencesFromContext(ctx); prefs.active() {
		rec.RecordDecisionFactor(RouteDecisionFactor{
			Name:         "Client steer",
			Value:        "provider preferences reapplied over the strategy order",
			Status:       "neutral",
			Weight:       0.1,
			Contribution: 0.1,
		})
	}
}

// recordDirectRouteDecision records a direct (non-combo) dispatch's target.
func recordDirectRouteDecision(ctx context.Context, provider, model string) {
	rec := FallbackAttemptRecorderFrom(ctx)
	if rec == nil {
		return
	}
	rec.RecordDecisionFactor(RouteDecisionFactor{
		Name:         "Direct routing",
		Value:        fmt.Sprintf("%s/%s", provider, model),
		Status:       "neutral",
		Weight:       0.25,
		Contribution: 0.15,
	})
}

// recordSmartRouteFactor turns a System One routing state into a factor whose
// contribution is the confidence the router itself recorded.
func recordSmartRouteFactor(rec *FallbackAttemptRecorder, state *smartRouteState) {
	value := fmt.Sprintf("%s via %s", state.activeModel, state.via)
	contribution := 0.0
	if state.confidence >= 0 {
		value += fmt.Sprintf(" (confidence %.2f)", state.confidence)
		contribution = state.confidence
	}
	rec.RecordDecisionFactor(RouteDecisionFactor{
		Name:         "Smart router",
		Value:        value,
		Status:       "positive",
		Weight:       0.25,
		Contribution: contribution,
	})
}

// RouteDecision returns the request's recorded routing factors: the
// dispatch-time decisions, then the outcome factors built from the request's
// own recorded values (target, status, latency, cache, failover trail). Every
// number is recorded here, once, beside the row — the explain endpoint never
// recomputes any of it.
func (r *FallbackAttemptRecorder) RouteDecision(info *UsageLogInfo, status string, statusCode int, latencyMs int64) []RouteDecisionFactor {
	if r == nil {
		return nil
	}
	factors := r.routeDecisionSnapshot()
	if info != nil {
		factors = append(factors, providerTargetFactor(info))
	}
	factors = append(factors, outcomeFactor(status, statusCode), latencyFactor(latencyMs))
	if info != nil {
		factors = append(factors, cacheFactor(info.CacheSource))
	}
	for i, attempt := range r.Snapshot() {
		if attempt.StatusCode >= 400 || attempt.Error != "" {
			factors = append(factors, failoverFactor(i, attempt))
		}
	}
	return factors
}

func providerTargetFactor(info *UsageLogInfo) RouteDecisionFactor {
	parts := make([]string, 0, 2)
	if info.Provider != "" {
		parts = append(parts, info.Provider)
	}
	if info.Model != "" {
		parts = append(parts, info.Model)
	}
	value := strings.Join(parts, "/")
	status, contribution := "warning", 0.08
	if info.Provider != "" && info.Model != "" {
		status, contribution = "positive", 0.2
	}
	if value == "" {
		value = "unknown"
	}
	return RouteDecisionFactor{Name: "Provider target", Value: value, Status: status, Weight: 0.2, Contribution: contribution}
}

func outcomeFactor(status string, statusCode int) RouteDecisionFactor {
	f := RouteDecisionFactor{Name: "Request outcome", Value: status, Weight: 0.2}
	switch {
	case status == "success" || statusCode >= 200 && statusCode < 400:
		f.Status, f.Contribution = "positive", 0.2
	case status == "canceled":
		f.Status = "neutral"
	default:
		f.Status = "negative"
	}
	if statusCode > 0 {
		f.Value = fmt.Sprintf("%s (HTTP %d)", status, statusCode)
	}
	return f
}

func latencyFactor(latencyMs int64) RouteDecisionFactor {
	f := RouteDecisionFactor{
		Name: "Latency", Value: fmt.Sprintf("%dms", latencyMs),
		Status: "negative", Weight: 0.1, Contribution: 0.02,
	}
	switch {
	case latencyMs <= 5000:
		f.Status, f.Contribution = "positive", 0.1
	case latencyMs <= 15000:
		f.Status, f.Contribution = "warning", 0.05
	}
	return f
}

func cacheFactor(cacheSource string) RouteDecisionFactor {
	if cacheSource == "" {
		cacheSource = "upstream"
	}
	f := RouteDecisionFactor{Name: "Cache", Value: cacheSource, Status: "neutral", Weight: 0.05, Contribution: 0.025}
	if cacheSource == "semantic" {
		f.Status, f.Contribution = "positive", 0.05
	}
	return f
}

func failoverFactor(index int, attempt FallbackAttempt) RouteDecisionFactor {
	value := fmt.Sprintf("attempt %d: %s/%s", index+1, attempt.Provider, attempt.Model)
	if attempt.StatusCode > 0 {
		value += fmt.Sprintf(" → HTTP %d", attempt.StatusCode)
	}
	if attempt.Error != "" {
		value += " — " + attempt.Error
	}
	return RouteDecisionFactor{
		Name: "Failover", Value: truncateDetailText(value, 300, "…"),
		Status: "warning", Weight: 0.1, Contribution: 0.1,
	}
}
