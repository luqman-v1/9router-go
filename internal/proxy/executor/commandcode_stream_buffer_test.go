package executor

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// commandcodeFrame builds one NDJSON frame the way the provider sends it.
func commandcodeFrame(data string) string { return "data: " + data + "\n" }

// TestHandleCommandcodeStream_FrameSizeBounds pins both sides of the CommandCode
// NDJSON scanner bound: an ordinary large valid frame must reach the client, and
// a frame past the shared 10 MiB SSE ceiling must still be refused rather than
// buffered without limit.
func TestHandleCommandcodeStream_FrameSizeBounds(t *testing.T) {
	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{
			// Past the old 256 KiB line cap, far below the shared ceiling.
			name: "large valid frame is relayed",
			size: 1 << 20,
		},
		{
			name:    "frame past the shared ceiling is refused",
			size:    11 << 20,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := strings.Repeat("lorem ipsum dolor sit amet ", tt.size/27+1)[:tt.size]

			req := &Request{StartTime: time.Now().Add(-time.Second), Ctx: context.Background()}
			rec := httptest.NewRecorder()

			upstream := commandcodeFrame(`{"type":"text-delta","text":"`+text+`"}`) +
				commandcodeFrame(`{"type":"finish","finishReason":"stop"}`)

			err := handleCommandcodeStream(rec, req, strings.NewReader(upstream), "deepseek-v4")
			if (err != nil) != tt.wantErr {
				t.Fatalf("handleCommandcodeStream error = %v, wantErr %v", err, tt.wantErr)
			}

			body := rec.Body.String()
			if got := strings.Contains(body, text); got == tt.wantErr {
				t.Fatalf("body carries the large delta = %v, want %v (%d bytes written)", got, !tt.wantErr, len(body))
			}
			if !strings.Contains(body, "data: [DONE]") {
				t.Fatal("stream ended without [DONE]")
			}
		})
	}
}

// TestHandleCommandcodeNonStream_LargeValidFrame covers the stream:false lane,
// which folds the same frames into one chat.completion.
func TestHandleCommandcodeNonStream_LargeValidFrame(t *testing.T) {
	text := strings.Repeat("lorem ipsum dolor sit amet ", 40_000) // ~1 MiB

	req := &Request{StartTime: time.Now().Add(-time.Second), Ctx: context.Background()}
	rec := httptest.NewRecorder()

	upstream := commandcodeFrame(`{"type":"text-delta","text":"`+text+`"}`) +
		commandcodeFrame(`{"type":"finish","finishReason":"stop"}`)

	if err := handleCommandcodeNonStream(rec, req, strings.NewReader(upstream), "deepseek-v4"); err != nil {
		t.Fatalf("handleCommandcodeNonStream error: %v", err)
	}
	if !strings.Contains(rec.Body.String(), text) {
		t.Fatalf("folded completion does not carry the large delta (%d bytes written)", rec.Body.Len())
	}
}
