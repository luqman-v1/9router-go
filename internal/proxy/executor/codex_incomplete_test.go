package executor

import (
	json "encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
)

// finishReasonOf pulls finish_reason out of the one chat chunk a terminal
// Responses event converts to, so a test asserts on the wire value the client
// reads rather than on internal state.
func finishReasonOf(t *testing.T, out []string) string {
	t.Helper()
	if len(out) != 1 {
		t.Fatalf("terminal event produced %d chunks, want 1: %q", len(out), out)
	}
	payload := strings.TrimPrefix(strings.TrimSpace(out[0]), "data: ")
	var chunk struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		t.Fatalf("unmarshal terminal chunk: %v", err)
	}
	if len(chunk.Choices) != 1 {
		t.Fatalf("terminal chunk carries %d choices, want 1", len(chunk.Choices))
	}
	return chunk.Choices[0].FinishReason
}

// response.incomplete is a terminal, not a dropped event. Before this, the
// converter only knew response.completed, so a turn the upstream cut at the
// output limit was closed by writeSSEFinish with a fabricated
// finish_reason "stop" — the client read a truncated answer as whole and
// never continued.
func TestProcessCodexEvent_IncompleteTerminalKeepsItsFinishReason(t *testing.T) {
	tests := []struct {
		name       string
		event      string
		toolCalls  int
		wantFinish string
	}{
		{
			name:       "output limit",
			event:      `{"type":"response.incomplete","response":{"id":"r1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`,
			wantFinish: "length",
		},
		{
			name:       "content filter",
			event:      `{"type":"response.incomplete","response":{"id":"r1","status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}}`,
			wantFinish: "content_filter",
		},
		{
			name:       "tool arguments cut",
			event:      `{"type":"response.incomplete","response":{"id":"r1","status":"incomplete","incomplete_details":{"reason":"tool_call_arguments_incomplete"},"output":[]}}`,
			toolCalls:  1,
			wantFinish: "tool_calls",
		},
		{
			// Legacy alias some Responses upstreams emit instead of
			// response.completed; it is terminal on the wire (sse_terminal.go).
			name:       "response.done alias",
			event:      `{"type":"response.done","response":{"id":"r1","status":"completed","output":[]}}`,
			wantFinish: "stop",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := &CodexStreamState{ToolCallCount: tt.toolCalls}
			if got := finishReasonOf(t, ProcessCodexEvent(tt.event, state, "chatcmpl-1", 1)); got != tt.wantFinish {
				t.Errorf("finish_reason = %q, want %q", got, tt.wantFinish)
			}
			if !state.Completed {
				t.Error("terminal event did not mark the stream completed")
			}
		})
	}
}

// finishReasons collects every non-empty finish_reason a streamed Chat body
// carries, in order, so a test can assert the turn's terminal without parsing
// the whole SSE framing.
func finishReasons(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(body, "\n") {
		payload := strings.TrimPrefix(strings.TrimSpace(line), "data:")
		payload = strings.TrimSpace(payload)
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		for _, c := range chunk.Choices {
			if c.FinishReason != "" {
				out = append(out, c.FinishReason)
			}
		}
	}
	return out
}

// Several turns in a row, one stream per turn, mirroring an agent session:
// a truncated turn must never be reported as "stop" (the client would settle
// on a half answer), while healthy turns still terminate as before. This is
// the regression the user hit: "kepotong terus" mid-task.
func TestHandleCodexStream_MultiTurnNeverReportsTruncationAsStop(t *testing.T) {
	const (
		textDelta  = `data: {"type":"response.output_text.delta","delta":"part"}` + "\n\n"
		toolAdded  = `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"bash"}}` + "\n\n"
		argsDelta  = `data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"command\":\"ls"}` + "\n\n"
		completed  = `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}` + "\n\n"
		limitCut   = `data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}` + "\n\n"
		filterCut  = `data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}}` + "\n\n"
		toolCut    = `data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"tool_call_arguments_incomplete"},"output":[]}}` + "\n\n"
		reasonless = `data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","output":[]}}` + "\n\n"
	)

	turns := []struct {
		name     string
		raw      string
		wantLast string
	}{
		{"turn 1 healthy text", textDelta + completed, "stop"},
		{"turn 2 healthy tool call", toolAdded + argsDelta + completed, "tool_calls"},
		{"turn 3 cut at output limit", textDelta + limitCut, "length"},
		{"turn 4 cut by content filter", textDelta + filterCut, "content_filter"},
		{"turn 5 tool call cut mid arguments", toolAdded + argsDelta + toolCut, "tool_calls"},
		{"turn 6 cut with no reason", textDelta + reasonless, "length"},
		{"turn 7 healthy again", textDelta + completed, "stop"},
	}
	for _, turn := range turns {
		rec := httptest.NewRecorder()
		req := &Request{IsStream: true, TranslateResp: false}
		if err := handleCodexStream(rec, req, strings.NewReader(turn.raw+"data: [DONE]\n\n")); err != nil {
			t.Fatalf("%s: handleCodexStream returned %v", turn.name, err)
		}
		body := rec.Body.String()
		got := finishReasons(t, body)
		if len(got) == 0 {
			t.Fatalf("%s: no finish_reason in body %q", turn.name, body)
		}
		if last := got[len(got)-1]; last != turn.wantLast {
			t.Errorf("%s: last finish_reason = %q, want %q (all: %v)", turn.name, last, turn.wantLast, got)
		}
		if turn.wantLast != "stop" && got[len(got)-1] == "stop" {
			t.Errorf("%s: truncated turn reported as stop", turn.name)
		}
		if !strings.Contains(body, "[DONE]") {
			t.Errorf("%s: stream not closed", turn.name)
		}
	}
}

// End to end through handleCodexStream: an incomplete turn must reach the
// client with its real finish_reason, and writeSSEFinish must not append a
// second, fabricated "stop" chunk after it.
func TestHandleCodexStream_IncompleteTerminalIsNotRewrittenAsStop(t *testing.T) {
	raw := "data: " + `{"type":"response.output_text.delta","delta":"half an ans` + "\n\n" +
		"data: " + `{"type":"response.incomplete","response":{"id":"r1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}` + "\n\n" +
		"data: [DONE]\n\n"

	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: false}
	if err := handleCodexStream(rec, req, strings.NewReader(raw)); err != nil {
		t.Fatalf("handleCodexStream returned %v", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"length"`) {
		t.Errorf("truncation lost, body = %q", body)
	}
	if strings.Contains(body, `"finish_reason":"stop"`) {
		t.Errorf("fabricated stop after a real terminal, body = %q", body)
	}
	if !strings.Contains(body, "[DONE]") {
		t.Errorf("stream not closed, body = %q", body)
	}
}
