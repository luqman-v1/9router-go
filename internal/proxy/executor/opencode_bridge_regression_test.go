package executor

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
)

func TestBridgeReplayAfterContentIsSeparateEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewOpenCodeExecuteBridgeWriter(rec)
	content := chunkLine(t, choiceWrap(map[string]any{"index": 0, "delta": map[string]any{"content": "hello"}}))
	held := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": `{}`}})))
	replacement := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "other", "arguments": `{}`}})))
	input := content + held + replacement + "data: [DONE]\n\n"
	if err := proxy.SSECopy(w, strings.NewReader(input), w.(interface{ Flush() }), nil); err != nil {
		t.Fatal(err)
	}
	events := strings.Split(rec.Body.String(), "\n\n")
	if len(events) < 2 || !strings.Contains(events[0], `"content":"hello"`) || !strings.Contains(events[1], `"name":"execute"`) {
		t.Fatalf("replayed chunk joined preceding content: %q", rec.Body.String())
	}
}

func TestBridgeRewriteAfterContentIsSeparateEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewOpenCodeExecuteBridgeWriter(rec)
	content := chunkLine(t, choiceWrap(map[string]any{"index": 0, "delta": map[string]any{"content": "hello"}}))
	held := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": fullCallToolArgs()}})))
	finish := chunkLine(t, choiceWrap(map[string]any{"index": 0, "finish_reason": "tool_calls"}))
	input := content + held + finish + "data: [DONE]\n\n"
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	events := strings.Split(rec.Body.String(), "\n\n")
	if len(events) < 4 || !strings.Contains(events[0], `"content":"hello"`) || !strings.Contains(events[1], `"name":"get_weather"`) {
		t.Fatalf("rewritten chunk joined preceding content: %q", rec.Body.String())
	}
}

func TestBridgePreservesNonPlainSSEEvents(t *testing.T) {
	tool := strings.TrimSuffix(chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": fullCallToolArgs()}}))), "\n")
	for _, event := range []string{
		"event: custom\nid: 4\n" + tool + "\n",
		tool + "data: \n\n",
		tool + "data: {\"choices\":[]}\n\n",
		tool + "event: custom\n\n",
		strings.ReplaceAll("event: custom\nid: 4\n"+tool+"\n", "\n", "\r\n"),
	} {
		rec := httptest.NewRecorder()
		w := NewOpenCodeExecuteBridgeWriter(rec)
		input := event + "data: [DONE]\n\n"
		for i := range len(input) {
			if _, err := w.Write([]byte(input[i : i+1])); err != nil {
				t.Fatal(err)
			}
		}
		if got := rec.Body.String(); got != input {
			t.Fatalf("non-plain event changed: got %q, want %q", got, input)
		}
	}
}

func TestBridgeReplaysHeldPrefixBeforeLargeEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewOpenCodeExecuteBridgeWriter(rec)
	start := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": `{`}})))
	large := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"arguments": strings.Repeat("x", 80<<10)}})))
	input := start + large + "data: [DONE]\n\n"
	for i := 0; i < len(input); i += 257 {
		if _, err := w.Write([]byte(input[i:min(i+257, len(input))])); err != nil {
			t.Fatal(err)
		}
	}
	if got := rec.Body.String(); got != input {
		t.Fatalf("large event or its held prefix changed: got %d bytes, want %d", len(got), len(input))
	}
}

func TestBridgeKeepsAssemblingAcrossKeepalive(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewOpenCodeExecuteBridgeWriter(rec)
	args := fullCallToolArgs()
	mid := len(args) / 2
	start := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": args[:mid]}})))
	end := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"arguments": args[mid:]}})))
	if _, err := w.Write([]byte(start + ": ping\n\n" + end + "data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); !strings.Contains(got, ": ping\n\n") || !strings.Contains(got, `"name":"get_weather"`) || strings.Contains(got, `"name":"execute"`) {
		t.Fatalf("keepalive interrupted tool transformation: %q", got)
	}
}

func TestBridgeStreamsLargeUnterminatedLine(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewOpenCodeExecuteBridgeWriter(rec)
	input := "data: " + strings.Repeat("x", 80<<10)
	for i := 0; i < len(input); i += 257 {
		if _, err := w.Write([]byte(input[i:min(i+257, len(input))])); err != nil {
			t.Fatal(err)
		}
	}
	if got := rec.Body.String(); got != input {
		t.Fatalf("large line buffered or changed: got %d bytes, want %d", len(got), len(input))
	}
}

var errReplayWrite = errors.New("replay write failed")

type failReplayWriter struct{ *httptest.ResponseRecorder }

func (w *failReplayWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"name":"execute"`) {
		return 0, errReplayWrite
	}
	return w.ResponseRecorder.Write(p)
}

func TestBridgeEOFPropagatesReplayFailure(t *testing.T) {
	rec := &failReplayWriter{httptest.NewRecorder()}
	w := NewOpenCodeExecuteBridgeWriter(rec)
	held := chunkLine(t, choiceWrap(callDelta(map[string]any{"index": 0, "function": map[string]any{"name": "execute", "arguments": `{}`}})))
	finish := chunkLine(t, choiceWrap(map[string]any{"index": 0, "finish_reason": "tool_calls", "delta": map[string]any{}}))
	err := proxy.SSECopy(w, strings.NewReader(held+finish), w.(interface{ Flush() }), nil)
	if !errors.Is(err, errReplayWrite) {
		t.Fatalf("got error %v, want replay failure", err)
	}
}
