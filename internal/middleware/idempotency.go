package middleware

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// Idempotency-key deduplication for the gateway's write requests.
//
// Ported from the OmniRoute contract (src/lib/idempotencyLayer.ts): a request
// carrying an idempotency key is answered from the stored response while the
// replay window is open, so a client retry does not call the provider twice.
// Only the behaviour is ported — the in-memory store, its bounds and the
// streaming carve-out below are this repo's own (§4.A stream instead of
// buffering, §4.G bound everything that grows).

const (
	// DefaultIdempotencyWindow is the replay window used when the operator set
	// nothing. It is the cited contract's own default.
	DefaultIdempotencyWindow = 5 * time.Second

	// IdempotencyMaxEntries bounds the completed-response map. A map keyed by a
	// client-supplied value without a bound is a memory leak with a schedule,
	// so a store at the bound simply stops recording: the layer stays fail-open
	// and the next request is served fresh.
	IdempotencyMaxEntries = 4096

	// IdempotencyMaxStoredBody bounds one stored response. A completion larger
	// than this is not replayable and is served to its own client only.
	IdempotencyMaxStoredBody = 1 << 20

	// IdempotencyWaitCeiling bounds how long a duplicate waits for the write it
	// duplicates. A first write slower than this is treated as gone: the
	// duplicate runs rather than pinning a goroutine to an unbounded upstream
	// call on a 1 vCPU box.
	IdempotencyWaitCeiling = 30 * time.Second
)

// idempotentMethods are the write verbs the layer honours. OmniRoute arms it on
// /v1 writes; a read carries no response worth replaying. A request that sends
// neither header is untouched, so the layer is inert for every client that does
// not opt in — including the dashboard SPA, which stamps neither.
var idempotentMethods = map[string]bool{
	http.MethodPost: true,
	http.MethodPut:  true,
}

// IdempotencyKey returns the key a request carries, or "" when it carries none.
// The precedence is the cited contract's: Idempotency-Key first, X-Request-Id
// as the fallback for a client that already stamps one.
func IdempotencyKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	if key := strings.TrimSpace(r.Header.Get("Idempotency-Key")); key != "" {
		return key
	}
	return strings.TrimSpace(r.Header.Get("X-Request-Id"))
}

// idempotencyEntry is one stored response.
type idempotencyEntry struct {
	status      int
	contentType string
	body        []byte
	expiresAt   time.Time
}

// idempotencyCall is a write currently running under a key. A duplicate that
// arrives while it runs waits on done and is then answered by its result.
type idempotencyCall struct {
	done  chan struct{}
	entry *idempotencyEntry
}

type idempotencyStore struct {
	mu   sync.Mutex
	live map[string]*idempotencyCall
	done map[string]idempotencyEntry
}

func newIdempotencyStore() *idempotencyStore {
	return &idempotencyStore{live: map[string]*idempotencyCall{}, done: map[string]idempotencyEntry{}}
}

// pruneDone drops expired entries and reports whether one more fits.
func (s *idempotencyStore) pruneDone(now time.Time) bool {
	for k, e := range s.done {
		if !now.Before(e.expiresAt) {
			delete(s.done, k)
		}
	}
	return len(s.done) < IdempotencyMaxEntries
}

// idempotencyRecorder captures a response so it can be stored. It never
// buffers an event stream: a replayed SSE stream would be a second, different
// stream than the one the provider produced, and buffering it whole is the
// thing §4.A exists to prevent.
type idempotencyRecorder struct {
	http.ResponseWriter
	status      int
	body        []byte
	contentType string
	stream      bool
	oversize    bool
}

func (r *idempotencyRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
		r.contentType = r.Header().Get("Content-Type")
		r.stream = isEventStream(r.contentType)
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *idempotencyRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	if !r.stream && !r.oversize {
		if len(r.body)+len(b) > IdempotencyMaxStoredBody {
			r.oversize = true
			r.body = nil
		} else {
			r.body = append(r.body, b...)
		}
	}
	return r.ResponseWriter.Write(b)
}

func (r *idempotencyRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.NewResponseController reach the wrapped writer (hijack,
// deadlines, ReadFrom), so wrapping does not silently downgrade the handler.
func (r *idempotencyRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func isEventStream(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "text/event-stream")
}

// replayable reports whether the captured response may be stored and replayed.
func (r *idempotencyRecorder) replayable() bool {
	return !r.stream && !r.oversize && r.body != nil
}

// Idempotency returns the middleware. window resolves the replay window and is
// only called for a request that carries a key, exactly like the cited
// contract's settings read.
func Idempotency(window func() time.Duration) func(http.Handler) http.Handler {
	store := newIdempotencyStore()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !idempotentMethods[r.Method] {
				next.ServeHTTP(w, r)
				return
			}
			key := IdempotencyKey(r)
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			// The layer runs behind RequireApiKey, and the store key carries
			// the caller's key id: a raw client-supplied value is shared by
			// every caller, so a low-entropy id from one could replay
			// another's stored response (#2835). A request with no key in
			// context has no identity to scope with and skips the layer.
			apiKeyObj := GetAuthenticatedApiKey(r)
			if apiKeyObj == nil || apiKeyObj.ID == "" {
				next.ServeHTTP(w, r)
				return
			}
			key = apiKeyObj.ID + ":" + key
			if window == nil {
				next.ServeHTTP(w, r)
				return
			}
			win := window()
			if win <= 0 {
				// Zero is the contract's "disabled": the write runs untouched.
				next.ServeHTTP(w, r)
				return
			}

			now := time.Now()
			store.mu.Lock()
			if e, ok := store.done[key]; ok && now.Before(e.expiresAt) {
				store.mu.Unlock()
				replayIdempotent(w, e)
				return
			}
			if call, ok := store.live[key]; ok {
				store.mu.Unlock()
				// The write this duplicates is still running. Wait for it and
				// answer from its result; the ceiling keeps a slow upstream from
				// parking this goroutine indefinitely.
				timer := time.NewTimer(IdempotencyWaitCeiling)
				select {
				case <-call.done:
					timer.Stop()
					if e := call.entry; e != nil && time.Now().Before(e.expiresAt) {
						replayIdempotent(w, *e)
						return
					}
				case <-timer.C:
				}
				next.ServeHTTP(w, r)
				return
			}
			call := &idempotencyCall{done: make(chan struct{})}
			store.live[key] = call
			store.mu.Unlock()

			rec := &idempotencyRecorder{ResponseWriter: w}
			// A panic must not leave the key parked in live: the deferred
			// release runs on the way out either way.
			defer func() {
				var entry *idempotencyEntry
				now := time.Now()
				if rec.replayable() {
					stored := idempotencyEntry{
						status:      rec.status,
						contentType: rec.contentType,
						body:        rec.body,
						expiresAt:   now.Add(win),
					}
					store.mu.Lock()
					if store.pruneDone(now) {
						store.done[key] = stored
						entry = &stored
					}
					store.mu.Unlock()
				}
				store.mu.Lock()
				delete(store.live, key)
				store.mu.Unlock()
				call.entry = entry
				close(call.done)
			}()
			next.ServeHTTP(rec, r)
		})
	}
}

// replayIdempotent writes a stored response back verbatim, so a retry sees the
// status and body its first attempt saw.
func replayIdempotent(w http.ResponseWriter, e idempotencyEntry) {
	if e.contentType != "" {
		w.Header().Set("Content-Type", e.contentType)
	}
	w.Header().Set("Idempotent-Replay", "true")
	w.WriteHeader(e.status)
	_, _ = w.Write(e.body)
}
