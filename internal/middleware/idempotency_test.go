package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/models"
)

func idempotencyWindow() time.Duration { return DefaultIdempotencyWindow }

// withCaller stamps an authenticated API key into the request — the same value
// RequireApiKey installs and the store-key scoping reads.
func withCaller(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ApiKeyContextKey, &models.APIKey{ID: id}))
}

// TestIdempotencyKeyScopedByCaller pins the tenant boundary: the store key is
// the caller's key id plus the client's idempotency key, so the same client
// key K from two callers never exchanges a stored response.
func TestIdempotencyKeyScopedByCaller(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("caller-a-body"))
	}))

	post := func(caller, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", key)
		if caller != "" {
			req = withCaller(req, caller)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	first := post("key-A", "K")
	if first.Code != http.StatusOK {
		t.Fatalf("first write code = %d, want 200", first.Code)
	}

	t.Run("a different caller's same key runs fresh", func(t *testing.T) {
		second := post("key-B", "K")
		if second.Header().Get("Idempotent-Replay") == "true" {
			t.Fatal("key B's request replayed key A's stored response")
		}
	})

	t.Run("the same caller's retry replays", func(t *testing.T) {
		third := post("key-A", "K")
		if third.Header().Get("Idempotent-Replay") != "true" {
			t.Fatalf("same-caller retry did not replay: marker %q",
				third.Header().Get("Idempotent-Replay"))
		}
		// Key A's write plus key B's fresh run; the replay answers no call.
		if got := calls.Load(); got != 2 {
			t.Fatalf("handler runs = %d, want 2", got)
		}
	})

	t.Run("an unauthenticated caller skips the layer", func(t *testing.T) {
		before := calls.Load()
		post("", "K")
		post("", "K")
		if got := calls.Load(); got != before+2 {
			t.Fatalf("handler runs = %d, want %d: unauthenticated requests must not deduplicate", got, before+2)
		}
	})
}

// TestIdempotencyKeyDeduplicatesWrites is the contract the red proof pinning:
// two writes carrying the same key inside the window are answered by one
// handler run, and the replay is the first response verbatim.
func TestIdempotencyKeyDeduplicatesWrites(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	post := func(key, reqID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if reqID != "" {
			req.Header.Set("X-Request-Id", reqID)
		}
		req = withCaller(req, "key-a")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	first := post("key-1", "")
	if first.Code != http.StatusCreated {
		t.Fatalf("first write code = %d, want 201", first.Code)
	}
	if got := first.Header().Get("Idempotent-Replay"); got != "" {
		t.Fatalf("first write replayed = %q, want empty", got)
	}
	second := post("key-1", "")
	if second.Code != http.StatusCreated {
		t.Fatalf("replayed code = %d, want 201", second.Code)
	}
	if second.Body.String() != `{"ok":true}` {
		t.Fatalf("replayed body = %q, want the first response verbatim", second.Body.String())
	}
	if got := second.Header().Get("Idempotent-Replay"); got != "true" {
		t.Fatalf("replay marker = %q, want true", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler runs = %d, want 1", got)
	}
}

func TestIdempotencyKeyHeaderPrecedence(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		reqID   string
		wantKey string
	}{
		{name: "idempotency key wins over request id", key: "idem", reqID: "req", wantKey: "idem"},
		{name: "request id is the fallback", reqID: "req", wantKey: "req"},
		{name: "no header at all", wantKey: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			if tt.key != "" {
				req.Header.Set("Idempotency-Key", tt.key)
			}
			if tt.reqID != "" {
				req.Header.Set("X-Request-Id", tt.reqID)
			}
			if got := IdempotencyKey(req); got != tt.wantKey {
				t.Fatalf("IdempotencyKey() = %q, want %q", got, tt.wantKey)
			}
		})
	}
}

// TestIdempotencyIgnoresReads pins which requests honour the key: only writes.
func TestIdempotencyIgnoresReads(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Idempotency-Key", "read-key")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2: a read must never be deduplicated", got)
	}
}

// TestIdempotencyWindowExpiry proves the replay window is real: a write after
// it closed runs again.
func TestIdempotencyWindowExpiry(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(func() time.Duration { return 20 * time.Millisecond })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte("x"))
		}))

	post := func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "expiry")
		req = withCaller(req, "key-a")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	post()
	time.Sleep(40 * time.Millisecond)
	post()
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2 after the window closed", got)
	}
}

