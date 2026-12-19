package chat

import (
	"context"
	"errors"
	"testing"

	"9router/proxy/internal/db"
)

// Model-intelligence tie-break (issue #2678): the synced score breaks exact
// ties of the client's requested metric, strictly behind it. This file names
// no new package symbol: the intelligence reaches the snapshot through the
// fake's GetIntelligenceScores method, which the pristine base tree's load()
// never calls, so the whole file compiles there and fails BEHAVIOURALLY (no
// tie-break happens) — that run is the before-evidence.

// intelFake feeds one snapshot fold: latency aggregates plus the
// intelligence index, with a fail switch for the degraded read.
type intelFake struct {
	latency []db.ModelLatencyAgg
	intel   map[string]float64
	err     error
}

func (f *intelFake) GetModelLatency() ([]db.ModelLatencyAgg, error) {
	return f.latency, nil
}

func (f *intelFake) GetModelTPSSince(_ context.Context, _ string) (map[string]float64, error) {
	return nil, nil
}

func (f *intelFake) GetIntelligenceScores(_ context.Context, _ string) (map[string]float64, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.intel, nil
}

func loadSnap(t *testing.T, f *intelFake) sortMetrics {
	t.Helper()
	var snap sortMetrics
	snap.load(f)
	return snap
}

func TestSortEntriesByMetricBreaksTiesByIntelligence(t *testing.T) {
	// Both candidates are unmeasured on the metric: with no intelligence
	// they keep the stored order; with it, the better-scored model leads.
	snap := loadSnap(t, &intelFake{intel: map[string]float64{"kimi-k2": 0.9, "glm-5": 0.6}})
	got := sortEntriesByMetric([]string{"moonshot/glm-5", "moonshotai/kimi-k2"}, nil, sortMetricLatency, snap)
	if len(got) != 2 || got[0] != "moonshotai/kimi-k2" {
		t.Fatalf("ranked = %v, want kimi-k2 (score 0.9) ahead of glm-5 (0.6)", got)
	}
}

func TestSortEntriesByMetricIntelligenceNeverOutranksTheMetric(t *testing.T) {
	// glm-5 is measured twice as fast: the metric decides, intelligence
	// only breaks exact ties.
	snap := loadSnap(t, &intelFake{
		latency: []db.ModelLatencyAgg{
			{Provider: "moonshotai", Model: "kimi-k2", TotalMs: 900},
			{Provider: "moonshot", Model: "glm-5", TotalMs: 400},
		},
		intel: map[string]float64{"kimi-k2": 0.99, "glm-5": 0.1},
	})
	got := sortEntriesByMetric([]string{"moonshotai/kimi-k2", "moonshot/glm-5"}, nil, sortMetricLatency, snap)
	if len(got) != 2 || got[0] != "moonshot/glm-5" {
		t.Fatalf("ranked = %v, want the faster glm-5 first despite the lower score", got)
	}
}

func TestSortEntriesByMetricEqualMetricBreaksByIntelligence(t *testing.T) {
	// Identical latency: the tie is the intelligence's to break.
	snap := loadSnap(t, &intelFake{
		latency: []db.ModelLatencyAgg{
			{Provider: "moonshotai", Model: "kimi-k2", TotalMs: 700},
			{Provider: "moonshot", Model: "glm-5", TotalMs: 700},
		},
		intel: map[string]float64{"kimi-k2": 0.8, "glm-5": 0.5},
	})
	got := sortEntriesByMetric([]string{"moonshot/glm-5", "moonshotai/kimi-k2"}, nil, sortMetricLatency, snap)
	if len(got) != 2 || got[0] != "moonshotai/kimi-k2" {
		t.Fatalf("ranked = %v, want the higher-scored kimi-k2 to win the tie", got)
	}
}

func TestSortEntriesByMetricUnscoredTiesKeepStoredOrder(t *testing.T) {
	// A failed intelligence read: a metric tie degrades to the stored
	// order — the documented pre-intelligence behavior.
	snap := loadSnap(t, &intelFake{
		latency: []db.ModelLatencyAgg{
			{Provider: "moonshotai", Model: "kimi-k2", TotalMs: 700},
			{Provider: "moonshot", Model: "glm-5", TotalMs: 700},
		},
		err: errors.New("db down"),
	})
	got := sortEntriesByMetric([]string{"moonshot/glm-5", "moonshotai/kimi-k2"}, nil, sortMetricLatency, snap)
	if len(got) != 2 || got[0] != "moonshot/glm-5" {
		t.Fatalf("ranked = %v, want the stored order kept when nothing is scored", got)
	}
}

func TestSortEntriesByMetricVersionBridgeMatches(t *testing.T) {
	// The leaderboard measured kimi-k2; the candidate is kimi-k2.6. The
	// bridging rule (exact → version strip → prefix) applies at ordering
	// time, model-keyed, never provider-keyed (§3: no cross-provider
	// aliasing — the score qualifies the model, it never re-homes it).
	snap := loadSnap(t, &intelFake{intel: map[string]float64{"kimi-k2": 0.9, "glm-5": 0.2}})
	got := sortEntriesByMetric([]string{"moonshot/glm-5.1", "moonshotai/kimi-k2.6"}, nil, sortMetricLatency, snap)
	if len(got) != 2 || got[0] != "moonshotai/kimi-k2.6" {
		t.Fatalf("ranked = %v, want kimi-k2.6 matched onto the kimi-k2 score", got)
	}
}
