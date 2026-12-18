package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"9router/proxy/internal/log"
)

// Transparent stream-recovery primitives (issue #2713, OmniRoute
// open-sse/services/streamRecovery.ts): an opt-in holdback window in front of
// the SSE copy loop so an upstream truncation that happens before any byte
// reaches the client is retried invisibly.
//
// Bounds mirror STREAM_RECOVERY: 750ms holdback, 64KB held-byte cap, 4
// transparent re-opens while the holdback is uncommitted. Once committed
// (window elapsed or byte cap reached) bytes flow straight through and any
// later failure propagates exactly as before — a request the caller already
// started consuming is never replayed.

const (
	// StreamRecoveryHoldback is how long the opening window is held.
	StreamRecoveryHoldback = 750 * time.Millisecond
	// StreamRecoveryBufferMaxBytes commits the holdback regardless of the timer.
	StreamRecoveryBufferMaxBytes = 64 * 1024
	// StreamRecoveryMaxEarlyRetries bounds the invisible re-opens.
	StreamRecoveryMaxEarlyRetries = 4
)

// HoldbackBuffer briefly holds the opening chunks of an SSE stream so an
// early cutoff can be retried invisibly. Once committed (holdback window
// elapsed OR byte cap reached), bytes flow downstream and a transparent retry
// is no longer possible.
type HoldbackBuffer struct {
	holdback  time.Duration
	maxBytes  int
	now       func() time.Time
	chunks    [][]byte
	bytes     int
	startedAt time.Time
	committed bool
}

// NewHoldbackBuffer builds the buffer; now is injectable for tests.
func NewHoldbackBuffer(now func() time.Time) *HoldbackBuffer {
	if now == nil {
		now = time.Now
	}
	return &HoldbackBuffer{holdback: StreamRecoveryHoldback, maxBytes: StreamRecoveryBufferMaxBytes, now: now}
}

// Push buffers chunk until the window elapses or the cap is reached. It
// returns the bytes to emit now: nil while still holding, everything held at
// the moment of commit, and chunk itself after commit.
func (h *HoldbackBuffer) Push(chunk []byte) []byte {
	if h.committed {
		return chunk
	}
	if h.startedAt.IsZero() {
		h.startedAt = h.now()
	}
	copied := make([]byte, len(chunk))
	copy(copied, chunk)
	h.chunks = append(h.chunks, copied)
	h.bytes += len(copied)
	if h.bytes >= h.maxBytes || h.now().Sub(h.startedAt) >= h.holdback {
		return h.Flush()
	}
	return nil
}

// Flush commits and returns everything held.
func (h *HoldbackBuffer) Flush() []byte {
	if h.committed {
		return nil
	}
	h.committed = true
	out := make([]byte, 0, h.bytes)
	for _, c := range h.chunks {
		out = append(out, c...)
	}
	h.chunks = nil
	h.bytes = 0
	return out
}

// Discard drops the held chunks without committing — used before a retry.
func (h *HoldbackBuffer) Discard() {
	h.chunks = nil
	h.bytes = 0
	h.startedAt = time.Time{}
}

// PeekBuffered returns the concatenated uncommitted chunks.
func (h *HoldbackBuffer) PeekBuffered() []byte {
	out := make([]byte, 0, h.bytes)
	for _, c := range h.chunks {
		out = append(out, c...)
	}
	return out
}

// Committed reports whether the opening window has been released.
func (h *HoldbackBuffer) Committed() bool { return h.committed }

// ReopenStream opens a fresh upstream body for the same request; a nil body
// with an error means the re-open failed and the recovery must give up.
type ReopenStream func() (io.ReadCloser, error)

// RecoverableStream wraps an upstream SSE body so a truncation that happens
// before any byte reaches the client is retried transparently: a retryable
// read error or a graceful end without a terminal marker inside the uncommitted
// window discards the held bytes and swaps in a fresh upstream, up to
// StreamRecoveryMaxEarlyRetries times. Everything else — a committed stream's
// failure, an exhausted budget, a client hangup — propagates unchanged, so the
// failure mode with the feature off is byte for byte today's.
type RecoverableStream struct {
	ctx      context.Context
	current  io.ReadCloser
	reopen   ReopenStream
	holdback *HoldbackBuffer
	out      []byte
	scratch  []byte
	eof      bool
	finalErr error
	retries  int
}

