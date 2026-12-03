package usagetracker

import (
	"runtime"
	"testing"
)

// BytesPerPush reports how many bytes one push allocates in the steady state.
// A full 50-entry ring array is ~7.2KB, so that is the number the fix removes;
// what legitimately remains is the broadcast timer (hundreds of bytes).
func bytesPerPush(t *testing.T, warmup, runs int, push func()) float64 {
	t.Helper()
	for range warmup {
		push()
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		push()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestPushRecentPrependsInPlaceWithoutAllocating pins the ring's steady-state
// shape: a push at capacity must shift the existing entries one slot down in
// the same backing array and drop the oldest, not allocate a fresh 50-entry
// slice and copy every entry into it. The prepend is on the per-request usage
// path, so the old form paid a 50-element allocation plus 49 struct copies on
// every single request.
func TestPushRecentPrependsInPlaceWithoutAllocating(t *testing.T) {
	tracker := NewTracker()
	var counter int
	push := func() {
		counter++
		tracker.PushRecent(RecentRequest{
			Model:        "m",
			Provider:     "p",
			PromptTokens: counter,
			Status:       "success",
		}, nil)
	}

	// Fill the ring past its capacity so the steady state is what is measured.
	for range ringCap * 2 {
		push()
	}
	recent := tracker.GetRecent()
	if len(recent) != ringCap {
		t.Fatalf("ring holds %d entries, want the cap %d", len(recent), ringCap)
	}
	// Newest first: the last push is at the head, the oldest survives at the tail.
	if recent[0].PromptTokens != ringCap*2 {
		t.Errorf("newest entry is %d, want %d", recent[0].PromptTokens, ringCap*2)
	}
	if recent[ringCap-1].PromptTokens != ringCap+1 {
		t.Errorf("oldest surviving entry is %d, want %d (the cap-th)", recent[ringCap-1].PromptTokens, ringCap+1)
	}

	// One ring array is 50 entries (~7.2KB); a push must not allocate anything
	// close to that. The broadcast timer is the only allocation left.
	perPush := bytesPerPush(t, 20, 500, push)
	const maxBytes = 2 * 1024
	if perPush > maxBytes {
		t.Fatalf("a steady-state push allocated %.0f bytes, want < %d — the ring still reallocates its backing array per request", perPush, maxBytes)
	}
}

// TestPushRecentKeepsOrderBelowCapacity covers the growth path: a ring that is
// still filling must keep newest-first order too, since the in-place shift and
// the append-then-shift path share that contract.
func TestPushRecentKeepsOrderBelowCapacity(t *testing.T) {
	tracker := NewTracker()
	for i := range 5 {
		tracker.PushRecent(RecentRequest{PromptTokens: i}, nil)
	}
	recent := tracker.GetRecent()
	if len(recent) != 5 {
		t.Fatalf("ring holds %d entries, want 5", len(recent))
	}
	for i, want := range []int{4, 3, 2, 1, 0} {
		if recent[i].PromptTokens != want {
			t.Fatalf("entry %d is %d, want %d", i, recent[i].PromptTokens, want)
		}
	}
}

// TestPushRecentEmptyRingDoesNotPanic guards the shift's index arithmetic on
// the very first push, where the slice has no entries to move.
func TestPushRecentEmptyRingDoesNotPanic(t *testing.T) {
	tracker := NewTracker()
	tracker.PushRecent(RecentRequest{PromptTokens: 7}, nil)
	if got := tracker.GetRecent(); len(got) != 1 || got[0].PromptTokens != 7 {
		t.Fatalf("first push produced %+v", got)
	}
}
