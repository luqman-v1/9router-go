package chat

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"testing"
)

// Issue #2709: the dispatch path records its routing decision as factors with
// the weights and contributions captured at record time, so the explain
// endpoint never recomputes them from live state.

func TestRecordRouteDecisionCapturesComboRouting(t *testing.T) {
	rec := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), rec)
	ctx = withSmartRouteState(ctx, &smartRouteState{
		comboName: "fast", sessionID: "s1", activeModel: "provider-a/model-x",
		via: "smart-choice", confidence: 0.87,
	})

	recordRouteDecision(ctx, "fast", "smart",
		[]string{"provider-a/model-x", "provider-b/model-y"},
		[]string{"provider-a/model-x", "provider-b/model-y"})

	factors := rec.routeDecisionSnapshot()
	if len(factors) != 2 {
		t.Fatalf("got %d factors, want 2 (combo routing + smart router): %+v", len(factors), factors)
	}

	combo := factors[0]
	if combo.Name != "Combo routing" || combo.Status != "positive" {
		t.Errorf("combo factor = %q/%q, want Combo routing/positive", combo.Name, combo.Status)
	}
	if combo.Weight != 0.25 || combo.Contribution != 0.25 {
		t.Errorf("combo weight/contribution = %v/%v, want 0.25/0.25", combo.Weight, combo.Contribution)
	}
	for _, want := range []string{"fast", "strategy=smart", "candidates=2", "provider-a/model-x"} {
		if !strings.Contains(combo.Value, want) {
			t.Errorf("combo factor value %q missing %q", combo.Value, want)
		}
	}

	smart := factors[1]
	if smart.Name != "Smart router" {
		t.Errorf("second factor = %q, want Smart router", smart.Name)
	}
	if !strings.Contains(smart.Value, "0.87") || !strings.Contains(smart.Value, "provider-a/model-x") {
		t.Errorf("smart factor value %q missing the recorded choice and confidence", smart.Value)
	}
	if smart.Contribution != 0.87 {
		t.Errorf("smart contribution = %v, want the recorded confidence 0.87", smart.Contribution)
	}
}

func TestRecordRouteDecisionWithoutSmartState(t *testing.T) {
	rec := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), rec)

	recordRouteDecision(ctx, "mixed", "cascade", []string{"a", "b"}, []string{"b", "a"})

	factors := rec.routeDecisionSnapshot()
	if len(factors) != 1 {
		t.Fatalf("got %d factors, want 1 (no smart state recorded): %+v", len(factors), factors)
	}
	if !strings.Contains(factors[0].Value, "strategy=cascade") || !strings.Contains(factors[0].Value, "order=b,a") {
		t.Errorf("combo factor value %q missing the recorded order", factors[0].Value)
	}
}

func TestDirectRouteDecisionRecordsFactor(t *testing.T) {
	rec := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), rec)

	recordDirectRouteDecision(ctx, "openai", "gpt-5")

	factors := rec.routeDecisionSnapshot()
	if len(factors) != 1 {
		t.Fatalf("got %d factors, want 1: %+v", len(factors), factors)
	}
	f := factors[0]
	if f.Name != "Direct routing" || f.Status != "neutral" || f.Weight != 0.25 || f.Contribution != 0.15 {
		t.Errorf("direct factor = %+v, want Direct routing/neutral/0.25/0.15", f)
	}
	if !strings.Contains(f.Value, "openai/gpt-5") {
		t.Errorf("direct factor value %q missing the target", f.Value)
	}
}

func TestRouteDecisionAppendsOutcomeFactors(t *testing.T) {
	rec := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), rec)
	rec.Record(FallbackAttempt{Provider: "other", Model: "m1", StatusCode: 429, Error: "rate limited", LatencyMs: 90})
	_ = ctx

	info := &UsageLogInfo{Provider: "openai", Model: "gpt-5", RequestedModel: "gpt-5", CacheSource: "semantic"}
	factors := rec.RouteDecision(info, "success", 200, 1200)

	wantNames := []string{"Provider target", "Request outcome", "Latency", "Cache", "Failover"}
	if len(factors) != len(wantNames) {
		t.Fatalf("got %d factors %v, want %v", len(factors), factorNames(factors), wantNames)
	}
	for i, want := range wantNames {
		if factors[i].Name != want {
			t.Errorf("factor[%d] = %q, want %q", i, factors[i].Name, want)
		}
	}

	outcome := factors[1]
	if outcome.Status != "positive" || outcome.Weight != 0.2 || outcome.Contribution != 0.2 {
		t.Errorf("outcome factor = %+v, want positive/0.2/0.2", outcome)
	}
	latency := factors[2]
	if latency.Status != "positive" || !strings.Contains(latency.Value, "1200ms") {
		t.Errorf("latency factor = %+v, want positive naming 1200ms", latency)
	}
	cache := factors[3]
	if cache.Status != "positive" || !strings.Contains(cache.Value, "semantic") {
		t.Errorf("cache factor = %+v, want positive naming semantic", cache)
	}
	failover := factors[4]
	if failover.Status != "warning" || !strings.Contains(failover.Value, "429") || !strings.Contains(failover.Value, "other/m1") {
		t.Errorf("failover factor = %+v, want warning naming the 429 attempt", failover)
	}
}

func TestRouteDecisionFailureOutcomeIsNegative(t *testing.T) {
	rec := NewFallbackAttemptRecorder()
	factors := rec.RouteDecision(&UsageLogInfo{Provider: "openai", Model: "gpt-5"}, "error", 502, 20000)

	if factors[1].Status != "negative" || factors[1].Contribution != 0 {
		t.Errorf("outcome factor = %+v, want negative with zero contribution", factors[1])
	}
	if factors[2].Status != "negative" {
		t.Errorf("latency factor = %+v, want negative above 15s", factors[2])
	}
}

func TestRequestDetailRowCarriesRouteDecision(t *testing.T) {
	row := requestDetailRow{
		ID: "1750000000-gpt-5",
		Decision: []RouteDecisionFactor{
			{Name: "Combo routing", Value: "fast", Status: "positive", Weight: 0.25, Contribution: 0.25},
		},
	}
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"routeDecision":[{"name":"Combo routing","value":"fast","status":"positive","weight":0.25,"contribution":0.25}]`) {
		t.Errorf("stored row lost the recorded decision factors: %s", b)
	}

	empty, err := json.Marshal(requestDetailRow{ID: "x"})
	if err != nil {
		t.Fatalf("marshal empty row: %v", err)
	}
	if strings.Contains(string(empty), "routeDecision") {
		t.Errorf("a row with no recorded decision must not carry the key: %s", empty)
	}
}

func factorNames(factors []RouteDecisionFactor) []string {
	names := make([]string, 0, len(factors))
	for _, f := range factors {
		names = append(names, f.Name)
	}
	return names
}
