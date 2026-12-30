package chat

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// Per-provider upstream wait bound (issue #2686): a custom node's stored
// upstreamTimeoutMs bounds each wait the upstream makes the request spend —
// the whole call on a non-streaming request, each chunk gap on a stream —
// while the global TotalRequestTimeoutMs stays the default and outer bound.
// These tests drive the entry point, because the knob only means something
// once it reaches the dispatch's response-body watchdog and attempt context.

// seedTimedNode wires one custom node (id = the provider the dispatch sees),
// one active connection under it and the stored upstreamTimeoutMs. The timeout
// column is written with raw SQL so this file compiles on a tree that does not
// carry the feature yet: the failure it shows there is the knob being
// unstorable, not a missing symbol.
func seedTimedNode(t *testing.T, repo *db.Repo, database *sql.DB, nodeID, nodeURL string, timeoutMs int) {
	t.Helper()
	if _, err := repo.CreateProviderNode(nodeID, "openai-compatible", nodeID,
		`{"prefix":"`+nodeID+`","apiType":"openai-compatible","baseUrl":"`+nodeURL+`"}`,
	); err != nil {
		t.Fatalf("CreateProviderNode %s: %v", nodeID, err)
	}
	seedAvailabilityConnection(t, repo, "conn-"+nodeID, nodeID, 1, nodeURL)
	if timeoutMs > 0 {
		if _, err := database.Exec(`UPDATE providerNodes SET upstreamTimeoutMs = ? WHERE id = ?`, timeoutMs, nodeID); err != nil {
			t.Fatalf("store upstreamTimeoutMs: %v", err)
		}
	}
}

// TestProviderNodeUpstreamTimeoutBoundsStalledStream pins the stream half of
// the contract: a stalled upstream ends the reply well inside the 6-minute
// default watchdog instead of hanging the client. The node's own value must do
// the work — no STREAM_STALL_TIMEOUT_MS env, so on a tree without the feature
// this test fails on the 10s guard, not on a compile error.
func TestProviderNodeUpstreamTimeoutBoundsStalledStream(t *testing.T) {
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
	repo := db.NewRepo(database)
	seedTimedNode(t, repo, database, "node-slow", upstream.URL, 250)
	handler := NewChatHandler(repo)

	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"node-slow/fake-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`)))
	rec := httptest.NewRecorder()

	done := make(chan int, 1)
	go func() {
		handler.HandleChatCompletions(rec, req)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		// Headers are already on the wire when the watchdog fires mid-stream,
		// so the failure is a cut stream, not a new status: the reply must
		// have ENDED (returned here) promptly, closed by the in-band stall
		// error frame and never by a fabricated successful finish_reason
		// (the [DONE] that follows the error frame only closes the SSE
		// framing, issue #2914).
		if code != http.StatusOK {
			t.Fatalf("stalled stream status = %d, want the already-started 200: %s", code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"message":"stream stall timeout"`) {
			t.Fatalf("the stalled stream must end with the stall error frame: %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "finish_reason") {
			t.Fatalf("the stalled stream must not read as a completed turn: %s", rec.Body.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("streamed reply never returned after the node's upstream timeout: the client hangs")
	}
}

// TestProviderNodeUpstreamTimeoutKeepsHealthyStreamsAlive pins the other half:
// gaps shorter than the node's timeout keep flowing — the watchdog resets on
// every chunk, so a long stream a node merely throttles is not killed.
func TestProviderNodeUpstreamTimeoutKeepsHealthyStreamsAlive(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 3; i++ {
			_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(100 * time.Millisecond) // gaps under the node's 500ms bound
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedTimedNode(t, repo, database, "node-steady", upstream.URL, 500)
	handler := NewChatHandler(repo)

	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"node-steady/fake-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`)))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("healthy stream status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := strings.Count(rec.Body.String(), "delta"); got < 3 {
		t.Fatalf("healthy stream lost chunks: %d in %s", got, rec.Body.String())
	}
}