// TestIdempotencyStreamNotStored pins the carve-out that keeps §4.A: an event
// stream is delivered to its own client and never buffered for a replay.
func TestIdempotencyStreamNotStored(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {}\n\n"))
	}))

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"stream":true}`))
		req.Header.Set("Idempotency-Key", "stream-key")
		req = withCaller(req, "key-a")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	first := post()
	second := post()
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2: a stream must not be stored for replay", got)
	}
	if got := second.Header().Get("Idempotent-Replay"); got != "" {
		t.Fatalf("stream replayed = %q, want empty", got)
	}
	if first.Body.String() != "data: {}\n\n" {
		t.Fatalf("stream body = %q, want the handler's own output", first.Body.String())
	}
}

// TestIdempotencyOversizeNotStored pins the bounded store: a response past the
// ceiling is served once and never replayed, rather than replaying a truncated
// body that would corrupt a client's parse.
func TestIdempotencyOversizeNotStored(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(strings.Repeat("a", IdempotencyMaxStoredBody+1)))
	}))

	post := func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "big")
		req = withCaller(req, "key-a")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	post()
	post()
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2 for an unstorable response", got)
	}
}

// TestIdempotencyZeroWindowDisables pins the settings contract: a zero window
// means "not armed", the cited layer's own disabled value.
func TestIdempotencyZeroWindowDisables(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(func() time.Duration { return 0 })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte("x"))
		}))
	post := func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "off")
		req = withCaller(req, "key-a")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	post()
	post()
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2 when the window is disabled", got)
	}
}

// TestIdempotencyFailureStatusReplayed pins the failure semantics the contract
// carries: whatever status the write produced is what the retry sees, so a
// client cannot use a replay to turn a refused write into an accepted one.
func TestIdempotencyFailureStatusReplayed(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(idempotencyWindow)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "fail")
		req = withCaller(req, "key-a")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	first := post()
	second := post()
	if first.Code != http.StatusTooManyRequests || second.Code != http.StatusTooManyRequests {
		t.Fatalf("codes = %d/%d, want 429 for both", first.Code, second.Code)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler runs = %d, want 1", got)
	}
}

// TestIdempotencyPanicReleasesTheGate proves a crashed write does not park its
// key: the gate is released, so the next attempt runs instead of waiting out
// the ceiling.
func TestIdempotencyPanicReleasesTheGate(t *testing.T) {
	var calls atomic.Int64
	h := Idempotency(func() time.Duration { return time.Minute })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			panic("upstream exploded")
		}))
	// The recovery middleware sits above this one in production, exactly as it
	// is mounted in ProvideRouter; here it only stops the test binary exiting.
	withRecoverer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = recover() }()
		h.ServeHTTP(w, r)
	})

	req := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		r.Header.Set("Idempotency-Key", "crash")
		return withCaller(r, "key-a")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		withRecoverer.ServeHTTP(httptest.NewRecorder(), req())
	}()
	<-done

	second := make(chan struct{})
	go func() {
		defer close(second)
		rec := httptest.NewRecorder()
		withRecoverer.ServeHTTP(rec, req())
		if got := rec.Header().Get("Idempotent-Replay"); got != "" {
			t.Errorf("a crashed write was replayed as %q, want a fresh run", got)
		}
	}()
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the duplicate waited on a crashed write: the gate was not released")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler runs = %d, want 2", got)
	}
}

// TestIdempotencyInFlightDuplicateWaits pins the in-flight half of the
// contract: a duplicate arriving while its write runs is answered by that
// write's result rather than by a second provider call.
func TestIdempotencyInFlightDuplicateWaits(t *testing.T) {
	var calls atomic.Int64
	// The first write holds itself open long enough for the duplicate to arrive
	// while it runs.
	h := Idempotency(func() time.Duration { return time.Second })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				time.Sleep(80 * time.Millisecond)
			}
			_, _ = w.Write([]byte("done"))
		}))

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "inflight")
		req = withCaller(req, "key-a")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- post() }()
	// Arrive while the first write is still running.
	time.Sleep(10 * time.Millisecond)
	second := post()
	<-firstDone

	if second.Body.String() != "done" {
		t.Errorf("duplicate body = %q, want the first write's answer", second.Body.String())
	}
	if got := second.Header().Get("Idempotent-Replay"); got != "true" {
		t.Errorf("duplicate marker = %q, want true", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler runs = %d, want 1: the duplicate must not call the provider again", got)
	}
}
