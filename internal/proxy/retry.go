package proxy

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"time"

	"9router/proxy/internal/log"
)

// transientRetryPolicy is the Go form of upstream's DEFAULT_RETRY_CONFIG
// (open-sse/config/runtimeConfig.js:78-83): how many extra attempts a
// temporarily-unavailable upstream gets, and how long to wait between them.
//
//	502: 3 attempts @3s   503: 3 attempts @2s   504: 2 attempts @3s
//
// 429 is deliberately absent. Upstream sets its attempts to 0 there so a
// throttled credential is handed to the next account instead of being retried
// against the same window, and this gateway keeps that contract: a 429 belongs
// to the account-fallback path, not here.
var transientRetryPolicy = map[int]transientRetry{
	http.StatusBadGateway:         {attempts: 3, delay: 3 * time.Second},
	http.StatusServiceUnavailable: {attempts: 3, delay: 2 * time.Second},
	http.StatusGatewayTimeout:     {attempts: 2, delay: 3 * time.Second},
}

type transientRetry struct {
	attempts int
	delay    time.Duration
}

// RetryPolicyOverride is the per-provider transient-retry policy an operator
// configured (issue #2685), carried on ctx the same way the seat budget is.
// The zero value IS the built-in policy: every field unset inherits what
// transientRetryPolicy defines for the status, so an unconfigured provider —
// and a request that never carries an override — behaves byte-identically to
// the fixed delays this loop always had.
type RetryPolicyOverride struct {
	Attempts int           // extra attempts per retryable status
	Delay    time.Duration // base wait between attempts
	Backoff  float64       // per-attempt multiplier (>1 = exponential)
	Jitter   float64       // 0..1 random spread around the computed wait
}

type retryPolicyCtxKey struct{}

// WithRetryPolicy attaches a provider's configured retry policy to ctx.
func WithRetryPolicy(ctx context.Context, p RetryPolicyOverride) context.Context {
	return context.WithValue(ctx, retryPolicyCtxKey{}, p)
}

func resolveRetryPolicy(ctx context.Context) RetryPolicyOverride {
	if ctx != nil {
		if p, ok := ctx.Value(retryPolicyCtxKey{}).(RetryPolicyOverride); ok {
			return p
		}
	}
	return RetryPolicyOverride{}
}

// retryWait scales one wait by the configured backoff and jitter. Backoff <= 1
// keeps the delay fixed (upstream's DEFAULT_RETRY_CONFIG has no backoff), and
// jitter 0 keeps the wait exactly the configured delay — the unset policy is
// byte-identical to today's fixed delays. Jitter draws uniformly from
// [(1-j)*wait, (1+j)*wait] and never turns a wait negative.
func retryWait(base time.Duration, attempt int, pol RetryPolicyOverride) time.Duration {
	wait := base
	if pol.Backoff > 1 {
		wait = time.Duration(float64(wait) * math.Pow(pol.Backoff, float64(attempt-1)))
	}
	if pol.Jitter > 0 {
		j := pol.Jitter
		if j > 1 {
			j = 1
		}
		wait = time.Duration(float64(wait) * (1 - j + 2*j*rand.Float64()))
	}
	return wait
}

type seatBudgetCtxKey struct{}

// WithSeatBudget attaches a seat attempt budget in milliseconds to ctx.
func WithSeatBudget(ctx context.Context, ms int) context.Context {
	return context.WithValue(ctx, seatBudgetCtxKey{}, ms)
}

func resolveSeatBudget(ctx context.Context) int {
	if ctx != nil {
		if val, ok := ctx.Value(seatBudgetCtxKey{}).(int); ok && val > 0 {
			return val
		}
	}
	for _, envVar := range []string{"SEAT_ATTEMPT_BUDGET_MS", "NINEROUTER_SEAT_ATTEMPT_BUDGET_MS"} {
		if val := os.Getenv(envVar); val != "" {
			if ms, err := strconv.Atoi(val); err == nil && ms > 0 {
				return ms
			}
		}
	}
	return 0
}

// retryTransientUpstream repeats a failed transient attempt per
// transientRetryPolicy, bounded by per-seat attempt budget (upstream #5341).
func retryTransientUpstream(
	ctx context.Context,
	send func(context.Context) (*http.Response, error),
) (*http.Response, error) {
	seatBudgetMs := resolveSeatBudget(ctx)
	startTime := time.Now()

	executeAttempt := func() (*http.Response, error) {
		return send(ctx)
	}

	resp, err := executeAttempt()
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return resp, err
	}

	policy := resolveRetryPolicy(ctx)
	pr, retryable := transientRetryPolicy[ue.StatusCode]
	// The configured policy replaces one dimension at a time: an unset field
	// keeps the built-in attempt count and delay for this status.
	attempts := pr.attempts
	if policy.Attempts > 0 {
		attempts = policy.Attempts
	}
	baseDelay := pr.delay
	if policy.Delay > 0 {
		baseDelay = policy.Delay
	}
	for attempt := 1; retryable && attempt <= attempts; attempt++ {
		elapsed := time.Since(startTime).Milliseconds()
		wait := retryWait(baseDelay, attempt, policy)
		waitMs := wait.Milliseconds()

		if seatBudgetMs > 0 {
			if elapsed+waitMs > int64(seatBudgetMs) {
				log.Debug("retry", "seat attempt budget exceeded, skipping retry", "status", ue.StatusCode, "elapsed_ms", elapsed, "budget_ms", seatBudgetMs, "wait_ms", waitMs)
				return resp, err
			}
		}

		if waitErr := sleepCtx(ctx, wait); waitErr != nil {
			log.Debug("retry", "retry abandoned, client gone", "status", ue.StatusCode, "attempt", attempt)
			// The client is gone: surface the cancellation, not the upstream
			// error. The fallback loop classifies an *UpstreamError and parks
			// the account for it — a cooldown the next caller inherits for a
			// request nobody is waiting on. A non-UpstreamError rides the
			// loop's transport-failure lane, which writes no lock.
			return nil, waitErr
		}
		log.Debug("retry", "transient upstream failure, retrying", "status", ue.StatusCode, "attempt", attempt, "max", attempts, "delay_ms", waitMs)

		resp, err = executeAttempt()
		if !errors.As(err, &ue) {
			return resp, err
		}
		_, retryable = transientRetryPolicy[ue.StatusCode]
	}
	return resp, err
}

// SendWithRetry exposes the shared transient-retry envelope to a lane that
// owns its own transport (the Claude Code wire), so a 502/503/504 is retried
// under exactly the policy transientRetryPolicy defines for the shared path.
// The sender must answer a non-200 with *UpstreamError, as doRequestOnce does,
// for the status to be recognised.
func SendWithRetry(ctx context.Context, send func(context.Context) (*http.Response, error)) (*http.Response, error) {
	return retryTransientUpstream(ctx, send)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
