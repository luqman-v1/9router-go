package middleware

// The admission core: the non-blocking gate, the FIFO queue and the window
// arithmetic that decides whether a request may proceed.

import (
	"context"
	"sync/atomic"
	"time"
)

func (rl *RateLimiter) Check(keyID string, rpm, tpm, concurrency int, promptTokens int) (bool, int, string) {
	return rl.CheckWithWindows(keyID, rpm, 0, 0, tpm, concurrency, promptTokens)
}

// CheckWithWindows is Check with the hourly and daily request ceilings the
// key's plan or columns may carry. It exists as a separate method so every
// existing caller keeps the two-window signature; a caller that knows the full
// limit set uses this one.
func (rl *RateLimiter) CheckWithWindows(keyID string, rpm, rph, rpd, tpm, concurrency, promptTokens int) (bool, int, string) {
	spans := spansFor(rpm, rph, rpd, rl.window)
	// Request windows and concurrency share the one admit test Acquire uses, so
	// a key that Check refuses is exactly a key that would have to queue. The
	// scope names which axis tripped, for the metric label.
	if !rl.tryAdmitSpans(keyID, spans, concurrency) {
		if concurrency > 0 && rl.concurrencyFull(keyID, concurrency) {
			return false, 1, "concurrency"
		}
		axis := rl.blockedAxis(keyID, spans)
		return false, rl.windowRetryAfter(keyID, spans, axis), axis
	}

	// TPM is not part of admission: a token bucket is not queueable, so it is
	// charged (and may refuse) separately after a slot is secured.
	if tpm > 0 {
		now := time.Now()
		if !rl.checkTPM(keyID, tpm, promptTokens, now) {
			return false, rl.tpmRetryAfter(keyID, tpm, promptTokens), "tpm"
		}
	}

	return true, 0, ""
}

// blockedAxis re-derives which window refused, for the scope label. It is read
// after the admit test failed, so a caller that only wants the label does not
// pay for it on the admitted path.
func (rl *RateLimiter) blockedAxis(keyID string, spans []windowSpan) string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if axis := rl.firstBlockedAxisLocked(keyID, spans, time.Now()); axis != "" {
		return axis
	}
	return "rpm"
}

// concurrencyFull reports whether the concurrency axis is the one that blocked,
// used only to label a refusal. It re-takes the lock for a consistent read,
// so it must not be called with rl.mu already held.
func (rl *RateLimiter) concurrencyFull(keyID string, limit int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	counter, exists := rl.active[keyID]
	return exists && counter != nil && atomic.LoadInt32(counter) >= int32(limit)
}

// ReleaseConcurrency decrements the concurrency counter for a key and then
// advances the queue.
//
// The decrement happens under the lock, before the pump, so a waiter granted in
// the same critical section observes a counter that already reflects this
// release. Waking first would let the pump grant a slot that does not exist.
func (rl *RateLimiter) ReleaseConcurrency(keyID string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if counter, exists := rl.active[keyID]; exists && counter != nil {
		if atomic.AddInt32(counter, -1) < 0 {
			// Defensive: a double release must not make the count go negative,
			// which would hand out a slot that was never held.
			atomic.StoreInt32(counter, 0)
		}
	}
	rl.pumpLocked(keyID)
}

// Acquire admits a request under the key's RPM and concurrency limits, waiting
// in FIFO order for a slot when the key is saturated. It returns the time spent
// waiting and whether a slot was granted.
//
// This is the queue the reference implements: a request that cannot be admitted
// immediately is parked at the tail and granted at the head, in arrival order,
// when a concurrency slot frees OR the RPM window rolls far enough forward to
// admit it. A zero timeout preserves the pre-queue behaviour (try once, refuse),
// so a key that never configured queueTimeoutMs is unchanged.
//
// ctx is honoured: a caller that hangs up (or a server shutdown) leaves the
// queue without being granted a slot. Without that, a cancelled client would
// still be parked, then dispatched upstream on the next free slot — an upstream
// call billed to nobody, and a concurrency slot released for a result no one
// will read.
//
// TPM is not queueable: unlike an RPM window, a token bucket refills
// continuously, so a waiter could be granted and immediately re-refuse forever.
// Callers size TPM against the body before calling here; a TPM refusal is a 429
// from Check, not a wait.
func (rl *RateLimiter) Acquire(ctx context.Context, keyID string, rpm, concurrency int, timeout time.Duration) (waited time.Duration, ok bool) {
	return rl.AcquireWithWindows(ctx, keyID, rpm, 0, 0, concurrency, timeout)
}

