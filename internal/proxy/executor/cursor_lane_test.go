package executor

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// errorsAsUpstream reports whether err is a *proxy.UpstreamError and binds it.
func errorsAsUpstream(err error, target **proxy.UpstreamError) bool {
	var ue *proxy.UpstreamError
	if errors.As(err, &ue) && ue != nil {
		*target = ue
		return true
	}
	return false
}

// cursorH2Server starts an HTTP/2-enabled TLS test server and points the
// lane's client factory and endpoint at it.
func cursorH2Server(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cursorH2ClientFactory = func(*Request) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { cursorH2ClientFactory = cursorH2Client })
	return srv
}

func cursorTestConfig() *providers.ProviderConfig {
	return &providers.ProviderConfig{BaseURL: "https://api2.cursor.sh"}
}

func cursorLaneRequest(t *testing.T, body string, stream bool, connData map[string]any, apiKey string) *Request {
	t.Helper()
	return &Request{
		Ctx:         context.Background(),
		Client:      http.DefaultClient,
		Config:      cursorTestConfig(),
		Provider:    "cursor",
		APIKey:      apiKey,
		Body:        []byte(body),
		IsStream:    stream,
		ConnData:    connData,
		ModelName:   "gpt-5.2",
		ResponseBuf: &bytes.Buffer{},
	}
}

func cursorSSEFrames(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, frame := range strings.Split(body, "\n\n") {
		frame = strings.TrimSpace(frame)
		if !strings.HasPrefix(frame, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(frame, "data: ")
		if payload == "[DONE]" {
			out = append(out, map[string]any{"done": true})
			continue
		}
		var chunk map[string]any
		if err := jsonv2.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("SSE frame is not JSON: %q", payload)
		}
		out = append(out, chunk)
	}
	return out
}

func cursorTextFrame(text string) []byte {
	payload := pbLenField(cursorRespResponse, pbStrField(cursorRespText, text))
	return cursorWrapFrame(payload)
}

func cursorToolCallFrame(id, name, args string) []byte {
	mcp := pbLenField(cursorMCPToolsList, pbStrField(cursorMCPToolName, name))
	call := pbStrField(cursorToolID, id+"\nmc_x")
	call = append(call, pbStrField(cursorToolName, name)...)
	call = append(call, pbVarintField(cursorToolIsLast, 1)...)
	call = append(call, pbLenField(cursorToolMCPParam, mcp)...)
	call = append(call, pbStrField(cursorToolRawArgs, args)...)
	return cursorWrapFrame(pbLenField(cursorRespToolCall, call))
}

func cursorChatBody(t *testing.T, model string, stream bool) string {
	t.Helper()
	b, err := jsonv2.Marshal(map[string]any{
		"model":  model,
		"stream": stream,
		// An image part keeps the request on the ChatService lane: upstream
		// routes text-only turns to AgentService (isAgentCapableRequest).
		"messages": []map[string]any{{"role": "user", "content": []map[string]any{
			{"type": "text", "text": "hello cursor"},
			{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/x.png"}},
		}}},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(b)
}

// TestForwardCursor_ChatLaneStream drives the ChatService lane end to end:
// the request carries the Connect headers and a framed protobuf body, and
// text/thinking/tool-call frames become OpenAI SSE chunks.
func TestForwardCursor_ChatLaneStream(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/aiserver.v1.ChatService/StreamUnifiedChatWithTools" {
			t.Errorf("path = %q, want the ChatService path", r.URL.Path)
		}
		if got := r.Header.Get("x-cursor-checksum"); got == "" {
			t.Error("missing x-cursor-checksum")
		}
		if got := r.Header.Get("content-type"); got != "application/connect+proto" {
			t.Errorf("content-type = %q", got)
		}
		if got := r.Header.Get("authorization"); !strings.HasPrefix(got, "Bea") {
			t.Errorf("authorization = %q, want a bearer token", got)
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) < 5 || body[0] != 0 {
			t.Fatalf("request body is not a Connect frame: %x", body)
		}
		if !bytes.Contains(body, []byte("hello cursor")) {
			t.Error("request frame is missing the message text")
		}
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(cursorTextFrame("Hello"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write(cursorToolCallFrame("call_9", "get_weather", `{"city":"SF"}`))
		if flusher != nil {
			flusher.Flush()
		}
	})
	cursorChatTargetURL = srv.URL + "/aiserver.v1.ChatService/StreamUnifiedChatWithTools"
	t.Cleanup(func() { cursorChatTargetURL = cursorChatURL })

	rec := httptest.NewRecorder()
	connData := map[string]any{"machineId": "123e4567-e89b-12d3-a456-426614174000"}
	if err := ForwardCursor(rec, cursorLaneRequest(t, cursorChatBody(t, "gpt-5.2", true), true, connData, "cursor_token_abc")); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type = %q, want text/event-stream", ct)
	}
	frames := cursorSSEFrames(t, rec.Body.String())
	if len(frames) < 4 {
		t.Fatalf("frames = %d, want role/content/tool/finish/done", len(frames))
	}
	joined := rec.Body.String()
	for _, want := range []string{
		`"role":"assistant"`,
		`"content":"Hello"`,
		`"name":"get_weather"`,
		`"arguments":"{\"city\":\"SF\"}"`,
		`"finish_reason":"tool_calls"`,
		`"estimated":true`,
		"data: [DONE]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in stream:\n%s", want, joined)
		}
	}
}

