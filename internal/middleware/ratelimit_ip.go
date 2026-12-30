package middleware

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/observ"
)

// IPLimits is the operator's per-client-IP request ceiling.
//
// It exists because a per-key ceiling protects each key, not the install: a
// caller holding several keys, or minting new ones, can spend a fresh budget
// per key while every one of them stays under its own limit. The IP axis is
// what the upstream account actually experiences, so it is enforced globally
// across keys.
//
// Every field is 0 when the operator configured no IP ceiling, which is what
// Armed reports on; a default install pays nothing for this feature.
type IPLimits struct {
	PerMinute   int
	PerHour     int
	PerDay      int
	Concurrency int
}

func (l IPLimits) Armed() bool {
	return l.PerMinute > 0 || l.PerHour > 0 || l.PerDay > 0 || l.Concurrency > 0
}

func (l IPLimits) spansForIP(minute time.Duration) []windowSpan {
	spans := make([]windowSpan, 0, 3)
	if l.PerMinute > 0 {
		spans = append(spans, windowSpan{limit: l.PerMinute, length: minute, axis: "ip_rpm"})
	}
	if l.PerHour > 0 {
		spans = append(spans, windowSpan{limit: l.PerHour, length: hourWindow, axis: "ip_rph"})
	}
	if l.PerDay > 0 {
		spans = append(spans, windowSpan{limit: l.PerDay, length: dayWindow, axis: "ip_rpd"})
	}
	return spans
}

// IPScopeKey namespaces an IP's slot inside the shared limiter maps, so an IP
// can never collide with a key id or a provider id.
func IPScopeKey(ip string) string { return "ip:" + ip }

func (rl *RateLimiter) AcquireIP(ctx context.Context, ip string, limits IPLimits, timeout time.Duration) (waited time.Duration, ok bool) {
	if rl == nil || ip == "" || !limits.Armed() {
		return 0, true
	}
	return rl.acquireScoped(ctx, IPScopeKey(ip), limits.spansForIP(rl.window), limits.Concurrency, timeout)
}

func (rl *RateLimiter) acquireScoped(ctx context.Context, key string, spans []windowSpan, concurrency int, timeout time.Duration) (waited time.Duration, ok bool) {
	start := time.Now()
	if rl.tryAdmitSpans(key, spans, concurrency) {
		return 0, true
	}
	if timeout <= 0 {
		return 0, false
	}
	if ctx != nil {
		select {
		case <-ctx.Done():
			return 0, false
		default:
		}
	}

	w := newWaiter(spans, concurrency)
	deadline := start.Add(timeout)

	rl.mu.Lock()
	depth := rl.maxQueueDepth
	if depth <= 0 {
		depth = DefaultMaxQueueDepth
	}
	q := rl.queueForLocked(key)
	if len(q.waiters) >= depth {
		rl.mu.Unlock()
		return time.Since(start), false
	}
	q.waiters = append(q.waiters, w)
	rl.pumpLocked(key)
	rl.mu.Unlock()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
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

	rl.mu.Lock()
	w.done = true
	select {
	case <-w.grant:
		if concurrency > 0 {
			if counter := rl.active[key]; counter != nil {
				atomic.AddInt32(counter, -1)
			}
		}
	default:
	}
	rl.pumpLocked(key)
	rl.mu.Unlock()
	return time.Since(start), false
}

func rejectIPRateLimited(w http.ResponseWriter, ip string) {
	// The IP is deliberately not logged: it is client-supplied data that would
	// end up in a log an operator may ship elsewhere. The scope is enough to
	// tell this refusal from a key refusal.
	log.Warn("rate limit", "scope", "ip", "retryAfter", 1)
	observ.IncRateLimitReject("ip", "")
	w.Header().Set("Retry-After", "1")
	w.Header().Set("X-RateLimit-Remaining", "0")
	handlerutil.WriteJSONError(w, http.StatusTooManyRequests,
		"Rate limit exceeded for this client address. Retry after 1s.")
}
