package executor

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// toolCallErrorStream is the MiniMax mavis shape for a tool call the gateway
// refused: a Claude Messages stream that opens a tool_use block, streams part
// of its arguments, then injects `event: error` and closes. The provider's
// reason lives in the error event.
func toolCallErrorStream(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"MiniMax-M2","usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_01","name":"terminal","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":"}}

event: error
data: {"type":"error","error":{"type":"api_error","message":"tool call failed: invalid arguments"}}

`)
}

func newMinimaxToolCallRequest(t *testing.T, baseURL string, isStream bool) *Request {
	t.Helper()
	return &Request{
		Ctx:       t.Context(),
		Client:    &http.Client{Timeout: 10 * time.Second},
		Config:    &providers.ProviderConfig{BaseURL: baseURL, Format: "claude"},
		Provider:  "minimax-code",
		ModelName: "MiniMax-M2",
		APIKey:    "test-token",
		Body:      []byte(`{"model":"MiniMax-M2","messages":[{"role":"user","content":"run terminal"}]}`),
		ConnData:  map[string]any{"authType": "oauth"},
		IsStream:  isStream,
		// A Chat Completions client on a Claude-format upstream: the
		// translation lane, where the provider's error event used to be
		// dropped instead of surfaced.
		UpstreamClaude: true,
	}
}

// A provider error event in a Claude Messages stream must reach the OpenAI
// client carrying the provider's own reason — never a silently truncated
// stream with a fabricated network_error finish_reason (#1505).
func TestForwardMinimaxCodeSurfacesStreamToolCallError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(toolCallErrorStream))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	err := ForwardMinimaxCode(rec, newMinimaxToolCallRequest(t, upstream.URL, true))

	var ue *proxy.UpstreamError
	if err == nil {
		t.Fatal("a provider error event was reported as a served turn")
	}
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want an upstream error the fallback layer can classify", err)
	}
	if ue.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", ue.StatusCode, http.StatusBadGateway)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tool call failed: invalid arguments") {
		t.Errorf("stream body = %q, want the provider's error message in-band", body)
	}
	if strings.Contains(body, "network_error") {
		t.Errorf("stream body fabricated a network_error finish_reason: %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Errorf("stream body = %q, want the closing [DONE] after the error frame", body)
	}
}

// The same refusal in a non-streaming answer must not translate into an empty
// 200 chat.completion: an agent that sees an empty success re-issues the
// same tool call forever (#1505).
func TestForwardMinimaxCodeSurfacesNonStreamToolCallError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"tool call failed: invalid arguments"}}`)
	}))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	err := ForwardMinimaxCode(rec, newMinimaxToolCallRequest(t, upstream.URL, false))

	var ue *proxy.UpstreamError
	if err == nil {
		t.Fatal("a 200 provider error body was translated into a served completion")
	}
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want an upstream error the fallback layer can classify", err)
	}
	if !strings.Contains(ue.Error(), "tool call failed: invalid arguments") {
		t.Errorf("error = %q, want the provider's message", ue.Error())
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want nothing written under a 200", rec.Body.String())
	}
}

// toolCallErrorThenRecoveryStream is the transient-failure shape: the gateway
// injects `event: error`, then recovers and still delivers a real answer that
// ends with message_delta/message_stop and [DONE].
func toolCallErrorThenRecoveryStream(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"MiniMax-M2","usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"recovered answer"}}

event: error
data: {"type":"error","error":{"type":"api_error","message":"transient upstream hiccup"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

data: [DONE]

`)
}

// An in-band error a stream recovers from must not fail the completed turn:
// the answer stands (the passthrough's inbandFailure rule — no failure once a
// terminal frame was seen). Failing it would retry a served answer and append
// an error frame after the [DONE] a strict client already stopped at.
func TestForwardMinimaxCodeServesStreamRecoveredAfterToolCallError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(toolCallErrorThenRecoveryStream))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	if err := ForwardMinimaxCode(rec, newMinimaxToolCallRequest(t, upstream.URL, true)); err != nil {
		t.Fatalf("failed a recovered completion: %v\nbody: %q", err, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "recovered answer") {
		t.Errorf("stream body = %q, want the recovered answer served", body)
	}
	if n := strings.Count(body, "data: [DONE]"); n != 1 {
		t.Errorf("stream body closed %d times: %q", n, body)
	}
	if strings.Contains(body, "transient upstream hiccup") {
		t.Errorf("stream body leaked the swallowed error frame: %q", body)
	}
}

// A 200 envelope whose `code` is an application code must not become the HTTP
// status: `"code":404` for a model_not_found refusal is not a 404. Reading it
// as one strips the failure of its fallback eligibility, which the
// established envelope path (errorEnvelopeStatus, `status` only) preserves.
func TestForwardMinimaxCodeNonStreamAppCodeIsNotAnHTTPStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"type":"error","error":{"code":404,"message":"model_not_found"}}`)
	}))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	err := ForwardMinimaxCode(rec, newMinimaxToolCallRequest(t, upstream.URL, false))

	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want an upstream error the fallback layer can classify", err)
	}
	if ue.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want %d: the application code 404 is not an HTTP status", ue.StatusCode, http.StatusBadGateway)
	}
	if !strings.Contains(ue.Error(), "model_not_found") {
		t.Errorf("error = %q, want the provider's message", ue.Error())
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want nothing written under a 200", rec.Body.String())
	}
}
