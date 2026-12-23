package middleware

import (
	"sync/atomic"
)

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

func (rl *RateLimiter) keyBusy(keyID string) bool {
	counter, exists := rl.active[keyID]
	if !exists || counter == nil {
		return false
	}
	return atomic.LoadInt32(counter) > 0
}
