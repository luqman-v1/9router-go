package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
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
	lastWrite time.Time
	mu        sync.Mutex
	stopCh    chan struct{}
	done      bool

	// responsesKeepalive is non-nil on the /v1/responses lane only, where the
	// keep-alive has to be a complete `response.in_progress` event instead of a
	// comment line. The tracker and the rendered frame are guarded by mu, the
	// same lock every write and tick takes.
	responsesKeepalive *responsesKeepalive
}

// DefaultHeartbeatFrame is the SSE comment heartbeat every OpenAI/Claude lane sends.
var DefaultHeartbeatFrame = []byte(": keep-alive\n\n")

// NewHeartbeatWriter starts a background ticker that emits ": keep-alive\n\n"
// every interval if no writes occurred since the last interval.
// Call Close() when the stream completes to terminate the ticker.
func NewHeartbeatWriter(ctx context.Context, w http.ResponseWriter, interval time.Duration) *HeartbeatWriter {
	return NewHeartbeatWriterWithFrame(ctx, w, interval, nil)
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
	return newHeartbeatWriter(ctx, w, interval, frame, false)
}

func newHeartbeatWriter(ctx context.Context, w http.ResponseWriter, interval time.Duration, frame []byte, responses bool) *HeartbeatWriter {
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
		lastWrite: time.Now(),
		stopCh:    make(chan struct{}),
	}
	// Installed before the ticker starts: the goroutine below reads the field
	// without the lock on every tick.
	if responses {
		hw.responsesKeepalive = &responsesKeepalive{}
	}
	go func() {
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
	}()
	return hw
}

// NewHeartbeatWriterResponses is NewHeartbeatWriter for a /v1/responses client,
// whose keep-alive must be a spec-valid `response.in_progress` event rather than
// an SSE comment once a real response identity exists. Before then the frame is
// the comment heartbeat: a synthetic id would break the official OpenAI Node
// SDK's identity guard (openai-node ResponseStream throws "Lifecycle response
// identity changed" when response.id differs across lifecycle events). A
// keep-alive that lands before the real `response.created` keeps the socket warm
// without inventing a second response (OmniRoute 332e93b95
// responsesKeepaliveFrame.ts, prior art — not decolua parity).
func NewHeartbeatWriterResponses(ctx context.Context, w http.ResponseWriter, interval time.Duration) *HeartbeatWriter {
	return newHeartbeatWriter(ctx, w, interval, nil, true)
}

// NewHeartbeatWriterResponsesFor installs the Responses keep-alive on a writer
// that already exists, for the /v1/responses lanes that wrap the client writer
// before the 200 is committed and so cannot build their own HeartbeatWriter.
// The writer must not have started streaming yet; the lock is what orders the
// install against the first tick.
func NewHeartbeatWriterResponsesFor(hw *HeartbeatWriter) *HeartbeatWriter {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.responsesKeepalive == nil {
		hw.responsesKeepalive = &responsesKeepalive{}
	}
	return hw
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
	if hw.responsesKeepalive != nil {
		frame = hw.responsesKeepalive.frame()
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
	// Observed before the bytes go out, under the same lock the next keep-alive
	// takes, so a tick can never read an identity off a half-written frame.
	if hw.responsesKeepalive != nil {
		hw.responsesKeepalive.observe(b)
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

// responsesKeepalive renders the /v1/responses keep-alive frame and remembers
// the identity of the real response as it passes through. Every method runs
// with the owning HeartbeatWriter's lock held.
type responsesKeepalive struct {
	pending bytes.Buffer
	haveID  bool
	id      string
	created int64
	model   string
	maxSeq  int64
}

// maxKeepalivePendingLine caps the unterminated tail held between writes. A real
// `data:` line is a few hundred bytes, so a longer tail is mid-payload content
// streaming through and is dropped rather than buffered without bound.
const maxKeepalivePendingLine = 64 * 1024

// observe scans written bytes for the identity of the real response. Only a
// whole `data:` line naming response.created or response.in_progress counts: a
// frame split across writes is completed by the next call, and the `\n\n` that
// terminates an event resets the tail so a keep-alive can never be spliced into
// one.
func (k *responsesKeepalive) observe(b []byte) {
	k.pending.Write(b)
	for {
		nl := bytes.IndexByte(k.pending.Bytes(), '\n')
		if nl < 0 {
			break
		}
		line := k.pending.Next(nl + 1)
		k.readIdentity(line)
	}
	if k.pending.Len() > maxKeepalivePendingLine {
		k.pending.Reset()
	}
}

// readIdentity takes id/created_at/model and the highest sequence_number off one
// complete SSE line.
func (k *responsesKeepalive) readIdentity(line []byte) {
	line = bytes.TrimRight(line, "\r\n")
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	var event struct {
		Type           string `json:"type"`
		SequenceNumber *int64 `json:"sequence_number"`
		Response       *struct {
			ID        *string `json:"id"`
			CreatedAt *int64  `json:"created_at"`
			Model     *string `json:"model"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line[5:], &event); err != nil {
		return
	}
	if event.SequenceNumber != nil && *event.SequenceNumber > k.maxSeq {
		k.maxSeq = *event.SequenceNumber
	}
	if event.Type != "response.created" && event.Type != "response.in_progress" {
		return
	}
	if event.Response == nil {
		return
	}
	r := event.Response
	if r.ID == nil || *r.ID == "" || r.CreatedAt == nil || r.Model == nil || *r.Model == "" {
		return
	}
	k.id, k.created, k.model, k.haveID = *r.ID, *r.CreatedAt, *r.Model, true
}

// frame renders the keep-alive event. The caller holds the lock.
func (k *responsesKeepalive) frame() []byte {
	if !k.haveID {
		// No real identity yet: a synthetic id would break openai-node's
		// identity guard, so keep the socket warm with the comment frame.
		return DefaultHeartbeatFrame
	}
	payload, err := json.Marshal(map[string]any{
		"type":            "response.in_progress",
		"sequence_number": k.maxSeq + 1,
		"response": map[string]any{
			"id":                  k.id,
			"object":              "response",
			"created_at":          k.created,
			"status":              "in_progress",
			"model":               k.model,
			"output":              []any{},
			"error":               nil,
			"incomplete_details":  nil,
			"background":          false,
			"parallel_tool_calls": true,
			"tool_choice":         "auto",
			"tools":               []any{},
		},
	})
	if err != nil {
		// json.Marshal of a map of JSON-native values cannot fail; a frame is
		// still owed to the client if it somehow does.
		return DefaultHeartbeatFrame
	}
	return append(append([]byte("event: response.in_progress\ndata: "), payload...), '\n', '\n')
}
