package middleware

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/policy"
)

// RateLimiter implements per-key rate limiting with sliding window RPM,
// token bucket TPM, and concurrency control, plus a FIFO request queue.
type RateLimiter struct {
	mu      sync.Mutex
	windows map[string]*slidingWindow
	tokens  map[string]*tokenBucket
	active  map[string]*int32
	// queues holds each key's waiting queue. A request that cannot be admitted
	// immediately is parked at the tail and granted at the head, in arrival
	// order, when a slot frees or the RPM window rolls forward — the FIFO
	// fairness the reference's queue provides, so a burst cannot starve an
	// earlier caller.
	queues map[string]*waitQueue
	// windowTimers holds the per-key wake timers that fire when the RPM window
	// rolls far enough to admit the head waiter. One timer per key, removed when
	// it fires.
	windowTimers map[string]*time.Timer
	window       time.Duration
	// maxKeys bounds every per-key map. Eviction prunes them together.
	maxKeys int
	// maxQueueDepth bounds how many requests may park on ONE key. Past it a
	// request is refused rather than queued, so a flood against a saturated
	// key costs a 429, not one goroutine per caller. It is a field, not a
	// constant, so a test can shrink it.
	maxQueueDepth int
	// plans resolves the plan template assigned to a key (F-3). Atomic so a
	// late wiring call cannot race a request in flight; nil means the install
	// has no plan tier, which is every setup that has not configured one.
	plans atomic.Pointer[policy.PlanSource]
	// budgetSpend reads a key's per-period spend (F-2). Atomic for the same
	// reason as plans; nil means no budget is wired, and the engine's Armed()
	// short-circuit means a nil reader is never dereferenced for a key that
	// has no budget configured.
	budgetSpend atomic.Pointer[budget.Reader]
	// ipLimits is the operator's per-client-IP request ceiling. Atomic for the
	// same reason as plans: it can be changed without a restart, and a reader
	// must never observe a half-written value. nil means no IP ceiling.
	ipLimits atomic.Pointer[IPLimits]
}

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
}

// NewRateLimiter creates a new rate limiter with the given window size.
func NewRateLimiter(window time.Duration) *RateLimiter {
	if window <= 0 {
		window = time.Minute
	}
	return &RateLimiter{
		windows:       make(map[string]*slidingWindow),
		tokens:        make(map[string]*tokenBucket),
		active:        make(map[string]*int32),
		queues:        make(map[string]*waitQueue),
		windowTimers:  make(map[string]*time.Timer),
		window:        window,
		maxKeys:       10000,
		maxQueueDepth: DefaultMaxQueueDepth,
	}
}

// SetPlanSource wires the plan tier (F-3). Call it before the first request;
// the atomic pointer keeps a later rewiring safe for readers already resolving
// a key.
func (rl *RateLimiter) SetPlanSource(src policy.PlanSource) {
	if rl == nil {
		return
	}
	rl.plans.Store(&src)
}

// planSource returns the wired plan source, or nil when none was set.
func (rl *RateLimiter) planSource() policy.PlanSource {
	if rl == nil {
		return nil
	}
	p := rl.plans.Load()
	if p == nil {
		return nil
	}
	return *p
}

// SetBudgetReader wires the per-period spend reader (F-2). Call it before the
// first request; the atomic pointer keeps a later rewiring safe for readers
// already measuring a key.
func (rl *RateLimiter) SetBudgetReader(src budget.Reader) {
	if rl == nil {
		return
	}
	rl.budgetSpend.Store(&src)
}

// budgetReader returns the wired spend reader, or nil when none was set.
func (rl *RateLimiter) budgetReader() budget.Reader {
	if rl == nil {
		return nil
	}
	p := rl.budgetSpend.Load()
	if p == nil {
		return nil
	}
	return *p
}

// Check verifies if a request is allowed under the given limits.
// Returns (allowed, retryAfterSec, scope), where scope names the axis that
// refused the request ("rpm", "tpm", or "concurrency") and is empty when the
// request was allowed. The scope is returned rather than re-derived so a metric
// label reflects the limit that actually tripped.
//
// Check is the NON-blocking gate. It never queues; a caller that wants to wait
// for a slot uses Acquire, which shares the same admit test.

