package middleware

// The per-key state bound: the sweep that keeps the limiter's maps from
// growing without limit when a fleet mints a key per caller.

import (
	"sync/atomic"
)

// evictIfNeededLocked bounds the per-key state so a fleet that mints a key per
// caller cannot grow the limiter's maps without limit. It uses the RPM window
// map's size as the trigger, because that is the map every rate-limited request
// touches, then drops matching entries from every map the same key could occupy
// (window, TPM bucket, concurrency counter, wake channel).
//
// The one entry it never drops is a key that currently holds a concurrency
// slot: removing its counter or its wake channel would either lose a slot (the
// count restarts at zero while the request is still running) or strand a
// parked waiter. An in-flight key is by definition recent, so skipping it
// cannot defeat the bound — the next call evicts it once it drains.
//
// The trigger counts BOTH the window map and the concurrency map. An earlier
// version triggered on rl.windows alone, which left the IP concurrency path
// unbounded: AcquireIP with concurrency-only limits takes acquireScoped ->
// tryAdmitSpans -> activeCounterLocked, creates active[ip], and returns without
// ever recording a stamp, so no window entry exists and the sweep never fired.
// A probe with 5000 distinct IPs and maxKeys=20 left 5000 live active entries.
// Counting the union of the two maps restores the bound AGENTS.md §4.G requires.
//
// Must be called with rl.mu held.
func (rl *RateLimiter) evictIfNeededLocked(keep string) {
	if len(rl.windows)+len(rl.active) < rl.maxKeys {
		return
	}
	target := rl.maxKeys * 9 / 10
	// Walk the union: a key can hold an active counter with no window entry
	// (IP concurrency-only) or a window with no counter (RPM-only).
	seen := make(map[string]struct{}, len(rl.windows)+len(rl.active))
	candidates := make([]string, 0, len(rl.windows)+len(rl.active))
	for k := range rl.windows {
		seen[k] = struct{}{}
		candidates = append(candidates, k)
	}
	for k := range rl.active {
		if _, ok := seen[k]; !ok {
			candidates = append(candidates, k)
		}
	}
	remaining := len(candidates)
	for _, k := range candidates {
		if remaining <= target {
			break
		}
		// Never evict the key whose admit is in progress: its window is about
		// to be stamped by the caller, and reclaiming it here would let the
		// stamp land in a fresh window and over-admit.
		if k == keep {
			continue
		}
		if rl.keyBusy(k) {
			continue
		}
		// A key with parked waiters is not idle: dropping its queue or wake
		// timer would strand those callers. They hold no concurrency slot, so
		// keyBusy does not cover them; skip them explicitly.
		if q, ok := rl.queues[k]; ok && len(q.waiters) > 0 {
			continue
		}
		delete(rl.windows, k)
		delete(rl.tokens, k)
		delete(rl.active, k)
		delete(rl.queues, k)
		if timer, ok := rl.windowTimers[k]; ok {
			timer.Stop()
			delete(rl.windowTimers, k)
		}
		remaining--
	}
}

// keyBusy reports whether a key currently holds a concurrency slot. Must be
// called with rl.mu held.
func (rl *RateLimiter) keyBusy(keyID string) bool {
	counter, exists := rl.active[keyID]
	if !exists || counter == nil {
		return false
	}
	return atomic.LoadInt32(counter) > 0
}
