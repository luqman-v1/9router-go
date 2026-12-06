package proxy

import (
	"strings"
	"testing"
)

// A Codex/Responses turn that fails inside its HTTP 200 stream reports the
// reason nested at `response.error` under a `response.failed` event. The
// peek's inband detector only looked at a TOP-LEVEL `error`, so it read the
// failure envelope as "an answer", committed the 200, and the combo loop could
// no longer rotate to the next candidate — the turn was billed against a model
// that never served it.
func TestDetectInbandSSEError_ResponsesNestedError(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    bool
		wantMsg string
	}{
		{
			name:    "response.failed with nested error",
			payload: `{"type":"response.failed","response":{"error":{"type":"server_is_overloaded","message":"service temporarily overloaded"}}}`,
			want:    true,
			wantMsg: "service temporarily overloaded",
		},
		{
			name:    "response.failed model_at_capacity",
			payload: `{"type":"response.failed","response":{"error":{"type":"model_at_capacity","message":"capacity"}}}`,
			want:    true,
			wantMsg: "capacity",
		},
		{
			name:    "response.completed carries no error",
			payload: `{"type":"response.completed","response":{"id":"resp_1"}}`,
			want:    false,
		},
		{
			name:    "null response is not a failure",
			payload: `{"type":"response.created","response":null}`,
			want:    false,
		},
		{
			name:    "top-level error still detected",
			payload: `{"error":{"type":"overloaded_error","message":"busy"}}`,
			want:    true,
			wantMsg: "busy",
		},
		{
			name:    "ordinary content is not a failure",
			payload: `{"type":"response.output_text.delta","delta":"hello"}`,
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := []byte("data: " + tt.payload)
			_, msg, found := DetectInbandSSEError(line)
			if found != tt.want {
				t.Fatalf("found=%v want %v (msg %q) — a failed Responses envelope must not read as an answer", found, tt.want, msg)
			}
			if tt.wantMsg != "" && !strings.Contains(msg, tt.wantMsg) {
				t.Fatalf("message %q does not carry the provider reason %q", msg, tt.wantMsg)
			}
		})
	}
}
