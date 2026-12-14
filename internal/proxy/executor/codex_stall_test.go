package executor

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// codexStallServer sends the given frames, flushes, then holds the response
// open forever until release closes — the stalled-upstream shape of #2322.
func codexStallServer(t *testing.T, release chan struct{}, frames ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, frame := range frames {
			_, _ = w.Write([]byte(frame))
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-release
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv
}

// TestForwardCodexNonStreamStalledSSEFails502 pins the #2322 contract on the
// codex fold lane: one event then a stall must abort the buffered read and
// surface a 502 UpstreamError (combo fallback rotates) — not hang.
func TestForwardCodexNonStreamStalledSSEFails502(t *testing.T) {
	srv := codexStallServer(t, make(chan struct{}),
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL, StallTimeoutMs: 250},
		Provider: "codex",
		APIKey:   "test-key",
		Body:     []byte(`{"model":"gpt-5.1","input":"hi","stream":false}`),
		IsStream: false,
	}
	done := make(chan error, 1)
	go func() { done <- ForwardCodex(rec, req) }()
	select {
	case err := <-done:
		var ue *proxy.UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 UpstreamError from the stalled buffered stream, got %v", err)
		}
		if !strings.Contains(string(ue.Body), "stalled while buffering") {
			t.Fatalf("expected the stall wording, got %s", ue.Body)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("ForwardCodex never returned after the upstream stalled mid-stream: the client hangs")
	}
}

// TestForwardCodexNonStreamResponsesStalledSSEFails502 covers the Responses
// passthrough lane: a /v1/responses client on a Responses-native upstream
// gets the same 502 when the buffered stream stalls.
func TestForwardCodexNonStreamResponsesStalledSSEFails502(t *testing.T) {
	srv := codexStallServer(t, make(chan struct{}),
		"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n")

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      translator.WithClientFormat(t.Context(), translator.ClientFormatResponses),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL, StallTimeoutMs: 250},
		Provider: "codex",
		APIKey:   "test-key",
		Body:     []byte(`{"model":"gpt-5.1","input":"hi","stream":false}`),
		IsStream: false,
	}
	done := make(chan error, 1)
	go func() { done <- ForwardCodex(rec, req) }()
	select {
	case err := <-done:
		var ue *proxy.UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 UpstreamError from the stalled passthrough, got %v", err)
		}
		if !strings.Contains(string(ue.Body), "stalled while buffering") {
			t.Fatalf("expected the stall wording, got %s", ue.Body)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("ForwardCodex never returned after the upstream stalled mid-stream: the client hangs")
	}
}

// TestForwardCodexNonStreamFoldedSSEStillServed proves the watchdog never
// disturbs a stream that completes: the fold still serves the whole answer.
func TestForwardCodexNonStreamFoldedSSEStillServed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"par\"}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(100 * time.Millisecond) // an idle gap shorter than the stall timeout
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"tial\"}\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"partial\"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"))
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL, StallTimeoutMs: 250},
		Provider: "codex",
		APIKey:   "test-key",
		Body:     []byte(`{"model":"gpt-5.1","input":"hi","stream":false}`),
		IsStream: false,
	}
	if err := ForwardCodex(rec, req); err != nil {
		t.Fatalf("healthy stream failed: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if out := rec.Body.String(); !strings.Contains(out, "partial") {
		t.Fatalf("folded reply lost its content: %s", out)
	}
}
