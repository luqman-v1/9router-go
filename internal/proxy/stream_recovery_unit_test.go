package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// The unit tests pin the pure primitives; the executor tests
// (internal/proxy/executor/stream_recovery_test.go) drive the wire contract.

func TestHoldbackBufferCommitsOnClock(t *testing.T) {
	now := time.Unix(0, 0)
	h := NewHoldbackBuffer(func() time.Time { return now })
	if got := h.Push([]byte("data: partial\n\n")); got != nil {
		t.Fatalf("opening chunk released before the window elapsed: %q", got)
	}
	now = now.Add(StreamRecoveryHoldback - time.Millisecond)
	if got := h.Push([]byte("data: more\n\n")); got != nil {
		t.Fatalf("chunk released one millisecond early: %q", got)
	}
	now = now.Add(time.Millisecond)
	if got := h.Push([]byte("data: last\n\n")); got == nil {
		t.Fatalf("holdback window elapsed without committing")
	} else if !bytes.Equal(got, []byte("data: partial\n\ndata: more\n\ndata: last\n\n")) {
		t.Fatalf("commit returned %q", got)
	}
	if got := h.Push([]byte("data: tail\n\n")); string(got) != "data: tail\n\n" {
		t.Fatalf("post-commit passthrough broken: %q", got)
	}
}

func TestHoldbackBufferCommitsOnByteCap(t *testing.T) {
	h := NewHoldbackBuffer(nil)
	big := bytes.Repeat([]byte("x"), StreamRecoveryBufferMaxBytes)
	if got := h.Push(big); got == nil {
		t.Fatalf("byte cap reached without committing")
	}
	if !h.Committed() {
		t.Fatalf("buffer not committed after the cap")
	}
}

func TestHoldbackBufferDiscardDropsWithoutCommit(t *testing.T) {
	h := NewHoldbackBuffer(nil)
	_ = h.Push([]byte("data: held\n\n"))
	h.Discard()
	if peeked := h.PeekBuffered(); len(peeked) != 0 {
		t.Fatalf("discard left %d bytes held", len(peeked))
	}
	if h.Committed() {
		t.Fatalf("discard must not commit")
	}
}