// TokenUsageReader reports a key's cumulative prompt+completion tokens, which
// is what a lifetime tokenQuota is measured against. It is a narrow interface
// so the limiter does not bind to the repository and a test can supply a fixed
// number without a database.
type TokenUsageReader interface {
	GetApiKeyTokenUsage(rawKey string) (int, error)
}

// RequireRateLimit creates a middleware that enforces per-key rate limits.
//
// TPM is charged against the request's own prompt tokens, so the body is read
// once here to size it and then handed to the next handler intact. Reading it
// unconditionally would buffer large uploads for every request, so it is only
// read when a TPM limit is actually configured.
//
// Order matters. The lifetime quota is a hard budget refused before anything
// else. TPM is a continuous refill and is NOT queueable, so it is charged and
// may refuse outright. RPM and concurrency are both queueable: a request waits
// in the key's FIFO queue, up to queueTimeoutMs, for the window to roll or a
// concurrent slot to free. A key with no queue timeout configured keeps the
// pre-queue behaviour (refuse immediately), because Acquire tries once when the
// timeout is zero.
func RequireRateLimit(rl *RateLimiter, defaults Defaults, usage TokenUsageReader) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiKey := GetAuthenticatedApiKey(r)
			if apiKey == nil {
				next.ServeHTTP(w, r)
				return
			}

			limits := limitsFor(r.Context(), apiKey, defaults, rl.planSource())
			// The budget reader lives on the limiter, and budgetCheck is a
			// sibling function rather than a closure over it, so the limiter
			// travels on the request context. It is recorded only when a
			// budget is actually armed: a key with no budget configured —
			// which is every key on an install that has not set one — must not
			// pay a context allocation on the hot path.
			if limits.Budget.Armed() {
				r = withRateLimiter(r, rl)
			}

			// Lifetime token quota: a hard budget, refused with 429 before
			// anything else is consulted. It is checked before RPM/TPM because
			// an exhausted key must not consume a slot or a request stamp on
			// its way to being told no.
			if quotaCheck(w, r, apiKey, limits, usage) {
				return
			}
			// Per-period budget (F-2): a spend ceiling over daily/weekly/
			// monthly/total. It runs after the lifetime quota for the same
			// reason — an exhausted key must not spend a queue slot on its way
			// to a refusal — and before TPM so an over-budget request is
			// answered with 402 rather than a token-bucket 429 that would send
			// the client looking at the wrong limit.
			if budgetCheck(w, r, apiKey, limits) {
				return
			}

			// TPM is charged up front and is not queueable: a token bucket
			// refills continuously, so a queued request could be admitted and
			// immediately re-refused forever. It is checked before the queue so
			// an oversized prompt is refused without waiting at all.
			pendingTPM := 0
			if limits.TPM > 0 {
				pendingTPM = promptTokensForRequest(r)
				if allowed, retryAfter, scope := rl.checkTPMOnly(apiKey.ID, limits.TPM, pendingTPM); !allowed {
					rejectRateLimited(w, apiKey.ID, limits, retryAfter, scope)
					return
				}
			}

			// Per-IP admission runs before the key's own windows. It is the one
			// axis that survives a caller minting fresh keys: a reseller's
			// per-key ceiling protects each key, while a per-IP ceiling protects
			// the upstream account from one host holding many keys. It is
			// skipped entirely when the operator configured no IP ceiling, so a
			// default install pays nothing for it.
			if ipLimits := rl.IPLimits(); ipLimits.Armed() {
				ip := auth.LoginClientIP(r)
				if _, ok := rl.AcquireIP(r.Context(), ip, ipLimits, ipQueueTimeout); !ok {
					rejectIPRateLimited(w, ip)
					return
				}
			}

			// RPM, RPH, RPD and concurrency: admit now if there is room,
			// otherwise wait in FIFO order up to the key's queue timeout. The
			// caller's context is passed so a client that hangs up leaves the
			// queue instead of being granted a slot and dispatched upstream for
			// nobody.
			waited, ok := rl.AcquireWithWindows(r.Context(), apiKey.ID, limits.RPM, limits.RPH, limits.RPD, limits.Concurrency, limits.QueueTimeout)
			if !ok {
				// The TPM charge was taken before the queue. A request the queue
				// refused never reaches the metering path, so the settle hook can
				// never reconcile it: the charge has to be given back here, or a
				// key under a flood spends its token budget on turns that were
				// never served.
				if pendingTPM > 0 {
					rl.RefundTPM(apiKey.ID, limits.TPM, pendingTPM)
				}
				rejectRateLimited(w, apiKey.ID, limits, queueRetryAfter(limits), queueScope(limits))
				return
			}
			if waited > 0 {
				observ.ObserveRateLimitQueueWait(waited.Seconds())
			}
			if limits.Concurrency > 0 {
				defer rl.ReleaseConcurrency(apiKey.ID)
			}

			// The admitted path now answers "how much headroom is left"
			// with the same header names the refusal uses, so a client
			// reads one vocabulary on both responses and can pace itself
			// instead of colliding with the ceiling to learn its budget.
			// Written before the handler starts, so streaming responses
			// carry them too. A key with no armed axis writes nothing.
			writeRemainingRateLimitHeaders(w, rl.RemainingQuota(apiKey.ID, limits))

			// A TPM charge is an estimate; the meter reconciles it once the real
			// usage is known. The reservation travels on the context so the settle
			// hook is only installed for requests that were actually charged, and
			// only now that the request is admitted.
			if limits.TPM > 0 {
				r = r.WithContext(withReservedTokens(r.Context(), pendingTPM))
			}

			next.ServeHTTP(w, r)
		})
	}
}

