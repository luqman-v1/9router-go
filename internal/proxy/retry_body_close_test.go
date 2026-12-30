package proxy

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// countingBody records Close calls: a discarded attempt's body must be closed
// before the next attempt dials, or the pooled transport holds the connection.
type countingBody struct {
	io.Reader
	closes *int
}

func (c countingBody) Close() error { *c.closes++; return nil }

func retryResp(status int, closes *int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     "503 Service Unavailable",
		Body:       countingBody{Reader: io.NopCloser(nil), closes: closes},
		Header:     http.Header{},
	}
}

// Two transient 503s then a 200: the two discarded 503 bodies must be closed
// before the next attempt, and a client-gone abandonment must close the body
// it was holding when it returns nil.
func TestRetryTransientUpstreamClosesDiscardedBodies(t *testing.T) {
	closes := 0
	attempts := 0
	send := func(context.Context) (*http.Response, error) {
		attempts++
		switch {
		case attempts <= 2:
			return retryResp(http.StatusServiceUnavailable, &closes), &UpstreamError{StatusCode: http.StatusServiceUnavailable, Body: []byte("overloaded")}
		default:
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: countingBody{Reader: io.NopCloser(nil), closes: &closes}, Header: http.Header{}}, nil
		}
	}
	ctx := WithRetryPolicy(context.Background(), RetryPolicyOverride{Attempts: 2, Delay: time.Millisecond})
	resp, err := retryTransientUpstream(ctx, send)
	if err != nil {
		t.Fatalf("retryTransientUpstream() error = %v, want served", err)
	}
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %v, want 200", resp)
	}
	if closes != 2 {
		t.Fatalf("discarded bodies closed = %d, want 2", closes)
	}
}

func TestRetryTransientUpstreamClosesBodyOnAbandonedRetry(t *testing.T) {
	closes := 0
	ctx, cancel := context.WithCancel(context.Background())
	send := func(context.Context) (*http.Response, error) {
		// The client is gone by the time the first failure would sleep.
		go func() { time.Sleep(time.Millisecond); cancel() }()
		return retryResp(http.StatusServiceUnavailable, &closes), &UpstreamError{StatusCode: http.StatusServiceUnavailable, Body: []byte("overloaded")}
	}
	policyCtx := WithRetryPolicy(ctx, RetryPolicyOverride{Attempts: 2, Delay: 50 * time.Millisecond})
	resp, err := retryTransientUpstream(policyCtx, send)
	// Current contract: the abandonment returns the last upstream error, not
	// the cancel reason — this test pins the leak fix, not that contract.
	if err == nil {
		t.Fatal("retryTransientUpstream() error = nil, want client-gone error")
	}
	if resp != nil {
		t.Fatalf("resp = %v, want nil on abandonment", resp)
	}
	if closes != 1 {
		t.Fatalf("held body closed on abandonment = %d, want 1", closes)
	}
}
