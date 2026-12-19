package proxy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Claude Code drops a stream whose first event is not message_start ("Message
// not found") and replays it non-streaming, so the preamble must survive the
// peek and reach the client ahead of the first content frame.
func TestStreamContentPeeker_RelaysClaudePreambleOnCommit(t *testing.T) {
	rec := httptest.NewRecorder()
	peeker := NewStreamContentPeeker(rec)
	start := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n"
	ping := "event: ping\ndata: {\"type\":\"ping\"}\n\n"
	block := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"
	for _, c := range []string{start, ping, block} {
		_, _ = peeker.Write([]byte(c))
	}
	if err := peeker.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if got, want := rec.Body.String(), start+ping+block; got != want {
		t.Fatalf("client body:\n%q\nwant:\n%q", got, want)
	}
}

func TestStreamContentPeeker_EmitsContentAndCommits(t *testing.T) {
	rec := httptest.NewRecorder()
	peeker := NewStreamContentPeeker(rec)
	peeker.Header().Set("Content-Type", "text/event-stream")

	// First chunk: empty role block
	_, _ = peeker.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"))
	if rec.Code != http.StatusOK && rec.Body.Len() > 0 {
		t.Fatalf("peeker should not have committed yet")
	}

	// Second chunk: real content
	_, _ = peeker.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"))
	if rec.Body.Len() == 0 {
		t.Fatalf("peeker should have committed once content arrived")
	}

	err := peeker.Finish()
	if err != nil {
		t.Fatalf("unexpected error on finish: %v", err)
	}
}

func TestStreamContentPeeker_ZeroContentReturnsError(t *testing.T) {
	rec := httptest.NewRecorder()
	peeker := NewStreamContentPeeker(rec)

	// Stream that ends with role + finish_reason only (no content)
	_, _ = peeker.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"))
	_, _ = peeker.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
	_, _ = peeker.Write([]byte("data: [DONE]\n\n"))

	err := peeker.Finish()
	if !errors.Is(err, ErrStreamingZeroContent) {
		t.Fatalf("expected ErrStreamingZeroContent, got %v", err)
	}
	if rec.Body.Len() > 0 {
		t.Fatalf("zero-content stream should not have committed any body to underlying recorder")
	}
}

func TestStreamContentPeeker_InbandErrorCommitsAndFinishReturnsInbandError(t *testing.T) {
	tests := []struct {
		name  string
		chunk string
	}{
		{
			name:  "OpenAI in-band error object commits",
			chunk: `data: {"id":"gen-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"error":{"code":502,"message":"sick downstream unavailable"}}` + "\n\n",
		},
		{
			name:  "Anthropic event error commits",
			chunk: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n",
		},
		{
			name:  "OpenAI data error key commits",
			chunk: `data: {"error":{"message":"invalid api key"}}` + "\n\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			peeker := NewStreamContentPeeker(rec)
			peeker.Header().Set("Content-Type", "text/event-stream")

			_, _ = peeker.Write([]byte(tc.chunk))
			if rec.Body.Len() == 0 {
				t.Fatalf("peeker should have committed the in-band error frame to the underlying writer")
			}

			err := peeker.Finish()
			if !errors.Is(err, ErrStreamingInbandError) {
				t.Fatalf("expected Finish() to return ErrStreamingInbandError, got %v", err)
			}
			if errors.Is(err, ErrStreamingZeroContent) {
				t.Fatalf("Finish() must not return ErrStreamingZeroContent for an in-band error")
			}
		})
	}
}

func TestStreamContentPeeker_ErrorNullDoesNotTriggerInbandError(t *testing.T) {
	rec := httptest.NewRecorder()
	peeker := NewStreamContentPeeker(rec)
	peeker.Header().Set("Content-Type", "text/event-stream")

	chunk := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}],\"error\":null}\n\n")
	_, err := peeker.Write(chunk)
	if err != nil {
		t.Fatalf("unexpected write error: %v", err)
	}
	if rec.Body.Len() == 0 {
		t.Fatalf("peeker should have committed real content")
	}

	finishErr := peeker.Finish()
	if finishErr != nil {
		t.Fatalf("expected Finish() = nil for real content with error:null, got %v", finishErr)
	}
	if errors.Is(finishErr, ErrStreamingInbandError) {
		t.Fatalf("Finish() must not return ErrStreamingInbandError when error is null")
	}
}

func TestStreamContentPeeker_ReasoningContentCommits(t *testing.T) {
	tests := []struct {
		name         string
		chunks       []string
		expectCommit bool
		expectErr    error
	}{
		{
			name:         "OpenAI reasoning_content commits",
			chunks:       []string{"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking...\"}}]}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "OpenAI reasoning alias commits",
			chunks:       []string{"data: {\"choices\":[{\"delta\":{\"reasoning\":\"thinking...\"}}]}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "OpenAI empty reasoning alias does not commit",
			chunks:       []string{"data: {\"choices\":[{\"delta\":{\"reasoning\":\"\"}}]}\n\n", "data: [DONE]\n\n"},
			expectCommit: false,
			expectErr:    ErrStreamingZeroContent,
		},
		{
			name:         "OpenAI empty reasoning_content does not commit",
			chunks:       []string{"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"\"}}]}\n\n", "data: [DONE]\n\n"},
			expectCommit: false,
			expectErr:    ErrStreamingZeroContent,
		},
		{
			name:         "Anthropic thinking_delta commits",
			chunks:       []string{"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"let me think\"}}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "Anthropic empty thinking_delta does not commit",
			chunks:       []string{"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"\"}}\n\n", "data: [DONE]\n\n"},
			expectCommit: false,
			expectErr:    ErrStreamingZeroContent,
		},
		{
			name:         "Responses reasoning_text.delta commits",
			chunks:       []string{"data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"thinking\"}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "Claude content_block_start redacted_thinking commits",
			chunks:       []string{"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"redacted_bytes\"}}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "Claude content_block_start thinking commits",
			chunks:       []string{"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "Claude signature_delta commits",
			chunks:       []string{"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig123\"}}\n\n"},
			expectCommit: true,
			expectErr:    nil,
		},
		{
			name:         "Silent stream without content fails with ErrStreamingZeroContent",
			chunks:       []string{"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\"}}\n\n", "data: [DONE]\n\n"},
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
				t.Fatalf("expected error %v, got %v", tc.expectErr, err)
			}
			if tc.expectCommit && rec.Body.Len() == 0 {
				t.Fatalf("expected stream to commit and write body, but recorder body is empty")
			}
			if !tc.expectCommit && rec.Body.Len() > 0 {
				t.Fatalf("expected stream not to commit, but got recorder body: %s", rec.Body.String())
			}
		})
	}
}
