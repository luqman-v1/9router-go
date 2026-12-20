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

// abortAfterEventReader yields one SSE event and then fails the connection the
// way a dying socket or a reset does — a non-EOF read error mid-stream.
type abortAfterEventReader struct {
	data string
	done bool
}

func (r *abortAfterEventReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, errors.New("read upstream: connection reset by peer")
}

// The passthrough relay must close a stream the upstream ended without its
// terminal frames: a strict OpenAI client fails with "stream closed before a
// finish_reason was received" and presents truncated text as a complete answer
// otherwise (issue #2914, mirroring sseCopier.finish/abort).
func TestHandleStreamResponse_PassthroughAppendsTruncatedTerminalOnCleanEOF(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	stream := `data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n"

	rec := httptest.NewRecorder()
	if err := h.handleStreamResponse(context.Background(), rec, strings.NewReader(stream), false, time.Now(), &streamMetrics{}); err != nil {
		t.Fatalf("a clean upstream EOF must be served, got: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"network_error"`) {
		t.Fatalf("truncated stream must close with the network_error terminal, got body:\n%s", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("truncated stream must end with data: [DONE], got body:\n%s", body)
	}
}

func TestHandleStreamResponse_PassthroughWritesErrorFrameOnReadError(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	err := h.handleStreamResponse(context.Background(), rec, &abortAfterEventReader{
		data: `data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n",
	}, false, time.Now(), &streamMetrics{})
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

// The Claude-native passthrough lane (Claude client on a Claude upstream)
// speaks Anthropic SSE: its synthesized close is the error event plus
// message_stop, never the OpenAI frames.
func TestHandleStreamResponse_PassthroughClaudeNativeSynthesizesAnthropicTerminal(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	stream := `data: {"type":"message_start","message":{"role":"assistant"}}` + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}` + "\n\n"

	rec := httptest.NewRecorder()
	if err := h.handleStreamResponse(context.Background(), rec, strings.NewReader(stream), false, time.Now(), &streamMetrics{}); err != nil {
		t.Fatalf("a clean upstream EOF must be served, got: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n") {
		t.Fatalf("Claude-native passthrough must close with message_stop, got body:\n%s", body)
	}
	if !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("Claude-native passthrough must carry the error event before message_stop, got body:\n%s", body)
	}
	if strings.Contains(body, "network_error") {
		t.Fatalf("Claude-native passthrough must not close with OpenAI frames, got body:\n%s", body)
	}
}

// Controls: a stream that carried its own closing frames is relayed byte for
// byte, with no synthesized second [DONE] and no fabricated terminal.
func TestHandleStreamResponse_PassthroughHealthyStreamUnchanged(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	stream := `data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n" + "data: [DONE]\n\n"
	rec := httptest.NewRecorder()
	if err := h.handleStreamResponse(context.Background(), rec, strings.NewReader(stream), false, time.Now(), &streamMetrics{}); err != nil {
		t.Fatalf("healthy stream must be served, got: %v", err)
	}
	body := rec.Body.String()
	if strings.Count(body, "[DONE]") != 1 {
		t.Fatalf("a stream that carried [DONE] must not gain a second one, got body:\n%s", body)
	}
	if strings.Contains(body, "network_error") {
		t.Fatalf("a completed turn must not gain a network_error terminal, got body:\n%s", body)
	}
}
