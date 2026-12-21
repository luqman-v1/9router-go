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

// Lane-level pins for issue #2927: the resilience account semaphore is held for
// the duration of the request. For a stream that is when the relay ends, not
// when headers arrive.

// TestForwardRequest_StreamHoldsAccountSlot pins that a second streaming
// request against the same account cannot dial upstream while the first
// stream's relay is still running (concurrency limit 1).
func TestForwardRequest_StreamHoldsAccountSlot(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	var hits atomic.Int32
	frameWritten := make(chan struct{})
	finishStream := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := maxInFlight.Load()
			if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
				break
			}
		}
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeEventStream)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"first\"}}]}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush() // headers + first frame must reach the client now, mid-generation
		}
		if hits.Add(1) == 1 {
			select {
			case frameWritten <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			<-finishStream
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.Resilience = resilience.NewController(
		resilience.BreakerOptions{},
		resilience.SemaphoreOptions{MaxConcurrency: 1, Timeout: 5 * time.Second},
	)
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	provider := "test-" + t.Name()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	run := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, true, false, &streamMetrics{}, nil, provider, false, false); err != nil {
			t.Errorf("forwardRequest: %v", err)
		}
		return rec
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- run() }()

	<-frameWritten // first stream is mid-relay, holding (or, pre-fix, having released) its slot
	time.Sleep(300 * time.Millisecond)
	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondDone <- run() }()
	time.Sleep(300 * time.Millisecond) // a leaked slot lets the second request dial upstream now

	if got := maxInFlight.Load(); got != 1 {
		t.Errorf("concurrent upstream dials = %d, want 1 (the account slot must cover the whole relay)", got)
	}
	close(finishStream)

	first, second := <-firstDone, <-secondDone
	for _, rec := range []*httptest.ResponseRecorder{first, second} {
		if out := rec.Body.String(); !strings.Contains(out, "finish_reason") || !strings.Contains(out, "[DONE]") {
			t.Errorf("incomplete stream relayed:\n%s", out)
		}
	}
}

// TestForwardRequest_NonStreamReleasesSlot pins the other half: a completed
// non-stream request has released its slot by the time forwardRequest returns.
func TestForwardRequest_NonStreamReleasesSlot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	h.Resilience = resilience.NewController(
		resilience.BreakerOptions{},
		resilience.SemaphoreOptions{MaxConcurrency: 1, Timeout: 200 * time.Millisecond},
	)
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	provider := "test-" + t.Name()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, false, false, &streamMetrics{}, nil, provider, false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}

	// The slot must be free again: this admit would time out (and refuse) if
	// the finished request still held it.
	hold, ok := h.resilienceAdmit(context.Background(), provider, cfg)
	if !ok {
		t.Fatal("account slot still held after a non-stream request completed")
	}
	hold()
}
