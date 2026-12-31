package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

func failedAttempt(status int) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(nil)},
		&UpstreamError{StatusCode: status, Body: []byte("overloaded")}
}

// A client that hangs up during the retry wait must surface as a
// cancellation, not as the upstream failure: the fallback loop classifies
// the upstream error and parks the account (per-model lock, rate-limit
// lock, affinity eviction) for a request whose client is gone, where the
// upstream verdict says nothing about the account's health for the next
// caller.
func TestRetryTransientUpstreamAbandonmentReturnsCancellation(t *testing.T) {
	attempts := 0
	ctx, cancel := context.WithCancel(context.Background())
	send := func(context.Context) (*http.Response, error) {
		attempts++
		go func() { time.Sleep(time.Millisecond); cancel() }()
		return failedAttempt(http.StatusServiceUnavailable)
	}
	policyCtx := WithRetryPolicy(ctx, RetryPolicyOverride{Attempts: 2, Delay: 50 * time.Millisecond})
	resp, err := retryTransientUpstream(policyCtx, send)
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry after the client is gone)", attempts)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if resp != nil {
		t.Fatalf("resp = %v, want nil on abandonment", resp)
	}
}

// A served retry is untouched: two 503s then a 200 still answers 200.
func TestRetryTransientUpstreamStillServesAfterTransientFailures(t *testing.T) {
	attempts := 0
	send := func(context.Context) (*http.Response, error) {
		attempts++
		if attempts <= 2 {
			return failedAttempt(http.StatusServiceUnavailable)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(nil)}, nil
	}
	policyCtx := WithRetryPolicy(context.Background(), RetryPolicyOverride{Attempts: 2, Delay: time.Millisecond})
	resp, err := retryTransientUpstream(policyCtx, send)
	if err != nil {
		t.Fatalf("error = %v, want served", err)
	}
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %v, want 200", resp)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}
