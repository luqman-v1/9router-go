package proxy

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"9router/proxy/internal/translator"
)

// WriteSSEHeaders sets standard SSE headers on the response and writes HTTP 200.
// Returns the http.Flusher if the ResponseWriter supports it.
func WriteSSEHeaders(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	f, _ := w.(http.Flusher)
	if f != nil {
		f.Flush()
	}
	return f
}

// SSECopy lives in sse_copy.go.

// DefaultHeartbeatInterval is the default period for sending SSE keep-alive ping comments.
// Set to 15 seconds so strict clients (Oh My Pi / Cline / Roo) with 30-60s idle timeouts
// never consider the stream stalled during prolonged thinking/reasoning phases.
const DefaultHeartbeatInterval = 15 * time.Second

// HeartbeatWriter wraps an http.ResponseWriter to periodically emit an SSE keep-alive
// frame (": keep-alive\n\n" by default) when no data has been written for the interval.
// Thread-safe: synchronizes concurrent writes, flushes, and heartbeat ticks.
type HeartbeatWriter struct {
	w         http.ResponseWriter
	flusher   http.Flusher
	interval  time.Duration
	frame     []byte
	keepalive *responsesKeepAlive
	lastWrite time.Time
	mu        sync.Mutex
	stopCh    chan struct{}
	done      bool
}

// DefaultHeartbeatFrame is the SSE comment heartbeat every OpenAI/Claude lane sends.
var DefaultHeartbeatFrame = []byte(": keep-alive\n\n")

// NewHeartbeatWriter starts a background ticker that emits the lane's
// keep-alive every interval if no writes occurred since the last interval.
//
// The frame follows the client wire format carried on ctx: the
// ": keep-alive" comment every Chat Completions and Claude Messages lane
// sends, or a response.in_progress event for a /v1/responses client, which
// parses SSE events and has no reader for a comment line. An explicit
// per-lane frame stays the job of NewHeartbeatWriterWithFrame.
// Call Close() when the stream completes to terminate the ticker.
func NewHeartbeatWriter(ctx context.Context, w http.ResponseWriter, interval time.Duration) *HeartbeatWriter {
	if translator.IsResponsesClient(ctx) {
		return newHeartbeatWriter(ctx, w, interval, nil, newResponsesKeepAlive(translator.RequestedModelFromContext(ctx)))
	}
	return newHeartbeatWriter(ctx, w, interval, nil, nil)
}

// NewHeartbeatWriterWithFrame is NewHeartbeatWriter with a caller-chosen keep-alive
// frame; a nil or empty frame falls back to DefaultHeartbeatFrame.
//
// The Gemini native lane needs "\n\n" instead: google.golang.org/genai's
// iterateResponseStream skips empty SSE frames but aborts with "invalid stream
// chunk" on an SSE comment line (CLIProxyAPI 173baf1de prior art, not decolua
// parity). The frame is fixed per writer and never changes mid-stream, so one
// writer serves one lane.
func NewHeartbeatWriterWithFrame(ctx context.Context, w http.ResponseWriter, interval time.Duration, frame []byte) *HeartbeatWriter {
	return newHeartbeatWriter(ctx, w, interval, frame, nil)
}

// newHeartbeatWriter is the shared constructor. keepalive is non-nil on the
// Responses lane only: it rebuilds the frame from the stream's own identity
// on every tick instead of holding a fixed one.
func newHeartbeatWriter(ctx context.Context, w http.ResponseWriter, interval time.Duration, frame []byte, keepalive *responsesKeepAlive) *HeartbeatWriter {
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	if len(frame) == 0 {
		frame = DefaultHeartbeatFrame
	}
	flusher, _ := w.(http.Flusher)
	hw := &HeartbeatWriter{
		w:         w,
		flusher:   flusher,
		interval:  interval,
		frame:     frame,
		keepalive: keepalive,
		lastWrite: time.Now(),
		stopCh:    make(chan struct{}),
	}
	go hw.run(ctx)
	return hw
}

func (hw *HeartbeatWriter) run(ctx context.Context) {
	ticker := time.NewTicker(hw.interval)
	defer ticker.Stop()
	for {
		if ctx != nil && ctx.Done() != nil {
			select {
			case <-hw.stopCh:
				return
			case <-ctx.Done():
				_ = hw.Close()
				return
			case <-ticker.C:
				hw.heartbeat()
			}
		} else {
			select {
			case <-hw.stopCh:
				return
			case <-ticker.C:
				hw.heartbeat()
			}
		}
	}
}

// heartbeat emits the frame when the stream has been idle for the interval.
// The caller holds no lock; the write and the flush are one critical section so
// a data frame can never interleave between them.
//
// The write goes through Write, not w, so it takes the same lock every other
// writer on this HeartbeatWriter takes. A lane that holds the raw
// http.ResponseWriter (geminiStreamWriter before this change) wrote and flushed
// beside the ticker with no shared lock, which the race detector reports as a
// data race on the response's own state.
func (hw *HeartbeatWriter) heartbeat() {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.done || time.Since(hw.lastWrite) < hw.interval {
		return
	}
	frame := hw.frame
	if hw.keepalive != nil {
		frame = hw.keepalive.frame()
	}
	if _, err := hw.w.Write(frame); err == nil && hw.flusher != nil {
		hw.flusher.Flush()
	}
}

func (hw *HeartbeatWriter) Header() http.Header {
	return hw.w.Header()
}

func (hw *HeartbeatWriter) WriteHeader(statusCode int) {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	hw.w.WriteHeader(statusCode)
}

func (hw *HeartbeatWriter) Write(b []byte) (int, error) {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.done {
		return 0, io.ErrClosedPipe
	}
	hw.lastWrite = time.Now()
	if hw.keepalive != nil {
		hw.keepalive.observe(b)
	}
	n, err := hw.w.Write(b)
	return n, err
}

func (hw *HeartbeatWriter) Flush() {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.flusher != nil && !hw.done {
		hw.flusher.Flush()
	}
}

func (hw *HeartbeatWriter) Close() error {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if !hw.done {
		hw.done = true
		close(hw.stopCh)
	}
	return nil
}
