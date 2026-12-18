package budget

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSessionCountersChargeAndRead pins the counter basics (#2721): a charge
// lands on the pair that made it and not on its neighbours, reads of unknown
// sessions are zero, and a non-positive charge is ignored.
func TestSessionCountersChargeAndRead(t *testing.T) {
	ChargeSession("sk-a", "sess-1", 250_000)
	ChargeSession("sk-a", "sess-1", 250_000)
	ChargeSession("sk-b", "sess-1", 999_000) // same session, other key
	ChargeSession("sk-a", "sess-1", 0)       // free turn: no charge
	ChargeSession("sk-a", "sess-1", -5)      // nonsense: ignored

	if got := SessionUsageFor("sk-a", "sess-1"); got.Micros != 500_000 {
		t.Errorf("sess-1 micros = %d, want 500000", got.Micros)
	}
	if got := SessionUsageFor("sk-b", "sess-1"); got.Micros != 999_000 {
		t.Errorf("other-key micros = %d, want 999000", got.Micros)
	}
	if got := SessionUsageFor("sk-a", "sess-unknown"); got != (SessionUsage{}) {
		t.Errorf("unknown session = %+v, want zero", got)
	}
	if got := SessionUsageFor("", "sess-1"); got != (SessionUsage{}) {
		t.Errorf("keyless read = %+v, want zero", got)
	}
}

// TestAdmitSessionIterationCapsAtomically pins the iteration cap: admits up
// to the ceiling, refuses at it, and the refusal is stable under retries
// because a refused check never charges.
func TestAdmitSessionIterationCapsAtomically(t *testing.T) {
	const max = 3
	for i := 0; i < max; i++ {
		if !AdmitSessionIteration("sk-iter", "sess-cap", max) {
			t.Fatalf("admission %d refused, want admitted", i+1)
		}
	}
	if got := SessionUsageFor("sk-iter", "sess-cap").Iterations; got != max {
		t.Fatalf("iterations = %d, want %d", got, max)
	}
	for i := 0; i < 2; i++ {
		if AdmitSessionIteration("sk-iter", "sess-cap", max) {
			t.Fatalf("refused admission %d wrongly admitted", i+1)
		}
	}
	if got := SessionUsageFor("sk-iter", "sess-cap").Iterations; got != max {
		t.Errorf("refusals charged: iterations = %d, want %d", got, max)
	}
	// An unarmed cap (max <= 0) always admits and charges nothing.
	if !AdmitSessionIteration("sk-iter", "sess-cap", 0) {
		t.Error("unarmed cap refused")
	}
	if !AdmitSessionIteration("sk-iter", "sess-other", -1) {
		t.Error("negative cap refused")
	}
}

// TestAdmitSessionIterationConcurrent proves the check and the charge share
// one critical section: exactly max of the racing requests get in.
func TestAdmitSessionIterationConcurrent(t *testing.T) {
	const max, workers = 5, 32
	var wg sync.WaitGroup
	var admitted atomic.Int64
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if AdmitSessionIteration("sk-race", "sess-race", max) {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := admitted.Load(); got != max {
		t.Errorf("admitted = %d, want %d", got, max)
	}
}

// TestSessionIdleEviction pins the freshness rule: a pair idle past the TTL
// reads as a fresh window, so the map is bounded and an agent that returns
// after a long pause starts over instead of hitting a stale cap.
func TestSessionIdleEviction(t *testing.T) {
	old := sessionIdleEvictTTL
	sessionIdleEvictTTL = time.Nanosecond
	t.Cleanup(func() { sessionIdleEvictTTL = old })

	ChargeSession("sk-evict", "sess-old", 100)
	time.Sleep(2 * time.Millisecond)
	if got := SessionUsageFor("sk-evict", "sess-old"); got.Micros != 0 {
		t.Errorf("idle session read = %+v, want a fresh (zero) window", got)
	}
	// The evicted pair starts over rather than refusing on stale state.
	if !AdmitSessionIteration("sk-evict", "sess-old", 1) {
		t.Error("fresh window refused the first iteration")
	}
}

// TestSessionDimShape pins the hold dimension: canonical over the pair, and
// distinct from the other dimensions so a session hold can never be read by
// a key or tag budget.
func TestSessionDimShape(t *testing.T) {
	dim := SessionDim("sk-dim", "sess-dim")
	if dim != "session\x1fsk-dim\x1fsess-dim" {
		t.Errorf("dim = %q, want the canonical key/session spelling", dim)
	}
	if SessionDim("sk-dim", "other") == dim {
		t.Error("a different session must not share the dim")
	}
}
