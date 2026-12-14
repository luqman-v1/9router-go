package chat

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// TestHandleResponses_NonStreamingStalledSSEFails502 pins the #2322 contract:
// an SSE-only upstream that answers a non-streaming request, emits one frame
// and then stalls must fail the buffered reply with 502 — not hang the client.
func TestHandleResponses_NonStreamingStalledSSEFails502(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-release // stall: no further frames, no EOF
	}))
	t.Cleanup(func() { close(release); upstream.Close() })

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "bn", "conn-responses-stall", "sk-stall", upstream.URL)
	handler := NewChatHandler(db.NewRepo(database))
	t.Setenv("STREAM_STALL_TIMEOUT_MS", "250")

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(`{"model":"bn/fake-model","input":"ping"}`)))
	rec := httptest.NewRecorder()

	done := make(chan int, 1)
	go func() {
		handler.HandleResponses(rec, req)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusBadGateway {
			t.Fatalf("expected 502 after the stalled stream, got %d: %s", code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "stalled while buffering") {
			t.Fatalf("expected the stall wording in the error body: %s", rec.Body.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("buffered reply never returned after the upstream stalled mid-stream: the client hangs")
	}
}

// TestHandleResponses_NonStreamingFoldedSSEStillServed proves the watchdog
// never disturbs a stream that keeps flowing: idle gaps shorter than the
// stall timeout still fold into the same Response object as before.
func TestHandleResponses_NonStreamingFoldedSSEStillServed(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"pon\"}}]}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(100 * time.Millisecond) // an idle gap shorter than the stall timeout
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"g\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "bn", "conn-responses-fold", "sk-fold", upstream.URL)
	handler := NewChatHandler(db.NewRepo(database))
	t.Setenv("STREAM_STALL_TIMEOUT_MS", "250")

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(`{"model":"bn/fake-model","input":"ping"}`)))
	rec := httptest.NewRecorder()
	handler.HandleResponses(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if !strings.Contains(out, "pong") || !strings.Contains(out, `"status":"completed"`) {
		t.Fatalf("folded reply lost its content: %s", out)
	}
}
