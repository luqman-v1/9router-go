package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestDoRequestDoesNotReplayEndpoint403 pins issue #2814: a 403 the endpoint
// itself answered (text/plain body, no X-Proxy-Error) is not a proxy failure.
// A full response with a status code means the request reached the far end;
// classifying it as a proxy refusal re-dials it direct, running a
// non-idempotent paid POST twice — the hazard the SendOnce doc already names.
func TestDoRequestDoesNotReplayEndpoint403(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("forbidden by the endpoint itself"))
	}))
	defer srv.Close()

	_, err := DoRequest(context.Background(), srv.Client(), http.MethodPost,
		srv.URL+"/v1/chat/completions", nil, []byte(`{"model":"x","messages":[]}`))
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("DoRequest error = %v, want *UpstreamError", err)
	}
	if ue.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", ue.StatusCode)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d, want 1 (an endpoint 403 must not be replayed)", got)
	}
}
