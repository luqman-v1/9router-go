package proxy

import (
	"io"
	"strings"
	"testing"
)

func TestSSECopy_InjectsToolCallsTerminal(t *testing.T) {
	t.Run("injects tool_calls before DONE when tool_calls delta streamed without finish_reason", func(t *testing.T) {
		input := "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"a.go\\\"}\"}}]},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n"
		rec := &mockResponseWriter{}
		if err := SSECopy(rec, strings.NewReader(input), rec, nil); err != nil {
			t.Fatalf("SSECopy: %v", err)
		}
		out := rec.String()
		if !strings.Contains(out, `"finish_reason":"tool_calls"`) {
			t.Fatalf("expected injected tool_calls terminal, got %q", out)
		}
		if strings.Contains(out, `"finish_reason":"stop"`) {
			t.Fatalf("must not inject stop when tool calls streamed, got %q", out)
		}
		if got := strings.Count(out, "data: [DONE]"); got != 1 {
			t.Fatalf("expected 1 [DONE] sentinel, got %d in %q", got, out)
		}
	})

	t.Run("empty tool_calls array still injects stop", func(t *testing.T) {
		input := "data: {\"id\":\"c2\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\",\"tool_calls\":[]},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n"
		rec := &mockResponseWriter{}
		if err := SSECopy(rec, strings.NewReader(input), rec, nil); err != nil {
			t.Fatalf("SSECopy: %v", err)
		}
		out := rec.String()
		if !strings.Contains(out, `"finish_reason":"stop"`) {
			t.Fatalf("expected injected stop terminal on empty tool_calls array, got %q", out)
		}
	})

	t.Run("detects tool_calls split across read boundary", func(t *testing.T) {
		chunk1 := "data: {\"id\":\"c3\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":"
		chunk2 := "[{\"index\":0,\"id\":\"call_2\",\"type\":\"function\",\"function\":{\"name\":\"ls\"}}]},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n"
		r := &chunkedReader{chunks: [][]byte{[]byte(chunk1), []byte(chunk2)}}
		rec := &mockResponseWriter{}
		if err := SSECopy(rec, r, rec, nil); err != nil {
			t.Fatalf("SSECopy: %v", err)
		}
		if !strings.Contains(rec.String(), `"finish_reason":"tool_calls"`) {
			t.Fatalf("expected injected tool_calls terminal across split boundary, got %q", rec.String())
		}
	})

	t.Run("preserves real upstream finish_reason byte-identical", func(t *testing.T) {
		input := "data: {\"id\":\"c4\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
		rec := &mockResponseWriter{}
		if err := SSECopy(rec, strings.NewReader(input), rec, nil); err != nil {
			t.Fatalf("SSECopy: %v", err)
		}
		if rec.String() != input {
			t.Fatalf("got %q, want byte-identical %q", rec.String(), input)
		}
	})
}

type chunkedReader struct {
	chunks [][]byte
	idx    int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.idx])
	r.chunks[r.idx] = r.chunks[r.idx][n:]
	if len(r.chunks[r.idx]) == 0 {
		r.idx++
	}
	return n, nil
}
