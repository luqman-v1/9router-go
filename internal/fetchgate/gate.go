package fetchgate

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Gate serializes callers and enforces a minimum spacing between the slots it
// hands out. The zero value is unusable; call New.
type Gate struct {
	mu sync.Mutex
	// next is the earliest instant the next slot may start. Callers that find
	// it in the past take the slot immediately.
	next      time.Time
	minGap    time.Duration
	maxJitter time.Duration
}

// New returns a gate that spaces consecutive slots by at least minGap, plus a
// random [0, maxJitter] per slot. Non-positive values disable that half of the
// pacing: minGap 0 with a jitter still keeps bursts from being perfectly
// simultaneous.
//
// Jitter is additive rather than a window around minGap so minGap stays a hard
// floor that tests and operators can rely on.
func New(minGap, maxJitter time.Duration) *Gate {
	return &Gate{minGap: max(minGap, 0), maxJitter: max(maxJitter, 0)}
}

func (g *Gate) Acquire(ctx context.Context) error {
	start, now := g.reserve()
	if wait := start.Sub(now); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return fmt.Errorf("fetchgate.Acquire: %w", ctx.Err())
		}
	}
	return nil
}

func (g *Gate) reserve() (start, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now = time.Now()
	start = now
	if g.next.After(start) {
		start = g.next
	}
	g.next = start.Add(g.minGap + g.jitter())
	return start, now
}

func (g *Gate) jitter() time.Duration {
	if g.maxJitter <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(g.maxJitter) + 1))
}