// TestProviderNodeUpstreamTimeoutBoundsNonStreamCall pins the non-stream half:
// an upstream that never answers inside the node's bound fails the attempt
// fast enough to fail over, instead of the call sitting until a global default.
func TestProviderNodeUpstreamTimeoutBoundsNonStreamCall(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second) // far past the node's 250ms bound
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"late"}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedTimedNode(t, repo, database, "node-late", upstream.URL, 250)
	handler := NewChatHandler(repo)

	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"node-late/fake-model","messages":[{"role":"user","content":"hi"}]}`)))
	rec := httptest.NewRecorder()

	done := make(chan int, 1)
	start := time.Now()
	go func() {
		handler.HandleChatCompletions(rec, req)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code == http.StatusOK {
			t.Fatalf("a call past the node's upstream timeout was served (%.1fs): %s", time.Since(start).Seconds(), rec.Body.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("non-streaming reply never returned past the node's upstream timeout: the client hangs")
	}
}

// TestProviderNodeUpstreamTimeoutResolution pins the resolution rule: the node
// value tightens the global bound, never exceeds it, and a node that stores
// nothing (0) inherits — the global setting governs, or no bound at all.
func TestProviderNodeUpstreamTimeoutResolution(t *testing.T) {
	repo := newTestRepo(t)
	if _, err := repo.CreateProviderNode("node-nara", "openai-compatible", "Nara",
		`{"prefix":"nara","apiType":"openai-compatible","baseUrl":"https://example.test/v1"}`,
	); err != nil {
		t.Fatalf("CreateProviderNode: %v", err)
	}
	handler := NewChatHandler(repo)

	setGlobal := func(t *testing.T, ms int) {
		t.Helper()
		if err := repo.UpdateSettingsRaw(map[string]any{TotalRequestTimeoutSetting: ms}); err != nil {
			t.Fatal(err)
		}
	}
	setTimeout := func(t *testing.T, ms int) {
		t.Helper()
		// Raw SQL, not SetProviderLimits: the knob must reach the dispatch
		// from storage alone, and on a tree without the column this fails
		// with the storage gap instead of a missing symbol.
		if _, err := repo.RawDB().Exec(`UPDATE providerNodes SET upstreamTimeoutMs = ? WHERE id = 'node-nara'`, ms); err != nil {
			t.Fatal(err)
		}
	}

	// Each subtest is its own request: the limits cache is per request, so a
	// shared state would remember the first read for the rest of the test.
	resolve := func(t *testing.T) time.Duration {
		t.Helper()
		return handler.providerUpstreamTimeout(withProviderLimitState(context.Background()), "node-nara")
	}

	t.Run("nothing stored inherits the global regime", func(t *testing.T) {
		setGlobal(t, 0)
		setTimeout(t, 0)
		if got := resolve(t); got != 0 {
			t.Fatalf("unset node value resolved %v, want 0 (inherit)", got)
		}
	})

	t.Run("nothing stored keeps the global off the per-node path", func(t *testing.T) {
		setGlobal(t, 5_000)
		setTimeout(t, 0)
		if got := resolve(t); got != 0 {
			t.Fatalf("unset node value with a global resolved %v, want 0 (the global governs as before)", got)
		}
	})

	t.Run("node value alone governs", func(t *testing.T) {
		setGlobal(t, 0)
		setTimeout(t, 30_000)
		if got := resolve(t); got != 30*time.Second {
			t.Fatalf("node-only value resolved %v, want 30s", got)
		}
	})

	t.Run("node value tightens the global", func(t *testing.T) {
		setGlobal(t, 60_000)
		setTimeout(t, 30_000)
		if got := resolve(t); got != 30*time.Second {
			t.Fatalf("resolved %v, want the node's 30s", got)
		}
	})

	t.Run("the global stays the outer bound", func(t *testing.T) {
		setGlobal(t, 60_000)
		setTimeout(t, 90_000)
		if got := resolve(t); got != time.Minute {
			t.Fatalf("resolved %v, want the global 60s — a node value may tighten, never exceed", got)
		}
	})
}

// TestWithProviderAttemptDeadline pins the attempt-bound shape: the deadline is
// not the total-request marker (its expiry must fail over like any upstream
// failure), and an existing tighter deadline — the client's or the global
// total's — is kept, so the node value never extends one.
func TestWithProviderAttemptDeadline(t *testing.T) {
	t.Run("zero is off", func(t *testing.T) {
		ctx, cancel := withProviderAttemptDeadline(context.Background(), 0)
		defer cancel()
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("a zero bound set a deadline")
		}
		if isRequestDeadline(ctx) {
			t.Fatal("the attempt bound must never carry the total-request marker")
		}
	})

	t.Run("a positive bound is set unmarked", func(t *testing.T) {
		ctx, cancel := withProviderAttemptDeadline(context.Background(), time.Minute)
		defer cancel()
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("the bound set no deadline")
		}
		if isRequestDeadline(ctx) {
			t.Fatal("the attempt bound must never carry the total-request marker")
		}
	})

	t.Run("a tighter existing deadline is kept", func(t *testing.T) {
		base, baseCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer baseCancel()
		ctx, cancel := withProviderAttemptDeadline(base, time.Hour)
		defer cancel()
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("the kept deadline vanished")
		}
		if remaining := time.Until(deadline); remaining > 6*time.Second {
			t.Fatalf("deadline is %v away, want the caller's 5s to win", remaining)
		}
	})
}