// queueLimit names the configured value a queue timeout was waiting on, so the
// refusal can report the number the operator actually set.
func queueLimit(limits Limits) int {
	if limits.Concurrency > 0 {
		return limits.Concurrency
	}
	return limits.RPM
}

// Snapshot reports the live admission state of a scope key: how many requests sit
// in its RPM window and how many hold a concurrency slot right now.
//
// It exists for the debug trail a refused provider attempt writes. From the
// refusal alone, "this endpoint is busy" and "this limit is set absurdly low"
// look identical; these two numbers are what tell them apart, and a queue wait
// (which leaves no trace in the window) is why the concurrency count is reported
// even when RPM is the axis that refused.
//
// Stale stamps are excluded rather than counted: the window's own pruning happens
// on the write path, so a count that trusted the slice would report the peak of
// every window that ever rolled, which is exactly the number that would make an
// operator raise a limit that is already generous.
func (rl *RateLimiter) Snapshot(keyID string) (windowCount, active int) {
	if rl == nil || keyID == "" {
		return 0, 0
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	cutoff := time.Now().Add(-rl.window)
	if w, ok := rl.windows[keyID]; ok {
		for _, stamp := range w.stamps {
			if stamp.After(cutoff) {
				windowCount++
			}
		}
	}
	if counter, ok := rl.active[keyID]; ok && counter != nil {
		active = int(atomic.LoadInt32(counter))
	}
	return windowCount, active
}

// checkTPMOnly charges the token bucket and names the refusal when it is full.
// It is separate from Check so the middleware can run TPM before the queue: a
// TPM refusal must not park the request first.
func (rl *RateLimiter) checkTPMOnly(keyID string, tpm, tokens int) (bool, int, string) {
	now := time.Now()
	if rl.checkTPM(keyID, tpm, tokens, now) {
		return true, 0, ""
	}
	return false, rl.tpmRetryAfter(keyID, tpm, tokens), "tpm"
}

// queueScope names which axis a queue timeout was waiting on, for the metric
// label. When both are capped, concurrency is the likelier cause of a wait, but
// the label is only a hint; the Retry-After carries the actionable value.
func queueScope(limits Limits) string {
	if limits.Concurrency > 0 {
		return "concurrency"
	}
	return "rpm"
}

// queueRetryAfter is the Retry-After for a request that timed out waiting for a
// concurrency slot. The wait is bounded by the key's own timeout, so that is
// the honest answer: retrying sooner only means parking again for the same span.
func queueRetryAfter(limits Limits) int {
	if limits.QueueTimeout <= 0 {
		return 1
	}
	return int(limits.QueueTimeout.Seconds()) + 1
}

// EffectiveTPM returns the TPM limit that applies to a key, resolving the
// key's column against the plan tier and the operator's global default
// exactly as the limiter does. It is a method so it resolves through the same
// plan source the limiter charged against.
//
// The metering path needs the same number the limiter charged: reconciling the
// real usage against a different limit would settle the charge into the wrong
// bucket.

// DefaultMaxQueueDepth is how many requests may wait on one key. It bounds the
// memory a saturated key can hold: each parked request is a live goroutine with
// its parsed body, so an unbounded queue turns a rate-limit rejection into
// unbounded growth. Chosen well above any real concurrency ceiling so it never
// refuses a legitimate burst, but low enough to cap a flood.
const DefaultMaxQueueDepth = 1024

// rejectRateLimited answers a refused request.
//
// The headers name which limit was hit rather than a single X-RateLimit-Limit,
// because a key can be bounded on three independent axes at once and a client
// that has to guess cannot back off correctly. X-RateLimit-Limit still carries
// RPM for the clients that only read the standard name.
func rejectRateLimited(w http.ResponseWriter, keyID string, limits Limits, retryAfter int, scope string) {
	log.Warn("rate limit", "key", keyID, "retryAfter", retryAfter, "scope", scope)
	observ.IncRateLimitReject(rateLimitScope(scope), keyID)

	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	if limits.RPM > 0 {
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limits.RPM))
		w.Header().Set("X-RateLimit-Limit-RPM", strconv.Itoa(limits.RPM))
	}
	if limits.TPM > 0 {
		w.Header().Set("X-RateLimit-Limit-TPM", strconv.Itoa(limits.TPM))
	}
	if limits.Concurrency > 0 {
		w.Header().Set("X-RateLimit-Limit-Concurrency", strconv.Itoa(limits.Concurrency))
	}
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Duration(retryAfter)*time.Second).Unix(), 10))

	handlerutil.WriteJSONError(w, http.StatusTooManyRequests,
		fmt.Sprintf("Rate limit exceeded. Retry after %ds.", retryAfter))
}

