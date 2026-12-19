package chat

import (
	"context"
	"testing"

	"9router/proxy/internal/db"
)

// fakeSortSource counts its reads so the cache's expiry is observed
// rather than assumed: the whole point of the snapshot is that a burst
// of steered requests folds the ring once per window, not once each.
type fakeSortSource struct {
	latencyCalls int
	tpsCalls     int
	intelCalls   int
	latency      []db.ModelLatencyAgg
	tps          map[string]float64
	intel        map[string]float64
}

func (f *fakeSortSource) GetModelLatency() ([]db.ModelLatencyAgg, error) {
	f.latencyCalls++
	return f.latency, nil
}

func (f *fakeSortSource) GetModelTPSSince(_ context.Context, _ string) (map[string]float64, error) {
	f.tpsCalls++
	return f.tps, nil
}

// GetIntelligenceScores carries the synced model-intelligence index into
// the snapshot (issue #2678); the cache test reads it as part of the same
// fold. intelCalls lets a test observe the read like the other two.
func (f *fakeSortSource) GetIntelligenceScores(_ context.Context, _ string) (map[string]float64, error) {
	f.intelCalls++
	return f.intel, nil
}

func TestNormalizeSort(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"price", sortMetricPrice},
		{"LATENCY", sortMetricLatency},
		{"  Throughput  ", sortMetricThroughput},
		// A misspelled metric reads exactly like an absent one: the
		// fail-open shape the ceiling uses for a malformed axis.
		{"throughpu", ""},
		{"", ""},
		{"none", ""},
	}
	for _, tt := range tests {
		if got := normalizeSort(tt.in); got != tt.want {
			t.Errorf("normalizeSort(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSortCandidatesPrice(t *testing.T) {
	// Prices off the gateway's own table: gpt-5 is 1.25/10 (blended
	// 5.625), deepseek-chat is 0.14/0.28 (blended 0.21). The unknown
	// model has no price row and must rank after every priced one —
	// sort ranks, it never removes.
	candidates := []string{"openai/gpt-5", "custom/nowhere-model", "deepseek/deepseek-chat"}
	got := sortEntriesByMetric(candidates, nil, sortMetricPrice, sortMetrics{})
	want := []string{"deepseek/deepseek-chat", "openai/gpt-5", "custom/nowhere-model"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked = %v, want %v", got, want)
		}
	}
}

func TestSortTailKeepsOrderHead(t *testing.T) {
	// The client pinned openai first: order is the highest-priority
	// rule, so the pinned head survives even when the metric would rank
	// it last, and sort only ranks the tail behind it.
	entries := []string{"deepseek/deepseek-chat", "openai/gpt-5"}
	got := sortTailByMetric(entries, []string{"openai"}, nil, sortMetricPrice, sortMetrics{})
	if len(got) != 2 || got[0] != "openai/gpt-5" {
		t.Fatalf("pinned head lost: %v", got)
	}
	if got[1] != "deepseek/deepseek-chat" {
		t.Errorf("tail = %q, want the deepseek member", got[1])
	}
}

func TestSortTailByMetricUnknownRankLastStably(t *testing.T) {
	// No measurements at all: every candidate ranks unknown and the
	// list comes back exactly as the strategy ordered it. A client
	// asking to sort must never see its list shuffled beyond the
	// ranking, so a cold router degrades to a no-op, never a shuffle.
	entries := []string{"openai/gpt-5", "groq/llama", "deepseek/deepseek-chat"}
	got := sortTailByMetric(entries, nil, nil, sortMetricLatency, sortMetrics{})
	for i := range entries {
		if got[i] != entries[i] {
			t.Fatalf("cold latency snapshot reordered the list: %v", got)
		}
	}
	// Two measured, one not: the unmeasured one falls to the end and
	// keeps its relative place among the measured ties (stable).
	measured := sortMetrics{latency: map[string]float64{
		"openai|gpt-5": 900,
		"groq|llama":   300,
	}}
	got = sortTailByMetric(entries, nil, nil, sortMetricLatency, measured)
	// groq(300) < openai(900); deepseek has no latency row in the
	// snapshot, so it ranks unmeasured and falls to the end — no
	// entry is dropped for having no data.
	want := []string{"groq/llama", "openai/gpt-5", "deepseek/deepseek-chat"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("latency ranking = %v, want %v", got, want)
		}
	}
}

