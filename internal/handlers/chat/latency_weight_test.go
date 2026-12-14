package chat

import (
	"math"
	"testing"

	"9router/proxy/internal/models"
)

func resetLatencySamples() {
	latencySampleMu.Lock()
	latencySamples = make(map[string]*latencySample)
	latencySampleMu.Unlock()
}

func TestRecordConnectionLatencyFoldsEWMA(t *testing.T) {
	resetLatencySamples()
	recordConnectionLatency("conn-ewma", 100)
	recordConnectionLatency("conn-ewma", 200)

	got, ok := connectionLatencyMs("conn-ewma")
	if !ok {
		t.Fatal("expected a sample for conn-ewma")
	}
	want := 100 + latencyEWMAAlpha*(200-100)
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("ewma = %v, want %v", got, want)
	}
}

func TestRecordConnectionLatencyIgnoresSignalFreeCalls(t *testing.T) {
	resetLatencySamples()
	recordConnectionLatency("", 100)
	recordConnectionLatency("conn-zero", 0)
	recordConnectionLatency("conn-neg", -5)

	if _, ok := connectionLatencyMs(""); ok {
		t.Error("an empty connection id must not create a sample")
	}
	for _, id := range []string{"conn-zero", "conn-neg"} {
		if _, ok := connectionLatencyMs(id); ok {
			t.Errorf("%s must not create a sample", id)
		}
	}
}

func TestPickLatencyWeightedFailOpenWithoutSamples(t *testing.T) {
	resetLatencySamples()
	conns := []*models.ProviderConnection{{ID: "a"}, {ID: "b"}}
	if w := pickLatencyWeighted(conns); w != -1 {
		t.Fatalf("no samples must weigh nothing, got winner %d", w)
	}
}

func TestPickLatencyWeightedLowestLatencyWins(t *testing.T) {
	resetLatencySamples()
	recordConnectionLatency("slow", 900)
	recordConnectionLatency("fast", 100)

	conns := []*models.ProviderConnection{{ID: "slow"}, {ID: "fast"}}
	if w := pickLatencyWeighted(conns); w != 1 {
		t.Fatalf("lowest latency must win, got index %d", w)
	}
}

func TestPickLatencyWeightedTieBreaksLeastRecentlyUsed(t *testing.T) {
	resetLatencySamples()
	older := "2026-01-01T00:00:00Z"
	newer := "2026-01-01T00:01:00Z"
	recordConnectionLatency("old", 500)
	recordConnectionLatency("new", 500)

	conns := []*models.ProviderConnection{
		{ID: "new", LastUsedAt: &newer},
		{ID: "old", LastUsedAt: &older},
	}
	if w := pickLatencyWeighted(conns); w != 1 {
		t.Fatalf("equal latency must fall back to LRU order, got index %d", w)
	}
}

func TestPickLatencyWeightedSkipsNilAndUnmeasured(t *testing.T) {
	resetLatencySamples()
	recordConnectionLatency("measured", 250)

	conns := []*models.ProviderConnection{nil, {ID: "unmeasured"}, {ID: "measured"}}
	if w := pickLatencyWeighted(conns); w != 2 {
		t.Fatalf("only a measured key is a candidate, got index %d", w)
	}
}
