package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// An operator-configured policy (issue #2685) replaces the built-in attempt
// count and delay for the transient statuses.
func TestRetryPolicyOverride_ConfiguresAttemptsAndDelay(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"still overloaded"}}`)
	}))
	defer srv.Close()

	ctx := WithRetryPolicy(context.Background(), RetryPolicyOverride{Attempts: 1, Delay: 5 * time.Millisecond})
	_, err := DoRequest(ctx, srv.Client(), "POST", srv.URL, nil, []byte(`{"model":"x"}`))

	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected the 503 to surface, got %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("policy attempts=1 must give 1 initial + 1 retry = 2 calls, got %d", got)
	}
}

// Zero fields inherit the built-in policy dimension by dimension: the unset
// policy is byte-identical to the fixed delays this loop always had.
func TestRetryPolicyOverride_ZeroFieldsKeepDefaults(t *testing.T) {
	if got := resolveRetryPolicy(context.Background()); got != (RetryPolicyOverride{}) {
		t.Errorf("a ctx without a policy must resolve to the zero override, got %+v", got)
	}
	pr := transientRetryPolicy[http.StatusServiceUnavailable]
	if got := retryWait(pr.delay, 1, RetryPolicyOverride{}); got != pr.delay {
		t.Errorf("zero override wait = %v, want the built-in %v unchanged", got, pr.delay)
	}
}

func TestRetryWait_BackoffScalesPerAttempt(t *testing.T) {
	base := 100 * time.Millisecond
	cases := []struct {
		name    string
		attempt int
		backoff float64
		want    time.Duration
	}{
		{"first attempt unscaled", 1, 2, base},
		{"second attempt doubles", 2, 2, 2 * base},
		{"third attempt quadruples", 3, 2, 4 * base},
		{"backoff 1 is fixed", 3, 1, base},
		{"unset backoff is fixed", 3, 0, base},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := retryWait(base, tt.attempt, RetryPolicyOverride{Backoff: tt.backoff})
			if got != tt.want {
				t.Errorf("retryWait(attempt=%d, backoff=%v) = %v, want %v", tt.attempt, tt.backoff, got, tt.want)
			}
		})
	}
}

func TestRetryWait_JitterStaysInBounds(t *testing.T) {
	base := time.Second
	if got := retryWait(base, 1, RetryPolicyOverride{}); got != base {
		t.Errorf("zero jitter must keep the wait exact, got %v", got)
	}

	lo, hi := time.Duration(-1), time.Duration(-1)
	distinct := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		got := retryWait(base, 1, RetryPolicyOverride{Jitter: 0.5})
		if lo < 0 || got < lo {
			lo = got
		}
		if hi < 0 || got > hi {
			hi = got
		}
		distinct[got] = true
	}
	if lo < 500*time.Millisecond || hi > 1500*time.Millisecond {
		t.Errorf("jitter 0.5 waits left [%v, %v], want within [0.5s, 1.5s]", lo, hi)
	}
	if len(distinct) < 2 {
		t.Error("jitter must actually spread the waits")
	}

	// A jitter above 1 must not turn a wait negative or unbounded.
	for i := 0; i < 100; i++ {
		if got := retryWait(base, 1, RetryPolicyOverride{Jitter: 1.5}); got < 0 || got > 2*base {
			t.Fatalf("jitter 1.5 produced %v, want within [0, 2s]", got)
		}
	}
}

// The contract that outlives every configuration: a 429 belongs to the
// account-fallback path. No configured policy may spend retries on the same
// throttled window.
func TestRetryPolicyOverride_NeverRetries429(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
	}))
	defer srv.Close()

	ctx := WithRetryPolicy(context.Background(), RetryPolicyOverride{Attempts: 5, Delay: time.Millisecond})
	_, err := DoRequest(ctx, srv.Client(), "POST", srv.URL, nil, []byte(`{"model":"x"}`))

	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected the 429 to surface, got %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("429 must never be retried here, got %d attempts", got)
	}
}

// The seat attempt budget stays the hard bound: configured attempts may not
// buy more time than the budget allows.
func TestRetryPolicyOverride_SeatBudgetStillBounds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"still overloaded"}}`)
	}))
	defer srv.Close()

	ctx := WithSeatBudget(context.Background(), 40)
	ctx = WithRetryPolicy(ctx, RetryPolicyOverride{Attempts: 5, Delay: 50 * time.Millisecond})
	_, err := DoRequest(ctx, srv.Client(), "POST", srv.URL, nil, []byte(`{"model":"x"}`))

	var ue *UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *UpstreamError, got %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("a 50ms configured wait must skip the retry under a 40ms budget, got %d calls", got)
	}
}
