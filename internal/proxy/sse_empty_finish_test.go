package proxy

import (
	"strings"
	"testing"
	"testing/iotest"
)

// TestSSECopy_EmptyFinishReasonIsNotTerminal covers decolua/9router #4640:
// CodeBuddy streams carry `finish_reason: ""` on per-choice frames, so the
// safety net stayed disarmed and a strict client received "" instead of null.
func TestSSECopy_EmptyFinishReasonIsNotTerminal(t *testing.T) {
	tests := []struct {
		name   string
		stream string
	}{
		{
			name:   "empty finish_reason then bare DONE",
			stream: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"\"}]}\n\ndata: [DONE]\n\n",
		},
		{
			name:   "empty stop_reason then bare DONE",
			stream: "data: {\"choices\":[{\"index\":0,\"delta\":{},\"stop_reason\":\"\"}]}\n\ndata: [DONE]\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &mockResponseWriter{}
			if err := SSECopy(rec, strings.NewReader(tt.stream), rec, nil, NormalizeEmptyFinishReason); err != nil {
				t.Fatalf("SSECopy failed: %v", err)
			}
			out := rec.String()
			if !strings.Contains(out, `"finish_reason":null`) && !strings.Contains(out, `"stop_reason":null`) {
				t.Errorf("empty finish_reason must be normalized to null, got %q", out)
			}
			if got := strings.Count(out, sseStopTerminal); got != 1 {
				t.Errorf("expected one injected stop terminal, got %d in %q", got, out)
			}
			if got := strings.Count(out, "data: [DONE]"); got != 1 {
				t.Errorf("expected exactly 1 [DONE], got %d in %q", got, out)
			}
			stopIdx, doneIdx := strings.Index(out, sseStopTerminal), strings.Index(out, "data: [DONE]")
			if stopIdx < 0 || doneIdx < 0 || stopIdx > doneIdx {
				t.Errorf("terminal must precede [DONE], got %q", out)
			}
		})
	}

	// The terminal-token scan works on raw bytes, so it must also see the
	// empty string when the frame is split across reads.
	rec := &mockResponseWriter{}
	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"\"}]}\n\ndata: [DONE]\n\n"
	if err := SSECopy(rec, iotest.OneByteReader(strings.NewReader(stream)), rec, nil, NormalizeEmptyFinishReason); err != nil {
		t.Fatalf("SSECopy failed: %v", err)
	}
	if out := rec.String(); !strings.Contains(out, sseStopTerminal) {
		t.Errorf("split read must still inject a terminal, got %q", out)
	}
}

// TestSSECopy_InjectedTerminalReportsToolCalls pins that a turn which streamed
// tool-call deltas but no terminal finishes with tool_calls, not stop.
func TestSSECopy_InjectedTerminalReportsToolCalls(t *testing.T) {
	const toolStream = "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\n"
	// The finish_reason frame echoes the escaped tool name: the tool-call
	// detector keys on the delta object, never on quoted content.
	const echoStream = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"tool_calls\\\":[]}\"}}]}\n\n"

	tests := []struct {
		name string
		body string
		want string
	}{
		{"tool deltas then empty finish then DONE", toolStream + "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"\"}]}\n\n", sseToolCallsTerminal},
		{"tool deltas then bare DONE", toolStream, sseToolCallsTerminal},
		{"no tool deltas then bare DONE", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n", sseStopTerminal},
		{"empty tool_calls array then bare DONE", "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[]}}]}\n\n", sseStopTerminal},
		{"escaped tool_calls in content then bare DONE", echoStream, sseStopTerminal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &mockResponseWriter{}
			if err := SSECopy(rec, strings.NewReader(tt.body+"data: [DONE]\n\n"), rec, nil); err != nil {
				t.Fatalf("SSECopy failed: %v", err)
			}
			out := rec.String()
			if got := strings.Count(out, tt.want); got != 1 {
				t.Errorf("expected one injected terminal %q, got %d in %q", tt.want, got, out)
			}
			other := sseStopTerminal
			if tt.want == sseStopTerminal {
				other = sseToolCallsTerminal
			}
			if strings.Contains(out, other) {
				t.Errorf("unexpected terminal %q in %q", other, out)
			}
		})
	}
}

// TestSSECopy_PreservesRealTerminalWithToolDeltas pins that an upstream that
// did terminate is relayed untouched, tool deltas or not.
func TestSSECopy_PreservesRealTerminalWithToolDeltas(t *testing.T) {
	const terminal = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"f\"}}]}}]}\n\n" + terminal + "data: [DONE]\n\n"
	rec := &mockResponseWriter{}
	if err := SSECopy(rec, strings.NewReader(stream), rec, nil); err != nil {
		t.Fatalf("SSECopy failed: %v", err)
	}
	out := rec.String()
	if got := strings.Count(out, terminal); got != 1 {
		t.Errorf("upstream terminal must be relayed once, got %d in %q", got, out)
	}
	if strings.Contains(out, sseToolCallsTerminal) {
		t.Errorf("a terminated stream must not gain a tool_calls terminal, got %q", out)
	}
	if got := strings.Count(out, sseStopTerminal); got != 1 {
		t.Errorf("expected the upstream's single stop terminal, got %d in %q", got, out)
	}
}

// TestNormalizeEmptyFinishReason covers the payload rewriter directly.
func TestNormalizeEmptyFinishReason(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty finish_reason", `{"choices":[{"index":0,"delta":{},"finish_reason":""}]}`, `{"choices":[{"index":0,"delta":{},"finish_reason":null}]}`},
		{"empty finish_reason with space", `{"choices":[{"index":0,"finish_reason": ""}]}`, `{"choices":[{"index":0,"finish_reason": null}]}`},
		{"every choice", `{"choices":[{"finish_reason":""},{"finish_reason":""}]}`, `{"choices":[{"finish_reason":null},{"finish_reason":null}]}`},
		{"empty stop_reason", `{"delta":{"stop_reason":""}}`, `{"delta":{"stop_reason":null}}`},
		{"real reason untouched", `{"choices":[{"finish_reason":"stop"}]}`, `{"choices":[{"finish_reason":"stop"}]}`},
		{"null untouched", `{"choices":[{"finish_reason":null}]}`, `{"choices":[{"finish_reason":null}]}`},
		{"no field untouched", `{"choices":[{"delta":{"content":"hi"}}]}`, `{"choices":[{"delta":{"content":"hi"}}]}`},
		{"escaped content untouched", `{"choices":[{"delta":{"content":"\"finish_reason\":\"\""}}]}`, `{"choices":[{"delta":{"content":"\"finish_reason\":\"\""}}]}`},
		{"DONE sentinel untouched", `[DONE]`, `[DONE]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(NormalizeEmptyFinishReason([]byte(tt.in))); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}
