package chat

import "testing"

// TestFallbackAttemptRecorder_EmptyRecorderSnapshotsNil pins the half of the lazy
// slice that could have broken a caller: a recorder that has recorded nothing
// answers a snapshot with nil, exactly as a fresh recorder with an empty slice
// did before. Both call sites guard on len > 0 and the row field is omitempty,
// so an empty recorder must stay indistinguishable from a fresh one.
func TestFallbackAttemptRecorder_EmptyRecorderSnapshotsNil(t *testing.T) {
	r := NewFallbackAttemptRecorder()
	if got := r.Snapshot(); got != nil {
		t.Fatalf("an untouched recorder snapshotted %+v, want nil", got)
	}
	// And after one attempt the slice exists, bounded and ordered, exactly as
	// the eager version's was.
	r.Record(FallbackAttempt{ConnectionID: "c1", StatusCode: 500})
	r.Record(FallbackAttempt{ConnectionID: "c2", StatusCode: 503})
	got := r.Snapshot()
	if len(got) != 2 {
		t.Fatalf("snapshot = %d attempts, want 2", len(got))
	}
	if got[0].ConnectionID != "c1" || got[1].ConnectionID != "c2" {
		t.Fatalf("order changed: %+v", got)
	}
	// The bound is still the same one the eager slice carried.
	for range maxFallbackAttempts + 5 {
		r.Record(FallbackAttempt{ConnectionID: "filler"})
	}
	if got := r.Snapshot(); len(got) != maxFallbackAttempts {
		t.Fatalf("bound changed: %d attempts, want %d", len(got), maxFallbackAttempts)
	}
}

// escapeSink keeps the recorder alive across calls, which is what the real
// path's context store does. Without it the compiler stack-allocates the
// recorder and the benchmark would report a win that does not exist.
var escapeSink *FallbackAttemptRecorder

// BenchmarkFallbackAttemptRecorderNoAttempt measures the common case: a request
// that never falls back. Before the lazy slice this was 1056 B/op and 2 allocs.
func BenchmarkFallbackAttemptRecorderNoAttempt(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		escapeSink = NewFallbackAttemptRecorder()
	}
}

// BenchmarkFallbackAttemptRecorderWithAttempt measures the fallback case: the
// slice is allocated on first Record and pays the same cost the eager version
// paid up front.
func BenchmarkFallbackAttemptRecorderWithAttempt(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		r := NewFallbackAttemptRecorder()
		r.Record(FallbackAttempt{ConnectionID: "c", Account: "a", Provider: "p", Model: "m", StatusCode: 500, LatencyMs: 12})
		_ = r.Snapshot()
	}
}