func TestHasTerminalSSEMarker(t *testing.T) {
	cases := map[string]bool{
		"data: [DONE]\n\n":                                                 true,
		"event: message_stop\ndata: {}\n\n":                                true,
		`data: {"type":"response.completed","response":{}}` + "\n\n":       true,
		`data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n":          true,
		`data: {"choices":[{"delta":{"content":"[DONE] text"}}]}` + "\n\n": true,
		`data: {"choices":[{"delta":{"content":"hi"}}]}` + "\n\n":          false,
	}
	for body, want := range cases {
		if got := hasTerminalSSEMarker([]byte(body)); got != want {
			t.Errorf("hasTerminalSSEMarker(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestIsRetryableStreamError(t *testing.T) {
	if isRetryableStreamError(context.Canceled) {
		t.Errorf("a client cancellation must never be retried")
	}
	if !isRetryableStreamError(io.ErrUnexpectedEOF) {
		t.Errorf("an unexpected EOF is a transport failure")
	}
	if isRetryableStreamError(nil) {
		t.Errorf("a nil error is not retryable")
	}
}

func TestRecoverableStreamRetriesOnTruncationAndSurvivesClose(t *testing.T) {
	attempt := 0
	src := &replayReader{chunks: [][]byte{[]byte("data: {\"partial\":true}\n\n")}}
	reopen := func() (io.ReadCloser, error) {
		attempt++
		if attempt == 1 {
			// The retry truncates too but carries a terminal marker, so it
			// releases instead of spending another attempt.
			return io.NopCloser(strings.NewReader("data: {}\n\ndata: [DONE]\n\n")), nil
		}
		return nil, nil
	}
	s := NewRecoverableStream(t.Context(), src, reopen)
	defer func() { _ = s.Close() }()
	out, err := io.ReadAll(s)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Contains(out, []byte("[DONE]")) || bytes.Contains(out, []byte("partial")) {
		t.Fatalf("recovered stream = %q", out)
	}
	if attempt != 1 {
		t.Fatalf("attempts = %d, want 1", attempt)
	}
}

// TestRecoverableStreamGivesUpAfterBudget: a truncation on every attempt
// releases the last held window and reports EOF — the copy loop's truncation
// handling sees exactly the feature-off input.
func TestRecoverableStreamGivesUpAfterBudget(t *testing.T) {
	attempts := 0
	src := &replayReader{chunks: [][]byte{[]byte("data: {\"first\":true}\n\n")}}
	s := NewRecoverableStream(t.Context(), src, func() (io.ReadCloser, error) {
		attempts++
		return io.NopCloser(strings.NewReader("data: {\"retry\":true}\n\n")), nil
	})
	defer func() { _ = s.Close() }()
	out, _ := io.ReadAll(s)
	// io.ReadAll swallows io.EOF, so read once past the end for the verdict.
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	if attempts != StreamRecoveryMaxEarlyRetries {
		t.Fatalf("attempts = %d, want %d", attempts, StreamRecoveryMaxEarlyRetries)
	}
	if !bytes.Contains(out, []byte("retry")) || bytes.Contains(out, []byte("first")) {
		t.Fatalf("final held window = %q, want the last attempt's bytes", out)
	}
}

// replayReader serves each chunk once, then EOF — a reader that returns
// data+EOF on separate calls the way a socket does.
type replayReader struct {
	chunks [][]byte
	i      int
}

func (r *replayReader) Read(p []byte) (int, error) {
	if r.i >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.i])
	r.i++
	return n, nil
}

func (r *replayReader) Close() error { return nil }

func TestTrimContinuationOverlap(t *testing.T) {
	suffix, overlap := trimContinuationOverlap("The quick brown fox", "quick brown fox jumps")
	if suffix != " jumps" || overlap != 15 {
		t.Fatalf("trim = (%q, %d), want (\" jumps\", 15)", suffix, overlap)
	}
	suffix, overlap = trimContinuationOverlap("hello world", "totally different")
	if suffix != "totally different" || overlap != 0 {
		t.Fatalf("trim = (%q, %d), want the continuation unchanged", suffix, overlap)
	}
}

func TestNextEventBoundary(t *testing.T) {
	if end, ok := nextEventBoundary([]byte("data: {}\n\ndata: [DONE]\n\n")); !ok || end != 10 {
		t.Fatalf("LF boundary = (%d, %v)", end, ok)
	}
	if end, ok := nextEventBoundary([]byte("data: {}\r\n\r\ntail")); !ok || end != 12 {
		t.Fatalf("CRLF boundary = (%d, %v)", end, ok)
	}
	if _, ok := nextEventBoundary([]byte("data: {unterminated")); ok {
		t.Fatalf("an unterminated event reported a boundary")
	}
}

func TestLengthContinuationEligible(t *testing.T) {
	base := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	if limit, ok := LengthContinuationEligible([]byte(base)); !ok || limit != -1 {
		t.Fatalf("plain request = (%d, %v), want (-1, true)", limit, ok)
	}
	if limit, ok := LengthContinuationEligible([]byte(`{"messages":[{"role":"u","content":"x"}],"max_tokens":100}`)); !ok || limit != 100 {
		t.Fatalf("client limit = (%d, %v), want (100, true)", limit, ok)
	}
	// A non-positive limit is "no limit the client set itself" (OmniRoute's
	// positive-number filter), not ineligibility.
	if limit, ok := LengthContinuationEligible([]byte(`{"messages":[{"role":"u"}],"max_tokens":0}`)); !ok || limit != -1 {
		t.Fatalf("zero limit = (%d, %v), want (-1, true)", limit, ok)
	}
	for _, body := range []string{
		`{"messages":[]}`,
		`{"messages":[{"role":"u"}],"n":2}`,
		`{"messages":[{"role":"u"}],"audio":{"voice":"x"}}`,
		`{"messages":[{"role":"u"}],"previous_response_id":"r1"}`,
		`not json`,
	} {
		if _, ok := LengthContinuationEligible([]byte(body)); ok {
			t.Errorf("request %q must be ineligible", body)
		}
	}
}