// AcquireWithWindows is Acquire with the hourly and daily request ceilings a
// key's plan or columns may carry. A parked waiter captures all three ceilings,
// so the pump admits the head against exactly the limits the caller was refused
// under rather than re-deriving them from a key whose configuration may have
// changed while it waited.
func (rl *RateLimiter) AcquireWithWindows(ctx context.Context, keyID string, rpm, rph, rpd, concurrency int, timeout time.Duration) (waited time.Duration, ok bool) {
	start := time.Now()
	spans := spansFor(rpm, rph, rpd, rl.window)

	// Fast path: admit without queueing if every axis has room.
	if rl.tryAdmitSpans(keyID, spans, concurrency) {
		return 0, true
	}
	if timeout <= 0 {
		return 0, false
	}

	// A caller that is already gone must not be parked at all.
	if ctx != nil {
		select {
		case <-ctx.Done():
			return 0, false
		default:
		}
	}

	w := newWaiter(spans, concurrency)
	deadline := start.Add(timeout)

	// Enqueue and re-check under one lock, so a release between the fast-path
	// failure and the enqueue cannot be lost: either the pump sees us at the
	// head and grants immediately, or it grants on the next free.
	rl.mu.Lock()
	// Depth cap: past it, refuse rather than park another live goroutine. This
	// is the pre-queue behaviour on a key with no queue budget, and it keeps a
	// rate-limit rejection from turning into unbounded memory growth under a
	// flood. A non-positive cap (only reachable from a hand-built RateLimiter)
	// falls back to the default rather than refusing every request, which is
	// what a bare >= comparison against zero would do.
	depth := rl.maxQueueDepth
	if depth <= 0 {
		depth = DefaultMaxQueueDepth
	}
	q := rl.queueForLocked(keyID)
	if len(q.waiters) >= depth {
		rl.mu.Unlock()
		return time.Since(start), false
	}
	q.waiters = append(q.waiters, w)
	rl.pumpLocked(keyID)
	rl.mu.Unlock()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	// ctxDone is nil when there is no caller context, which disables the case
	// in the select below rather than firing on a nil channel.
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}

	select {
	case <-w.grant:
		return time.Since(start), true
	case <-timer.C:
	case <-ctxDone:
	}

	// Timed out or the caller went away. Mark the waiter done and let the pump
	// discard it. A grant may have raced in at the deadline; if it did, we are
	// now holding a slot we will never use, so release it rather than leak it.
	rl.mu.Lock()
	w.done = true
	select {
	case <-w.grant:
		// We were granted a slot as we gave up. Hand the concurrency slot
		// back so the next waiter can have it; the RPM stamp is left spent,
		// which is the safe direction (it can only delay, never over-admit).
		if concurrency > 0 {
			if counter := rl.active[keyID]; counter != nil {
				atomic.AddInt32(counter, -1)
			}
		}
	default:
	}
	rl.pumpLocked(keyID)
	rl.mu.Unlock()
	return time.Since(start), false
}

// tryAdmitSpans atomically claims a stamp in every active request window and
// (if capped) a concurrency slot. It is all-or-nothing: a request that gets the
// stamp but not the slot returns false without consuming any budget, because
// the stamp is recorded only after both axes are secured.
func (rl *RateLimiter) tryAdmitSpans(keyID string, spans []windowSpan, concurrency int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return rl.tryAdmitLocked(keyID, spans, concurrency)
}

