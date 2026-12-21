package chat

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// claudeAbortAfterEventReader yields one Claude Messages SSE event and then
// fails the connection the way a stall watchdog, a reset or a deadline does —
// a non-EOF read error mid-stream.
type claudeAbortAfterEventReader struct {
	data string
	done bool
}

func (r *claudeAbortAfterEventReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, errors.New("read upstream: connection reset by peer")
}

// A mid-stream read failure on the OpenAI-client-on-Claude-upstream lane must
// end in-band: the 200 is already on the wire, so an OpenAI client left with a
// bare truncated chunk stream reads cut-off text as a complete answer (issue
// #2920, mirroring sseCopier.abort).
func TestHandleClaudeUpstreamStream_AbortWritesErrorFrameAndDone(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	err := h.handleClaudeUpstreamStream(context.Background(), rec, &claudeAbortAfterEventReader{
		data: `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}` + "\n\n",
	}, time.Now(), &streamMetrics{})
	if err == nil {
		t.Fatal("a mid-stream read failure must still be reported to the caller")
	}
	body := rec.Body.String()
	if !bytes.Contains([]byte(body), []byte(`"error"`)) {
		t.Fatalf("aborted stream must carry an in-band error frame, got body:\n%s", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("aborted stream must end with data: [DONE], got body:\n%s", body)
	}
}

// Control: a stream that carried [DONE] never gains an error frame.
func TestHandleClaudeUpstreamStream_CompletedStreamUnchanged(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	stream := `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n" +
		`data: {"type":"message_stop"}` + "\n\n" +
		"data: [DONE]\n\n"

	rec := httptest.NewRecorder()
	if err := h.handleClaudeUpstreamStream(context.Background(), rec, strings.NewReader(stream), time.Now(), &streamMetrics{}); err != nil {
		t.Fatalf("healthy stream must be served, got: %v", err)
	}
	body := rec.Body.String()
	if bytes.Contains([]byte(body), []byte(`"error"`)) {
		t.Fatalf("a completed turn must not gain an error frame, got body:\n%s", body)
	}
	if strings.Count(body, "[DONE]") != 1 {
		t.Fatalf("a completed turn must carry exactly one [DONE], got body:\n%s", body)
	}
}
