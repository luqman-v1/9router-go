package proxy

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
)

// goGenAIAPIError mirrors google.golang.org/genai's APIError, the type its
// iterateResponseStream decodes a non-`data:` frame into.
type goGenAIAPIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

// parseGoGenAIStream mirrors the SDK's framing: `data:` frames are payloads,
// anything else must decode as one APIError object.
func parseGoGenAIStream(t *testing.T, body []byte) []goGenAIAPIError {
	t.Helper()
	var apiErrors []goGenAIAPIError
	for _, frame := range bytes.Split(body, []byte("\n\n")) {
		if len(frame) == 0 {
			continue
		}
		if bytes.HasPrefix(frame, []byte("data:")) || frame[0] == ':' {
			continue
		}
		var wrapper struct {
			Error goGenAIAPIError `json:"error"`
		}
		if err := json.Unmarshal(frame, &wrapper); err != nil || wrapper.Error.Message == "" {
			t.Fatalf("iterateResponseStream: invalid stream chunk: %q (err=%v)", frame, err)
		}
		apiErrors = append(apiErrors, wrapper.Error)
	}
	return apiErrors
}

// Issue #31: a Gemini stream that fails after HTTP 200 committed used to be
// closed with an OpenAI-shaped `event: error` frame, which the Go GenAI SDK
// reads as "invalid stream chunk" instead of a typed failure (CLIProxyAPI
// 249ea68d prior art — not decolua parity).
func TestBuildGeminiStreamErrorBytes(t *testing.T) {
	tests := []struct {
		name        string
		code        int
		message     string
		wantCode    int
		wantStatus  string
		wantMessage string
	}{
		{
			name:        "plain text failure after a committed 200",
			code:        http.StatusBadGateway,
			message:     "upstream returned zero output with finishReason MALFORMED_FUNCTION_CALL",
			wantCode:    http.StatusBadGateway,
			wantStatus:  "UNAVAILABLE",
			wantMessage: "upstream returned zero output with finishReason MALFORMED_FUNCTION_CALL",
		},
		{
			name:        "client abort keeps the CANCELLED vocabulary",
			code:        499,
			message:     "upstream request aborted",
			wantCode:    499,
			wantStatus:  "CANCELLED",
			wantMessage: "upstream request aborted",
		},
		{
			name:        "empty message falls back to the status text",
			code:        http.StatusInternalServerError,
			message:     "   ",
			wantCode:    http.StatusInternalServerError,
			wantStatus:  "INTERNAL",
			wantMessage: http.StatusText(http.StatusInternalServerError),
		},
		{
			name:        "upstream Google RPC envelope is preserved",
			code:        http.StatusTooManyRequests,
			message:     `{"error":{"code":429,"message":"Quota exceeded for model","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`,
			wantCode:    http.StatusTooManyRequests,
			wantStatus:  "RESOURCE_EXHAUSTED",
			wantMessage: "Quota exceeded for model",
		},
		{
			name:        "one-element array envelope is unwrapped",
			code:        http.StatusTooManyRequests,
			message:     `[{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}]`,
			wantCode:    http.StatusTooManyRequests,
			wantStatus:  "RESOURCE_EXHAUSTED",
			wantMessage: "Quota exceeded",
		},
		{
			name:        "OpenAI error object is normalized",
			code:        http.StatusBadGateway,
			message:     `{"error":{"message":"backend failure","type":"server_error","code":"internal_server_error"}}`,
			wantCode:    http.StatusBadGateway,
			wantStatus:  "UNAVAILABLE",
			wantMessage: "backend failure",
		},
		{
			name:        "non-positive code becomes 500",
			code:        0,
			message:     "upstream connection lost",
			wantCode:    http.StatusInternalServerError,
			wantStatus:  "INTERNAL",
			wantMessage: "upstream connection lost",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := BuildStreamErrorBytes(tt.code, tt.message, SSEFormatGemini)
			body := string(out)
			if strings.Contains(body, "event: error") || strings.Contains(body, "data:") {
				t.Errorf("Gemini frame must carry no SSE wrapping: %q", body)
			}
			if strings.Contains(body, "[DONE]") {
				t.Errorf("Gemini frame must not carry a sentinel: %q", body)
			}
			apiErrors := parseGoGenAIStream(t, out)
			if len(apiErrors) != 1 {
				t.Fatalf("APIError count = %d, want 1; body=%q", len(apiErrors), body)
			}
			got := apiErrors[0]
			if got.Code != tt.wantCode || got.Status != tt.wantStatus || got.Message != tt.wantMessage {
				t.Errorf("APIError = %+v, want {%d %q %q}", got, tt.wantCode, tt.wantStatus, tt.wantMessage)
			}
		})
	}
}

// The OpenAI and Claude lanes must keep their own frames: the Gemini envelope
// is for the native /v1beta lane alone.
func TestBuildStreamErrorBytesGeminiIsLaneLocal(t *testing.T) {
	openai := string(BuildStreamErrorBytes(http.StatusBadGateway, "boom", SSEFormatOpenAI))
	if !strings.HasPrefix(openai, "data: ") || !strings.HasSuffix(openai, sseDoneFrame) {
		t.Errorf("OpenAI frame changed: %q", openai)
	}
	claude := string(BuildStreamErrorBytes(http.StatusBadGateway, "boom", SSEFormatClaude))
	if !strings.HasPrefix(claude, "event: error\ndata: ") {
		t.Errorf("Claude frame changed: %q", claude)
	}
}

// A copier on the Gemini lane must close an aborted turn with the envelope, not
// an OpenAI error frame — the post-commit failure the SDK could not read.
func TestSSECopyFormat_GeminiAbortEmitsAPIError(t *testing.T) {
	const partial = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"the answer is\"}}]}\n\n"
	rec := &mockResponseWriter{}
	upstream := &errAfterReader{data: partial, err: errStreamBoom{}}
	if err := SSECopyFormat(rec, upstream, rec, SSEFormatGemini, nil); err == nil {
		t.Fatal("expected the read error to be reported")
	}

	out := rec.String()
	if !strings.Contains(out, `"content":"the answer is"`) {
		t.Fatalf("content streamed before the abort must survive, got %q", out)
	}
	if strings.Contains(out, "event: error") || strings.Contains(out, "[DONE]") {
		t.Fatalf("Gemini lane must not emit OpenAI framing: %q", out)
	}
	apiErrors := parseGoGenAIStream(t, []byte(out))
	if len(apiErrors) != 1 {
		t.Fatalf("APIError count = %d, want 1; body=%q", len(apiErrors), out)
	}
	if apiErrors[0].Code != http.StatusBadGateway || apiErrors[0].Status != "UNAVAILABLE" {
		t.Errorf("APIError = %+v, want 502 UNAVAILABLE", apiErrors[0])
	}
}

type errStreamBoom struct{}

func (errStreamBoom) Error() string { return "connection reset by peer" }

// errAfterReader yields data once, then the error.
type errAfterReader struct {
	data string
	err  error
	done bool
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, r.err
}
