package chat

import (
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// rotationFixture is one rotation pool: c1 is the least recently used, c3 the
// most recently used incumbent, and c3's consecutive count sits at the sticky
// limit, so the pick is the rotation choice rather than the sticky keep.
func rotationFixture() []*models.ProviderConnection {
	stamp := func(s string) *string { return &s }
	count := func(n int) *int { return &n }
	return []*models.ProviderConnection{
		{ID: "conn-old-slow", LastUsedAt: stamp("2026-01-01T00:00:00Z")},
		{ID: "conn-new-fast", LastUsedAt: stamp("2026-01-01T00:01:00Z")},
		{ID: "conn-incumbent", LastUsedAt: stamp("2026-01-01T00:02:00Z"), ConsecutiveUseCount: count(1)},
	}
}

func TestRotationWeightedPickBeatsNaiveLRUOnSeededLatencies(t *testing.T) {
	resetLatencySamples()
	// The naive LRU pick takes conn-old-slow: it carries the oldest stamp.
	recordConnectionLatency("conn-old-slow", 900)
	recordConnectionLatency("conn-new-fast", 100)

	h := NewChatHandler(nil)
	strat := db.ProviderStrategy{RotateStrategy: "round-robin", StickyLimit: 1}

	got := h.ApplyConnectionStrategy(rotationFixture(), strat)
	if got[0].ID != "conn-new-fast" {
		t.Fatalf("weighted pick must prefer the measured-faster key, got %s", got[0].ID)
	}
	// Deterministic: the same pool picks the same winner every time.
	for i := range 25 {
		again := h.ApplyConnectionStrategy(rotationFixture(), strat)
		if again[0].ID != "conn-new-fast" {
			t.Fatalf("call %d: weighted pick drifted to %s", i, again[0].ID)
		}
	}
}

func TestRotationWeightedPickTieBreaksLeastRecentlyUsed(t *testing.T) {
	resetLatencySamples()
	recordConnectionLatency("conn-old-slow", 500)
	recordConnectionLatency("conn-new-fast", 500)

	h := NewChatHandler(nil)
	strat := db.ProviderStrategy{RotateStrategy: "round-robin", StickyLimit: 1}

	got := h.ApplyConnectionStrategy(rotationFixture(), strat)
	if got[0].ID != "conn-old-slow" {
		t.Fatalf("equal latency must rotate to the oldest stamp, got %s", got[0].ID)
	}
}

func TestRotationLatencyFreePoolBehavesAsToday(t *testing.T) {
	resetLatencySamples()

	h := NewChatHandler(nil)
	strat := db.ProviderStrategy{RotateStrategy: "round-robin", StickyLimit: 1}

	got := h.ApplyConnectionStrategy(rotationFixture(), strat)
	wantOrder := []string{"conn-old-slow", "conn-new-fast", "conn-incumbent"}
	for i, want := range wantOrder {
		if got[i].ID != want {
			t.Fatalf("slot %d = %s, want %s (fail-open must match today's LRU order)", i, got[i].ID, want)
		}
	}
}

func TestRotationStickyWindowIsNotOverriddenByLatency(t *testing.T) {
	resetLatencySamples()
	// The incumbent has spent no part of its window, so stickiness wins
	// even though another key measures faster.
	recordConnectionLatency("conn-new-fast", 100)

	h := NewChatHandler(nil)
	strat := db.ProviderStrategy{RotateStrategy: "round-robin", StickyLimit: 3}

	got := h.ApplyConnectionStrategy(rotationFixture(), strat)
	if got[0].ID != "conn-incumbent" {
		t.Fatalf("inside the sticky window the incumbent must be kept, got %s", got[0].ID)
	}
}
