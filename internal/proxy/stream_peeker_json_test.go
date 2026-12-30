package proxy

import (
	"errors"
	"net/http/httptest"
	"testing"
)

func TestStreamContentPeeker_SpacedJSONCommits(t *testing.T) {
	tests := []struct {
		name         string
		chunks       []string
		expectCommit bool
		expectErr    error
	}{
		{
			name: "OpenAI spaced tool_calls with null content commits",
			chunks: []string{
				`data: {"choices": [{"delta": {"content": null, "tool_calls": [{"index": 0, "id": "call_1", "type": "function", "function": {"name": "read", "arguments": "{}"}}]}}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			expectCommit: true,
		},
		{
			name: "OpenAI spaced tool_calls with empty string content commits",
			chunks: []string{
				`data: {"choices": [{"delta": {"content": "", "tool_calls": [{"index": 0, "id": "call_1"}]}}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			expectCommit: true,
		},
		{
			name: "OpenAI spaced text content commits",
			chunks: []string{
				`data: {"choices": [{"delta": {"content": "hello"}}]}` + "\n\n",
			},
			expectCommit: true,
		},
		{
			name: "OpenAI spaced reasoning_content commits",
			chunks: []string{
				`data: {"choices": [{"delta": {"reasoning_content": "thinking"}}]}` + "\n\n",
			},
			expectCommit: true,
		},
		{
			name: "Anthropic spaced content_block_start tool_use commits",
			chunks: []string{
				"event: message_start\ndata: {\"type\": \"message_start\", \"message\": {\"id\": \"msg_1\", \"role\": \"assistant\", \"content\": []}}\n\n",
				"event: content_block_start\ndata: {\"type\": \"content_block_start\", \"index\": 0, \"content_block\": {\"type\": \"tool_use\", \"id\": \"toolu_1\", \"name\": \"read\"}}\n\n",
			},
			expectCommit: true,
		},
		{
			name: "Anthropic spaced content_block_delta text_delta commits",
			chunks: []string{
				`data: {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "hello"}}` + "\n\n",
			},
			expectCommit: true,
		},
		{
			name: "Anthropic spaced content_block_delta input_json_delta commits",
			chunks: []string{
				`data: {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "{\"a\":1}"}}` + "\n\n",
			},
			expectCommit: true,
		},
		{
			name: "Spaced empty tool_calls and empty content fails with ErrStreamingZeroContent",
			chunks: []string{
				`data: {"choices": [{"delta": {"content": "", "tool_calls": []}}]}` + "\n\n",
				`data: {"choices": [{"delta": {}, "finish_reason": "stop"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			expectCommit: false,
			expectErr:    ErrStreamingZeroContent,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			peeker := NewStreamContentPeeker(rec)
			peeker.Header().Set("Content-Type", "text/event-stream")

			for _, chunk := range tc.chunks {
				_, _ = peeker.Write([]byte(chunk))
			}

			err := peeker.Finish()
			if !errors.Is(err, tc.expectErr) {
				t.Fatalf("Finish() error = %v, want %v", err, tc.expectErr)
			}
			if tc.expectCommit && rec.Body.Len() == 0 {
				t.Fatalf("expected stream to commit, but recorder body is empty")
			}
			if !tc.expectCommit && rec.Body.Len() > 0 {
				t.Fatalf("expected zero-content stream not to commit, got: %s", rec.Body.String())
			}
		})
	}
}
