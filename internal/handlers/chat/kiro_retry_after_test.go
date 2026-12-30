package chat

import (
	"net/http"
	"testing"
	"time"
)

// Kiro's IDE and CLI state their throttle window in AWS-style millisecond
// carriers, not in Retry-After. Before this was read, a Kiro 429 got the
// classifier's 2s base and the account came back before the window Kiro
// itself declared.
func TestKiroWaitDelayCarriers(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		body   string
		want   time.Duration
	}{
		{
			name:   "Kiro IDE header is milliseconds",
			header: http.Header{"X-Amzn-Kiro-Ratelimit-Retry-After": []string{"12500"}},
			want:   12500 * time.Millisecond,
		},
		{
			name:   "AWS SDK header is milliseconds",
			header: http.Header{"X-Amz-Retry-After": []string{"27000"}},
			want:   27 * time.Second,
		},
		{
			name: "body retryAfterMilliseconds",
			body: `{"message":"Too many requests","retryAfterMilliseconds":20000}`,
			want: 20 * time.Second,
		},
		{
			name: "nested retryAfterMilliseconds",
			body: `{"error":{"message":"Too many requests","retryAfterMilliseconds":4500}}`,
			want: 4500 * time.Millisecond,
		},
		{
			name:   "longest carrier wins",
			header: http.Header{"X-Amz-Retry-After": []string{"5000"}},
			body:   `{"retryAfterMilliseconds":20000}`,
			want:   20 * time.Second,
		},
		{name: "none", body: `{"message":"Too many requests"}`, want: 0},
		{name: "negative is no wait", body: `{"retryAfterMilliseconds":-5}`, want: 0},
		{name: "past the horizon is no wait", body: `{"retryAfterMilliseconds":90000000}`, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ue := &upstreamError{StatusCode: http.StatusTooManyRequests, Header: tt.header, Body: []byte(tt.body)}
			got, ok := kiroWaitDelay(ue)
			if tt.want == 0 {
				if ok {
					t.Errorf("kiroWaitDelay = %v, want no wait", got)
				}
				return
			}
			if !ok {
				t.Fatalf("kiroWaitDelay found no wait in %q", tt.body)
			}
			if got != tt.want {
				t.Errorf("kiroWaitDelay = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestKiroWaitFeedsCooldownAndClientHeader(t *testing.T) {
	ue := &upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"X-Amzn-Kiro-Ratelimit-Retry-After": []string{"12500"}},
		Body:       []byte(`{"error":{"message":"Too many requests","code":"rate_limit_exceeded"}}`),
	}
	if wait, ok := retryAfterWait(ue); !ok || wait != 12500*time.Millisecond {
		t.Errorf("retryAfterWait = %v, %v; want 12.5s, true", wait, ok)
	}
	// The classifier supplies 2s; the stated Kiro window replaces it.
	if sec := retryableCooldownSec(ue.StatusCode, 2*time.Second, ue, "kiro"); sec != 13 {
		t.Errorf("retryableCooldownSec = %ds, want 13s (ceil of 12.5s)", sec)
	}
	if got := clientRetryAfter(ue); got != "13" {
		t.Errorf("clientRetryAfter = %q, want %q", got, "13")
	}
	// A standard header still wins, byte for byte.
	ue.Header.Set("Retry-After", "60")
	if got := clientRetryAfter(ue); got != "60" {
		t.Errorf("clientRetryAfter = %q, want the upstream's %q", got, "60")
	}
}