// tryAdmitLocked is tryAdmit under an already-held lock. It also runs the
// window compaction, so it must be the single place a stamp is added.
func (rl *RateLimiter) tryAdmitLocked(keyID string, spans []windowSpan, concurrency int) bool {
	now := time.Now()

	// Request windows: compact once to the widest active span, then test every
	// span against the same list. Testing before touching the counter keeps a
	// refused request from costing a stamp in any window.
	hasStamp := len(spans) > 0
	if hasStamp {
		if axis := rl.firstBlockedAxisLocked(keyID, spans, now); axis != "" {
			return false
		}
	}

	// Concurrency: claim a slot if the key is capped.
	claimedSlot := false
	if concurrency > 0 {
		// Bound the concurrency map here as well as in recordStampLocked. The
		// IP path is concurrency-only: it never stamps a window, so the sweep in
		// recordStampLocked never runs for it and active[ip] would grow without
		// limit under a flood of distinct addresses.
		if len(rl.active) >= rl.maxKeys {
			rl.evictIfNeededLocked(keyID)
		}
		counter := rl.activeCounterLocked(keyID)
		if atomic.LoadInt32(counter) >= int32(concurrency) {
			return false
		}
		atomic.AddInt32(counter, 1)
		claimedSlot = true
	}

	// Commit: only now that both axes are secured do we consume the stamp. Doing
	// it here rather than above is what makes the decision atomic — a request
	// refused on concurrency leaves the window untouched.
	if hasStamp {
		rl.recordStampLocked(keyID, now)
	}
	_ = claimedSlot
	return true
}

