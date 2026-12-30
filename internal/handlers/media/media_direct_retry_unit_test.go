package media

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/handlers/chat"
)

// failingTransport refuses every dial, standing in for a pooled client whose
// proxy (or guarded dialer) cannot reach the upstream.
type failingTransport struct {
	mu    sync.Mutex
	dials int
}

func (t *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.dials++
	t.mu.Unlock()
	return nil, errors.New("dial tcp: connection refused")
}

// TestDoDirectOrClient_AllowDirectRetry pins the retry switch: the single
// direct retry happens only when the caller allows it, so a proxy-assigned
// connection's credentials can never leave from the host IP.
func TestDoDirectOrClient_AllowDirectRetry(t *testing.T) {
	var upstreamHits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	newReq := func(t *testing.T) *http.Request {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, upstream.URL, strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		return req
	}
	pooled := &http.Client{Transport: &failingTransport{}}

	t.Run("allowed_retry_still_goes_direct_once", func(t *testing.T) {
		resp, err := doDirectOrClient(context.Background(), pooled, newReq(t), true)
		if err != nil {
			t.Fatalf("expected the direct retry to answer, got %v", err)
		}
		_ = resp.Body.Close()
		if got := atomic.LoadInt32(&upstreamHits); got != 1 {
			t.Errorf("upstream hits = %d, want 1 (the single direct retry)", got)
		}
	})

	t.Run("disallowed_retry_never_dials_direct", func(t *testing.T) {
		resp, err := doDirectOrClient(context.Background(), pooled, newReq(t), false)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected the transport error to surface")
		}
		if got := atomic.LoadInt32(&upstreamHits); got != 1 {
			t.Errorf("upstream hits = %d, want 1 (no direct dial added)", got)
		}
	})
}

// TestShouldRetryDirect pins the egress rule: a connection that carries any
// egress override (pool, resolved proxy, or a legacy per-connection proxy) is
// never retried from the host IP; connectionless lanes keep the retry.
func TestShouldRetryDirect(t *testing.T) {
	tests := []struct {
		name     string
		connData *chat.ConnectionData
		want     bool
	}{
		{"no connection keeps the bing/google retry", nil, true},
		{"plain apikey connection", &chat.ConnectionData{APIKey: "sk"}, true},
		{"proxy pool assigned", &chat.ConnectionData{ProxyPoolID: "pool-1"}, false},
		{"resolved pool proxy", &chat.ConnectionData{ResolvedProxyURL: "http://proxy:8080"}, false},
		{"legacy connection proxy", &chat.ConnectionData{ConnectionProxyEnabled: true, ConnectionProxyURL: "http://proxy:8080"}, false},
		{"proxy flag without a url is not an override", &chat.ConnectionData{ConnectionProxyEnabled: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRetryDirect(tt.connData); got != tt.want {
				t.Errorf("shouldRetryDirect(%+v) = %v, want %v", tt.connData, got, tt.want)
			}
		})
	}
}
