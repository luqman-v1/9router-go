package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

type recordedWriter struct {
	header      http.Header
	wroteHeader bool
	code        int
	body        bytes.Buffer
}

func (rw *recordedWriter) Header() http.Header {
	if rw.header == nil {
		rw.header = http.Header{}
	}
	return rw.header
}

func (rw *recordedWriter) Write(b []byte) (int, error) { return rw.body.Write(b) }

func (rw *recordedWriter) WriteHeader(code int) {
	rw.wroteHeader = true
	rw.code = code
}

// An unusable upstream 200 must leave the lane as the 502-class failure the
// combo loop rotates on, with nothing written to the client. Every case below
// answered 200 before this gate existed.
func TestGeminiNonStream_FailsOverOnUnusableBody(t *testing.T) {
	cases := []struct{ name, body string }{
		// block_reason moved out: a SAFETY/other prompt block is a terminal
		// answer now, relayed as finish_reason content_filter (issue #2940) —
		// see TestGeminiNonStream_ServesABlockedPrompt. It used to 502 here,
		// which is exactly the failover-with-lost-reason the issue reports.
		{"empty_candidates", `{"candidates":[]}`},
		{"error_envelope", `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
		{"invalid_json", `{"candidates": [`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordedWriter{}
			err := geminiNonStream(context.Background(), rec, strings.NewReader(tc.body))
			if err == nil {
				t.Fatalf("geminiNonStream returned nil for an unusable 200 body; status=%d body=%q",
					rec.code, rec.body.String())
			}
			var ue *proxy.UpstreamError
			if !errors.As(err, &ue) {
				t.Fatalf("error = %v, want *proxy.UpstreamError so the fallback layer retries", err)
			}
			if ue.StatusCode < http.StatusInternalServerError {
				t.Errorf("status = %d, want a 502-class failure the fallback layer treats as retryable",
					ue.StatusCode)
			}
			if rec.wroteHeader || rec.body.Len() > 0 {
				t.Errorf("wrote to the client anyway: header=%v status=%d body=%q",
					rec.wroteHeader, rec.code, rec.body.String())
			}
		})
	}
}

// A prompt block (promptFeedback.blockReason, zero candidates) is a terminal
// answer, not an unusable body: it serves 200 with finish_reason content_filter
// so the client learns why the turn ended instead of eating a 502 (issue #2940).
func TestGeminiNonStream_ServesABlockedPrompt(t *testing.T) {
	rec := httptest.NewRecorder()
	body := `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[]}`
	if err := geminiNonStream(context.Background(), rec, strings.NewReader(body)); err != nil {
		t.Fatalf("geminiNonStream(blocked) = %v, want a 200 completion", err)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	var got struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if len(got.Choices) != 1 || got.Choices[0].FinishReason != "content_filter" {
		t.Errorf("choices = %+v, want one choice with finish_reason content_filter", got.Choices)
	}
}

// finishReason must ride the house table geminiFinishToOpenAI, so this lane
// agrees with the streaming path and every other Gemini lane. A naive
// strings.ToLower handed the client values outside the OpenAI enum.
func TestGeminiNonStream_FinishReasonRidesTheHouseTable(t *testing.T) {
	cases := []struct{ reason, want string }{
		{"STOP", "stop"},
		{"MAX_TOKENS", "length"},
		{"SAFETY", "content_filter"},
		{"RECITATION", "content_filter"},
		{"BLOCKLIST", "content_filter"},
		{"PROHIBITED_CONTENT", "content_filter"},
		{"LANGUAGE", "content_filter"},
		{"SPII", "content_filter"},
		{"MALFORMED_FUNCTION_CALL", "stop"},
		{"", "stop"},
		{"unknown_reason", "stop"},
		{"safety", "content_filter"},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			body := `{"candidates":[{"content":{"parts":[{"text":"hi"}],"role":"model"},` +
				`"finishReason":"` + tc.reason + `"}]}`
			rec := httptest.NewRecorder()
			if err := geminiNonStream(context.Background(), rec, strings.NewReader(body)); err != nil {
				t.Fatalf("geminiNonStream: %v", err)
			}
			var got struct {
				Choices []struct {
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %s: %v", rec.Body.String(), err)
			}
			if len(got.Choices) != 1 {
				t.Fatalf("choices = %d, want 1 in %s", len(got.Choices), rec.Body.String())
			}
			if got.Choices[0].FinishReason != tc.want {
				t.Errorf("finish_reason = %q, want %q for Gemini %q",
					got.Choices[0].FinishReason, tc.want, tc.reason)
			}
		})
	}
}

// A usable body still serves 200 with its text, its finish reason and its
// usage — the gate must not reject a real answer.
func TestGeminiNonStream_ServesAUsableBody(t *testing.T) {
	body := `{"candidates":[{"content":{"parts":[{"text":"Hello"}],"role":"model"},` +
		`"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":8}}`
	rec := httptest.NewRecorder()
	if err := geminiNonStream(context.Background(), rec, strings.NewReader(body)); err != nil {
		t.Fatalf("geminiNonStream: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	var got struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if len(got.Choices) != 1 || got.Choices[0].Message.Content != "Hello" {
		t.Errorf("content = %q, want Hello in %s", got.Choices, rec.Body.String())
	}
	if got.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", got.Choices[0].FinishReason)
	}
	if got.Usage.PromptTokens != 5 || got.Usage.CompletionTokens != 8 {
		t.Errorf("usage = %+v, want 5 prompt / 8 completion tokens", got.Usage)
	}
}

// A functionCall part is the answer on this lane, not blank text. The shared
// converter carries it as an OpenAI tool call with finish_reason tool_calls.
func TestGeminiNonStream_KeepsToolCalls(t *testing.T) {
	body := `{"candidates":[{"content":{"parts":[{"functionCall":` +
		`{"name":"get_weather","args":{"city":"Paris"}}}],"role":"model"},"finishReason":"STOP"}]}`
	rec := httptest.NewRecorder()
	if err := geminiNonStream(context.Background(), rec, strings.NewReader(body)); err != nil {
		t.Fatalf("geminiNonStream: %v", err)
	}
	var got struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if len(got.Choices) != 1 {
		t.Fatalf("choices = %d, want 1 in %s", len(got.Choices), rec.Body.String())
	}
	calls := got.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "get_weather" {
		t.Errorf("tool_calls = %+v, want one get_weather call", calls)
	}
	if got.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", got.Choices[0].FinishReason)
	}
}

func TestGeminiThoughtSigScopeAndComboAlias(t *testing.T) {
	translator.ClearGeminiThoughtSignatures()
	sig := strings.Repeat("S", 1900)
	respJSON := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"lookup","args":{}},"thoughtSignature":"` + sig + `"}]},"finishReason":"STOP"}]}`
	comboCtx := translator.WithRequestedModel(context.Background(), "claude-combo")
	assertReplay := func(label, sessionID, apiKeyID string) {
		t.Helper()
		req := `{"model":"gemini-3.8-flash","messages":[{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}]}`
		out, err := translator.TranslateOpenAIToGeminiWithSession([]byte(req), sessionID, apiKeyID)
		if err != nil || !strings.Contains(string(out), sig) {
			t.Errorf("%s replay missed stored sig (err=%v)", label, err)
		}
	}
	rec := httptest.NewRecorder()
	if err := geminiStream(rec, strings.NewReader("data: "+respJSON+"\n\n"), comboCtx, &Request{SessionID: "sess-s"}, "gemini-3.8-flash"); err != nil {
		t.Fatalf("geminiStream(combo): %v", err)
	}
	if strings.Contains(rec.Body.String(), "__ts__") || !strings.Contains(rec.Body.String(), `"model":"gemini"`) {
		t.Errorf("unexpected stream output: %s", rec.Body.String())
	}
	assertReplay("stream-combo", "sess-s", "")
	if err := geminiNonStreamWithRequest(comboCtx, httptest.NewRecorder(), strings.NewReader(respJSON), &Request{SessionID: "sess-ns", APIKeyID: "key-ns", ModelName: "gemini-3.8-flash"}, ""); err != nil {
		t.Fatalf("geminiNonStreamWithRequest: %v", err)
	}
	assertReplay("nonstream-scoped", "sess-ns", "key-ns")
	if err := zedGeminiWhole(httptest.NewRecorder(), &Request{Ctx: comboCtx, APIKeyID: "key-zed"}, "gemini-3.8-flash", []byte(respJSON)); err != nil {
		t.Fatalf("zedGeminiWhole: %v", err)
	}
	assertReplay("zed-whole", "", "key-zed")
	if err := geminiStream(httptest.NewRecorder(), strings.NewReader("data: "+respJSON+"\n\n"), context.Background(), nil); err != nil {
		t.Fatalf("geminiStream(nil req): %v", err)
	}
}