func TestSortMetricsThroughputRanksHighestFirst(t *testing.T) {
	// value() returns lower-is-better for every metric, so throughput
	// is negated: the check that the sign is flipped lives here.
	m := sortMetrics{tps: map[string]float64{
		"slow|model": 40,
		"fast|model": 120,
	}}
	fast, ok := m.value(sortMetricThroughput, "fast", "model")
	if !ok {
		t.Fatal("fast pair reported unmeasured")
	}
	slow, ok := m.value(sortMetricThroughput, "slow", "model")
	if !ok {
		t.Fatal("slow pair reported unmeasured")
	}
	if !(fast < slow) {
		t.Fatalf("fast value = %v, slow = %v; the ascending sort must place the faster pair first, so fast must be lower", fast, slow)
	}
	if _, ok := m.value(sortMetricThroughput, "missing", "model"); ok {
		t.Error("an unmeasured throughput pair reported a value")
	}
}

func TestSortSnapshotCacheServesOneFoldPerWindow(t *testing.T) {
	src := &fakeSortSource{
		latency: []db.ModelLatencyAgg{{Provider: "openai", Model: "gpt-5", TotalMs: 500}},
		tps:     map[string]float64{"gpt-5 (openai)": 90},
	}
	h := &ChatHandler{}

	first := h.sortSnapshot(src)
	if src.latencyCalls != 1 || src.tpsCalls != 1 {
		t.Fatalf("first snapshot read %d latency + %d tps folds, want 1+1", src.latencyCalls, src.tpsCalls)
	}
	if got := first.latency["openai|gpt-5"]; got != 500 {
		t.Errorf("latency snapshot = %v, want the mean the fold returned", got)
	}
	if got := first.tps["openai|gpt-5"]; got != 90 {
		t.Errorf("tps snapshot = %v, want the model (provider) spelling remapped onto the provider|model key", got)
	}

	second := h.sortSnapshot(src)
	if second.latency["openai|gpt-5"] != 500 {
		t.Error("cached snapshot lost the latency row")
	}
	if src.latencyCalls != 1 || src.tpsCalls != 1 {
		t.Fatalf("second snapshot re-folded: %d latency + %d tps calls, want the TTL cache to serve it", src.latencyCalls, src.tpsCalls)
	}

	// Past the TTL the next request re-folds: ranking must not serve
	// hour-old latency as current.
	h.sortSnapAt = h.sortSnapAt.Add(-2 * providerSortMetricsTTL)
	_ = h.sortSnapshot(src)
	if src.latencyCalls != 2 {
		t.Fatalf("expired snapshot did not re-fold: %d latency calls, want 2", src.latencyCalls)
	}
}

func TestProviderSortMetricsSkipsTheDatabaseForPrice(t *testing.T) {
	// price reads the in-memory table, so a price-ranked request never
	// folds the ring; load failure must not invent a latency rank for
	// it either.
	h := &ChatHandler{Repo: nil}
	snap := h.providerSortMetrics(sortMetricPrice)
	if len(snap.latency) != 0 || len(snap.tps) != 0 {
		t.Fatalf("price metric built a database snapshot: %+v", snap)
	}
	if v, ok := snap.value(sortMetricPrice, "deepseek", "deepseek-chat"); !ok || v <= 0 {
		t.Fatalf("price rank for deepseek-chat = %v (ok=%v), want its blended table rate", v, ok)
	}
}

func TestSortSnapshotIsInertWithoutSource(t *testing.T) {
	h := &ChatHandler{}
	snap := h.sortSnapshot(nil)
	if len(snap.latency) != 0 || len(snap.tps) != 0 {
		t.Fatalf("nil source built a snapshot: %+v", snap)
	}
}