// TestForwardCursor_ChatLaneNonStream folds the frames into one completion.
func TestForwardCursor_ChatLaneNonStream(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(cursorTextFrame("Hello"))
		_, _ = w.Write(cursorTextFrame(" world"))
	})
	cursorChatTargetURL = srv.URL + "/aiserver.v1.ChatService/StreamUnifiedChatWithTools"
	t.Cleanup(func() { cursorChatTargetURL = cursorChatURL })

	rec := httptest.NewRecorder()
	connData := map[string]any{"machineId": "123e4567-e89b-12d3-a456-426614174000"}
	if err := ForwardCursor(rec, cursorLaneRequest(t, cursorChatBody(t, "claude-4.5-sonnet", false), false, connData, "cursor_token_abc")); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	var out map[string]any
	if err := jsonv2.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON: %v\n%s", err, rec.Body.String())
	}
	if out["object"] != "chat.completion" {
		t.Errorf("object = %v", out["object"])
	}
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %d", len(choices))
	}
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg["content"] != "Hello world" {
		t.Errorf("content = %v, want Hello world", msg["content"])
	}
	if choice["finish_reason"] != "stop" {
		t.Errorf("finish_reason = %v", choice["finish_reason"])
	}
	usage, _ := out["usage"].(map[string]any)
	if usage["estimated"] != true {
		t.Errorf("usage = %v, want the estimated block", usage)
	}
}

// TestForwardCursor_ChatLaneErrorFrame surfaces an upstream error document
// as a real status instead of an empty 200.
func TestForwardCursor_ChatLaneErrorFrame(t *testing.T) {
	doc := []byte(`{"error":{"code":"resource_exhausted","message":"rate limited"}}`)
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(cursorWrapFrame(doc))
	})
	cursorChatTargetURL = srv.URL + "/aiserver.v1.ChatService/StreamUnifiedChatWithTools"
	t.Cleanup(func() { cursorChatTargetURL = cursorChatURL })

	rec := httptest.NewRecorder()
	connData := map[string]any{"machineId": "123e4567-e89b-12d3-a456-426614174000"}
	err := ForwardCursor(rec, cursorLaneRequest(t, cursorChatBody(t, "gpt-5.2", false), false, connData, "cursor_token_abc"))
	var ue *proxy.UpstreamError
	if !errorsAsUpstream(err, &ue) {
		t.Fatalf("error = %v, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "rate limited") {
		t.Errorf("body = %s, want the upstream message", ue.Body)
	}
}

// TestForwardCursor_RefusesEncryptedToken: a safe-storage-wrapped token
// fails with the upstream message instead of shipping as a bearer.
func TestForwardCursor_RefusesEncryptedToken(t *testing.T) {
	rec := httptest.NewRecorder()
	connData := map[string]any{"machineId": "123e4567-e89b-12d3-a456-426614174000"}
	err := ForwardCursor(rec, cursorLaneRequest(t, cursorChatBody(t, "gpt-5.2", true), true, connData, "cursor-safe-storage:v1:djEwabc"))
	var ue *proxy.UpstreamError
	if !errorsAsUpstream(err, &ue) {
		t.Fatalf("error = %v, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "cursor-safe-storage") {
		t.Errorf("body = %s, want the encrypted-token message", ue.Body)
	}
}

// TestForwardCursor_ExpiredSessionFailsClosed: a session_rt_ login inside
// the refresh lead window answers 401 so the combo rotates the account.
func TestForwardCursor_ExpiredSessionFailsClosed(t *testing.T) {
	rec := httptest.NewRecorder()
	header := "eyJhbGciOiJIUzI1NiJ9"
	payload := "eyJleHAiOjE3MDAwMDAwMDB9"
	jwk := map[string]any{"kty": "EC", "crv": "P-256", "x": "AAAA", "y": "AAAA", "d": "AAAA"}
	connData := map[string]any{
		"machineId":    "123e4567-e89b-12d3-a456-426614174000",
		"refreshToken": "session_rt_refresh",
		"dpopJwk":      jwk,
	}
	cursorPinFixtureClock(t, 1_700_000_000_000)
	err := ForwardCursor(rec, cursorLaneRequest(t, cursorChatBody(t, "gpt-5.2", true), true, connData, header+"."+payload+".sig"))
	var ue *proxy.UpstreamError
	if !errorsAsUpstream(err, &ue) {
		t.Fatalf("error = %v, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", ue.StatusCode)
	}
}

// TestForwardCursor_FailOpenWithoutMachineID: a connection the lane cannot
// serve keeps the bearer stub path (the OpenAI-shaped forward at the
// registry base URL).
func TestForwardCursor_FailOpenWithoutMachineID(t *testing.T) {
	var gotPath, gotAuth string
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"stub"},"finish_reason":"stop"}]}`)
	}))
	defer fallback.Close()

	cfg := cursorTestConfig()
	cfg.BaseURL = fallback.URL
	rec := httptest.NewRecorder()
	req := cursorLaneRequest(t, cursorChatBody(t, "gpt-5.2", false), false, map[string]any{}, "cursor_token_abc")
	req.Config = cfg
	if err := ForwardCursor(rec, req); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	// The cursor registry entry carries no chat path, so the stub forward
	// posts at the base root — the exact behavior before this change.
	if gotPath == "" {
		t.Error("fallback request never reached the stub upstream")
	}
	if gotAuth == "" {
		t.Error("fallback request carried no authorization header")
	}
	if !strings.Contains(rec.Body.String(), "stub") {
		t.Errorf("body = %s, want the stub upstream's answer", rec.Body.String())
	}
}

// TestForwardCursor_RegistryRegistration is the behavioural proof the lane
// exists: before this change executor.Get("cursor") was nil and every
// cursor request fell through to the generic forward.
func TestForwardCursor_RegistryRegistration(t *testing.T) {
	RegisterAll()
	if executor := Get("cursor"); executor == nil {
		t.Fatal("no executor registered for cursor")
	}
}
