package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/resilience"
)

// Lane-level pins for issue #2936: a stream-recovery reopen is a fresh
// upstream dial, so it must pass the same admission control as the original
// request and be visible in the request's attempt log.

func reopenTruncatingServer(t *testing.T, hits *atomic.Int32, frameWritten chan struct{}, allowTruncate chan struct{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeEventStream)
		w.WriteHeader(http.StatusOK)
		if hits.Add(1) == 1 {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"par\"}}]}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush() // headers + frame reach the client before the cut
			}
			if frameWritten != nil {
				frameWritten <- struct{}{}
				<-allowTruncate
			}
			return // cut: EOF without a terminal marker
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"recovered\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
}

// TestForwardRequest_StreamRecoveryReopenAdmitsThroughSemaphore pins that a
// reopen cannot dial while the account's slot is taken: a full semaphore makes
// the recovery give up instead of dialing.
func TestForwardRequest_StreamRecoveryReopenAdmitsThroughSemaphore(t *testing.T) {
	t.Setenv("STREAM_RECOVERY_ENABLED", "1")
	var hits atomic.Int32
	frameWritten := make(chan struct{})
	allowTruncate := make(chan struct{})
	srv := reopenTruncatingServer(t, &hits, frameWritten, allowTruncate)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.Resilience = resilience.NewController(
		resilience.BreakerOptions{},
		resilience.SemaphoreOptions{MaxConcurrency: 1, Timeout: 300 * time.Millisecond},
	)
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	provider := "test-" + t.Name()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	done := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		done <- h.forwardRequest(context.Background(), rec, cfg, "k", body, true, false, &streamMetrics{}, nil, provider, false, false)
	}()

	<-frameWritten // headers are out; the initial request's header-time release has run
	hold, ok := h.resilienceAdmit(context.Background(), provider, cfg)
	if !ok {
		t.Fatal("could not take the account slot after the initial request's header-time release")
	}
	close(allowTruncate) // cut the stream; the reopen fires while the slot is held
	if err := <-done; err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	hold()

	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d, want 1 (a reopen must not dial while the account slot is taken)", got)
	}
	if out := rec.Body.String(); strings.Contains(out, "recovered") {
		t.Errorf("a semaphore-refused reopen still recovered from a hidden dial:\n%s", out)
	}
}

// TestForwardRequest_StreamRecoveryReopenRecordsAttempt pins the observability
// half: a successful reopen shows up in the request's fallback attempt log,
// and its slot is released once its body is closed.
func TestForwardRequest_StreamRecoveryReopenRecordsAttempt(t *testing.T) {
	t.Setenv("STREAM_RECOVERY_ENABLED", "1")
	var hits atomic.Int32
	srv := reopenTruncatingServer(t, &hits, nil, nil)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.Resilience = resilience.NewController(
		resilience.BreakerOptions{},
		resilience.SemaphoreOptions{MaxConcurrency: 1, Timeout: 300 * time.Millisecond},
	)
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	provider := "test-" + t.Name()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	rec := httptest.NewRecorder()
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)
	if err := h.forwardRequest(ctx, rec, cfg, "k", body, true, false, &streamMetrics{}, nil, provider, false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream hits = %d, want 2 (one invisible reopen)", got)
	}

	attempts := recorder.Snapshot()
	if len(attempts) != 1 {
		t.Fatalf("attempt log has %d entries, want the reopen recorded", len(attempts))
	}
	a := attempts[0]
	if a.Provider != provider {
		t.Errorf("reopen attempt provider = %q, want %q", a.Provider, provider)
	}
	if a.Model != "x" {
		t.Errorf("reopen attempt model = %q, want x", a.Model)
	}
	if a.StatusCode != http.StatusOK {
		t.Errorf("reopen attempt status = %d, want 200", a.StatusCode)
	}
	if a.Error != "" {
		t.Errorf("reopen attempt error = %q, want none", a.Error)
	}

	// The reopen's slot rides the body close: it must be free again now.
	hold, ok := h.resilienceAdmit(context.Background(), provider, cfg)
	if !ok {
		t.Fatal("account slot still held after the reopen's body was closed")
	}
	hold()
}