// firstBlockedAxisLocked names the first window that has no room for one more
// request, compacting the shared stamp list to the widest span as a side
// effect. An empty result means every active window has room.
//
// The order is narrowest first, so a minute burst is reported as "rpm" rather
// than as whichever axis the map happened to iterate first; the caller's
// Retry-After is then the wait the operator can act on immediately.
func (rl *RateLimiter) firstBlockedAxisLocked(keyID string, spans []windowSpan, now time.Time) string {
	list := rl.stampListForLocked(keyID)
	cutoff := now.Add(-longestSpan(spans))
	valid := list.stamps[:0]
	for _, t := range list.stamps {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	list.stamps = valid
	for _, span := range spans {
		live := 0
		spanCutoff := now.Add(-span.length)
		for _, t := range list.stamps {
			if t.After(spanCutoff) {
				live++
			}
		}
		if live >= span.limit {
			return span.axis
		}
	}
	return ""
}

// stampListForLocked returns the key's shared request-stamp list. One list
// serves every window, so the minute, hour and day counters cannot disagree
// about how many requests were admitted.
func (rl *RateLimiter) stampListForLocked(keyID string) *slidingWindow {
	window, exists := rl.windows[keyID]
	if !exists {
		window = &slidingWindow{}
		rl.windows[keyID] = window
	}
	return window
}

// recordStampLocked appends a request stamp to the key's window.
//
// Eviction runs BEFORE the stamp and is told to spare keyID. The admitting key
// is mid-flight: its stamp list was just created by firstBlockedAxisLocked and
// is about to receive the stamp this call appends. If the sweep reclaimed it
// (which it could, since a window-limited key holds no concurrency slot and may
// have no waiter), the stamp would land in a fresh list and the key would be
// admitted past its own ceiling at the maxKeys boundary.
func (rl *RateLimiter) recordStampLocked(keyID string, now time.Time) {
	rl.evictIfNeededLocked(keyID)
	list := rl.stampListForLocked(keyID)
	list.stamps = append(list.stamps, now)
}

func (rl *RateLimiter) activeCounterLocked(keyID string) *int32 {
	counter, exists := rl.active[keyID]
	if !exists {
		counter = new(int32)
		rl.active[keyID] = counter
	}
	return counter
}

func (rl *RateLimiter) queueForLocked(keyID string) *waitQueue {
	q, exists := rl.queues[keyID]
	if !exists {
		q = &waitQueue{}
		rl.queues[keyID] = q
	}
	return q
}

// pumpLocked grants slots to parked waiters, head first, for as long as the
// key can admit them. It must run under rl.mu and is called whenever a resource
// frees (a concurrency release) or time passes (the RPM window rolling).
func (rl *RateLimiter) pumpLocked(keyID string) {
	q, exists := rl.queues[keyID]
	if !exists {
		return
	}
	now := time.Now()

	for len(q.waiters) > 0 {
		head := q.waiters[0]

		// Discard a caller that already gave up (timed out or cancelled).
		if head.done {
			q.waiters = q.waiters[1:]
			continue
		}

		// Test the head against the limits it was queued under, so a waiter
		// and a fresh caller cannot disagree about whether a slot exists.
		if !rl.tryAdmitLocked(keyID, head.spans, head.concurrency) {
			// The head cannot be admitted; FIFO means nobody behind it may
			// overtake. Wake again only when TIME can help, i.e. when a request
			// window is what is blocking. A concurrency block clears on
			// ReleaseConcurrency, which calls back into the pump, so scheduling
			// a timer for it would only spin until the timeout.
			if wakeIn, ok := rl.blockedWindowWakeLocked(keyID, head.spans, now); ok {
				rl.scheduleWindowWakeLocked(keyID, wakeIn, now)
			}
			return
		}

		q.waiters = q.waiters[1:]
		// Non-blocking hand-off: the buffer holds the grant for a caller that
		// is between timeout and re-acquire.
		select {
		case head.grant <- struct{}{}:
		default:
		}
	}

	// Queue drained; drop the empty entry so eviction can reclaim the key.
	if len(q.waiters) == 0 {
		delete(rl.queues, keyID)
	}
}

// blockedWindowWakeLocked reports whether a request window is what is holding
// the head waiter back (as opposed to concurrency) and, if so, how long until
// the earliest stamp leaves the blocked window. Only a window block is
// time-resolved; a concurrency block clears on release, so it needs no timer.
// Must run under rl.mu.
//
// The wait is computed against the window that actually blocks, not always the
// minute window: a head waiter held by its daily ceiling would otherwise be
// woken once a minute for a whole day.
func (rl *RateLimiter) blockedWindowWakeLocked(keyID string, spans []windowSpan, now time.Time) (time.Duration, bool) {
	list := rl.windows[keyID]
	if list == nil || len(list.stamps) == 0 {
		return 0, false
	}
	var earliest time.Duration
	for _, span := range spans {
		if span.limit <= 0 {
			continue
		}
		cutoff := now.Add(-span.length)
		live := 0
		var oldest time.Time
		for _, t := range list.stamps {
			if !t.After(cutoff) {
				continue
			}
			live++
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
		if live < span.limit || oldest.IsZero() {
			continue
		}
		wakeIn := oldest.Add(span.length).Sub(now)
		if wakeIn < time.Millisecond {
			wakeIn = time.Millisecond
		}
		if earliest == 0 || wakeIn < earliest {
			earliest = wakeIn
		}
	}
	return earliest, earliest > 0
}

// scheduleWindowWakeLocked arranges a pump when the head waiter's window wait
// could clear. It is a best-effort timer: a wake that fires early simply
// re-pumps and reschedules. The timer is keyed so repeated pumps do not pile up
// timers for one key.
func (rl *RateLimiter) scheduleWindowWakeLocked(keyID string, wakeIn time.Duration, now time.Time) {
	if _, exists := rl.windowTimers[keyID]; exists {
		return
	}
	if wakeIn <= 0 {
		wakeIn = time.Millisecond
	}
	timer := time.AfterFunc(wakeIn, func() {
		rl.mu.Lock()
		delete(rl.windowTimers, keyID)
		rl.pumpLocked(keyID)
		rl.mu.Unlock()
	})
	rl.windowTimers[keyID] = timer
}