// rateLimitScope names which axis refused the request, for the metric label.
//
// The label is a closed vocabulary of five values, so a key id can never become
// a metric cardinality explosion. The caller passes the axis it actually
// refused on: inferring it from the Limits here mislabelled a concurrency-queue
// timeout as "rpm" whenever the key also had an RPM cap, which is exactly the
// common case and would have hidden queue pressure behind the wrong series.
func rateLimitScope(scope string) string {
	switch scope {
	case "rpm", "tpm", "concurrency", "token_quota":
		return scope
	default:
		return "rpm"
	}
}

// maxTokenScanBody caps how much of a body the limiter buffers to size a TPM
// charge. A prompt past this is charged from its declared length instead of
// being read, so a large multimodal or base64 payload cannot make every
// request hold two copies of itself in memory.
const maxTokenScanBody = 4 << 20 // 4 MiB

// promptTokensForRequest sizes the prompt for the TPM charge, leaving r.Body
// readable for the next handler.
func promptTokensForRequest(r *http.Request) int {
	if r.Body == nil || r.Body == http.NoBody {
		return 0
	}
	// A body too large to buffer is charged from the declared length, which
	// over-counts relative to a real tokenizer. Biasing high is the safe
	// direction for a limit: it can reject a request that would have fit,
	// never admit one that would not.
	if r.ContentLength > maxTokenScanBody {
		return int(r.ContentLength/4) + 1
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTokenScanBody))
	if err != nil {
		// The body is consumed on error and cannot be handed on. Charging the
		// request and letting the handler see a closed body would turn a
		// limiter problem into a request failure, so the limiter declines to
		// judge it.
		return 0
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return estimatePromptTokens(body)
}

// ipQueueTimeout is how long an IP may wait for a free slot. IP admission is a
// flood guard, not a fairness queue: a caller already over its host ceiling is
// the caller the ceiling exists to slow down, so it is refused immediately
// rather than parked. A zero value here is the policy, not an unset default.
const ipQueueTimeout time.Duration = 0

// ipLimits holds the operator's per-IP ceiling. It is an atomic pointer for the
// same reason as plans: an operator can change it without a restart, and a
// reader already resolving limits must not observe a half-written value.
func (rl *RateLimiter) SetIPLimits(l IPLimits) {
	if rl == nil {
		return
	}
	rl.ipLimits.Store(&l)
}

// IPLimits returns the configured per-IP ceiling, or the zero value when none
// was set. The zero value is what Armed reads, so an install that never
// configured one runs no IP work at all.
func (rl *RateLimiter) IPLimits() IPLimits {
	if rl == nil {
		return IPLimits{}
	}
	if p := rl.ipLimits.Load(); p != nil {
		return *p
	}
	return IPLimits{}
}