// NewRecoverableStream wraps upstream; reopen must speak the same request.
func NewRecoverableStream(ctx context.Context, upstream io.ReadCloser, reopen ReopenStream) *RecoverableStream {
	return &RecoverableStream{
		ctx:      ctx,
		current:  upstream,
		reopen:   reopen,
		holdback: NewHoldbackBuffer(nil),
		scratch:  make([]byte, 4096),
	}
}

// Read relays the recovered stream; a retry happens inside, invisibly.
func (s *RecoverableStream) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.eof {
			return 0, s.finalErr
		}
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// fill reads one chunk from the current upstream and decides: hold, commit,
// or retry. It returns an error only when nothing was buffered.
func (s *RecoverableStream) fill() error {
	n, err := s.current.Read(s.scratch)
	if n > 0 {
		s.out = append(s.out, s.holdback.Push(s.scratch[:n])...)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) && s.holdback.Committed() {
		s.eof = true
		s.finalErr = io.EOF
		return nil
	}
	if !s.holdback.Committed() {
		// A graceful end inside the window is a truncation unless the held
		// window already carries a terminal marker (a short clean stream).
		truncated := errors.Is(err, io.EOF) || isRetryableStreamError(err)
		if truncated && !hasTerminalSSEMarker(s.holdback.PeekBuffered()) && s.tryReopen() {
			return nil
		}
		// Give up: release the held bytes, then surface the original end so
		// the copy loop's truncation handling sees exactly today's input.
		s.out = append(s.out, s.holdback.Flush()...)
		s.eof = true
		s.finalErr = err
		return nil
	}
	s.eof = true
	s.finalErr = err
	return nil
}

// tryReopen swaps in a fresh upstream, discarding the held window. A client
// hangup must not spend an upstream request.
func (s *RecoverableStream) tryReopen() bool {
	if s.retries >= StreamRecoveryMaxEarlyRetries || s.ctx.Err() != nil {
		return false
	}
	next, err := s.reopen()
	if err != nil || next == nil {
		log.Info("stream", "stream recovery: reopen failed", "attempt", s.retries+1)
		return false
	}
	s.retries++
	log.Info("stream", "stream recovery: retrying truncated stream", "attempt", s.retries)
	_ = s.current.Close()
	s.current = next
	s.holdback.Discard()
	return true
}

// Close releases the current upstream body.
func (s *RecoverableStream) Close() error {
	if s.current == nil {
		return nil
	}
	return s.current.Close()
}

// hasTerminalSSEMarker reports whether the buffered opening window carries a
// terminal marker for any of the formats this gateway relays: the OpenAI
// [DONE] sentinel, the Anthropic message_stop event, a Responses lifecycle
// terminal, or a Gemini finishReason. Presence means the stream ended
// cleanly; only ever applied to the small held window, so the scan is cheap.
func hasTerminalSSEMarker(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, marker := range [][]byte{
		[]byte("[DONE]"),
		[]byte("message_stop"),
		[]byte("response.completed"),
		[]byte("response.failed"),
		[]byte("response.incomplete"),
		[]byte(`"finishReason":"`),
		[]byte(`"finishReason": "`),
	} {
		if bytes.Contains(b, marker) {
			return true
		}
	}
	return false
}

// isRetryableStreamError reports whether a stream-read error can be retried
// transparently. Conservative by design: a client cancellation must never be
// retried, and only obvious transport-level failures qualify. HTTP-status
// errors are handled by the executor retry/failover loop, not here.
func isRetryableStreamError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, http.ErrAbortHandler) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrStreamStall) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ETIMEDOUT, syscall.EPIPE,
			syscall.ENETUNREACH, syscall.EHOSTUNREACH:
			return true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unexpected eof") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "terminated") ||
		strings.Contains(msg, "socket hang up") ||
		strings.Contains(msg, "no such host")
}
