package chat

import (
	"bufio"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// The action is the last colon segment of the path suffix; a model id never
// contains one, and both the one-segment and two-segment forms are accepted.
func TestGeminiPathAction(t *testing.T) {
	cases := []struct {
		suffix string
		model  string
		stream bool
		ok     bool
	}{
		{"deepseek/deepseek-chat:generateContent", "deepseek/deepseek-chat", false, true},
		{"deepseek/deepseek-chat:streamGenerateContent", "deepseek/deepseek-chat", true, true},
		{"gemini-4-argon:generateContent", "gemini-4-argon", false, true},
		{"models/deepseek/deepseek-chat:generateContent", "deepseek/deepseek-chat", false, true},
		{"deepseek/deepseek-chat", "", false, false},
		{"deepseek/deepseek-chat:countTokens", "", false, false},
		{"", "", false, false},
	}
	for _, tc := range cases {
		model, stream, ok := GeminiPathAction(tc.suffix)
		if ok != tc.ok || model != tc.model || stream != tc.stream {
			t.Errorf("GeminiPathAction(%q) = (%q,%v,%v), want (%q,%v,%v)",
				tc.suffix, model, stream, ok, tc.model, tc.stream, tc.ok)
		}
	}
}

func TestGeminiStreamWriter_PassThrough(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := newGeminiStreamWriter(context.Background(), rec, "deepseek/deepseek-chat")

	chunk1 := []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek/deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello \"}}]}\n\n")
	chunk2 := []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek/deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"world!\"}}]}\n\n")
	chunkDone := []byte("data: [DONE]\n\n")

	// Write chunk 1 in two slices to test boundary handling
	if _, err := sw.Write(chunk1[:20]); err != nil {
		t.Fatalf("Write part 1: %v", err)
	}
	if _, err := sw.Write(chunk1[20:]); err != nil {
		t.Fatalf("Write part 2: %v", err)
	}
	if _, err := sw.Write(chunk2); err != nil {
		t.Fatalf("Write chunk 2: %v", err)
	}
	if _, err := sw.Write(chunkDone); err != nil {
		t.Fatalf("Write chunkDone: %v", err)
	}
	sw.finish()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Hello ") {
		t.Errorf("body missing Hello: %s", body)
	}
	if !strings.Contains(body, "world!") {
		t.Errorf("body missing world!: %s", body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Errorf("Gemini stream must not contain [DONE]: %s", body)
	}
}

func TestGeminiStreamWriter_ErrorBuffering(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := newGeminiStreamWriter(context.Background(), rec, "deepseek/deepseek-chat")

	sw.WriteHeader(http.StatusBadRequest)
	if _, err := sw.Write([]byte(`{"error":{"message":"bad request"}}`)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	sw.finish()

	if sw.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", sw.status)
	}
	if !strings.Contains(sw.errBuf.String(), "bad request") {
		t.Errorf("errBuf = %q, want bad request", sw.errBuf.String())
	}
	// Headers must not be sent on client w yet when error occurs
	if rec.Code != http.StatusOK && rec.Code != 0 {
		// rec default code is 200 if not called, or 0
		if rec.Header().Get("Content-Type") == "text/event-stream" {
			t.Errorf("event-stream headers must not be sent on error")
		}
	}
}

// A slow /v1beta stream must keep the connection alive with empty SSE frames:
// google.golang.org/genai skips "\n\n" but aborts on ": keep-alive" with
// "invalid stream chunk" (CLIProxyAPI 173baf1de prior art, not decolua parity).
//
// The heartbeat runs on its own goroutine and the interval is 15s, so the
// response has to be read off a real listener: httptest.ResponseRecorder is not
// goroutine-safe and would race the ticker.
func TestGeminiStreamGenerateContent_KeepAliveIsEmptyFrame(t *testing.T) {
	// Drive the heartbeat at 50ms instead of the shipped 15s. The tick loop
	// skips a tick whose stream was written within the interval, so 15s emits
	// the first keep-alive on the second tick — ~30s, the whole deadline this
	// test used to spend waiting. At 50ms the second frame arrives in ~100ms and
	// the assertion measures the frame's shape, not the runner's speed.
	geminiKeepAliveIntervalNs.Store(int64(50 * time.Millisecond))
	t.Cleanup(func() { geminiKeepAliveIntervalNs.Store(0) })
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"some-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		<-release
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	// A custom node, not a registry provider: only a node dials the baseUrl it
	// was seeded with, so the fake upstream is the one that answers.
	if _, err := database.Exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES
		('openai-compatible-chat-gemini-hb', 'openai-compatible', 'Gemini HB Node',
			'{"prefix":"ghb","apiType":"openai-compatible","baseUrl":"` + upstream.URL + `/v1/chat/completions"}',
			'2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	nodeData, _ := json.Marshal(map[string]any{"apiKey": "sk-node-key"})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-gemini-hb', 'openai-compatible-chat-gemini-hb', 'apikey', 'Gemini HB Node', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(nodeData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.HandleGeminiGenerateContent(w, r)
	}))
	defer gateway.Close()

	var releaseOnce sync.Once
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseUpstream()

	req, err := http.NewRequest("POST", gateway.URL+"/v1beta/models/ghb/some-model:streamGenerateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST gateway: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// The upstream holds the stream open after the first data frame, so every
	// later frame is the gateway's keep-alive. Read frames until a second one
	// arrives. The 5s deadline is a hundred ticks of the 50ms period installed
	// above: it bounds a hang without measuring how loaded the runner is.
	frames := make(chan string, 8)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			frames <- scanner.Text() + "\n"
		}
	}()

	var body strings.Builder
	second := ""
	deadline := time.After(5 * time.Second)
	for second == "" {
		select {
		case line, ok := <-frames:
			if !ok {
				t.Fatalf("stream closed before a keep-alive frame: %q", body.String())
			}
			body.WriteString(line)
			if line == "\n" && strings.Count(body.String(), "\n\n") >= 2 {
				second = line
			}
		case <-deadline:
			releaseUpstream()
			t.Fatalf("no keep-alive frame within 30s, body = %q", body.String())
		}
	}
	releaseUpstream()

	if strings.Contains(body.String(), ": keep-alive") {
		t.Errorf("Gemini lane must never emit a comment heartbeat: %q", body.String())
	}
	if !strings.Contains(body.String(), "hi") {
		t.Errorf("stream lost the translated chunk: %q", body.String())
	}
}

// The same stream failing before any 200 commits must answer JSON, never a
// keep-alive byte: the heartbeat starts inside WriteHeader(200).
func TestGeminiStreamGenerateContent_ErrorPathHasNoKeepAlive(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
	}))
	defer upstream.Close()

	// A custom node, not a registry provider: only a node dials the baseUrl it
	// was seeded with, so the fake upstream is the one that answers.
	if _, err := database.Exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES
		('openai-compatible-chat-gemini-err', 'openai-compatible', 'Gemini Err Node',
			'{"prefix":"gerr","apiType":"openai-compatible","baseUrl":"` + upstream.URL + `/v1/chat/completions"}',
			'2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	customData, _ := json.Marshal(map[string]any{"apiKey": "sk-node-key"})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-gemini-err', 'openai-compatible-chat-gemini-err', 'apikey', 'Gemini Err Node', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(customData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1beta/models/gerr/some-model:streamGenerateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))

	handler.HandleGeminiGenerateContent(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, "\n\n") {
		t.Errorf("error response must be plain JSON, got %q", body)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429 (body %q)", rec.Code, body)
	}
}

// An inlineData attachment the translator refuses (an unsupported binary
// media type) must reach the client as this endpoint's own 400 envelope with
// the media type named, never as a relabeled image_url (#2005).
func TestGeminiGenerateContentRejectsUnsupportedInlineData(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1beta/models/m/some-model:generateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/octet-stream","data":"AAEC"}}]}]}`))

	handler.HandleGeminiGenerateContent(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("parse envelope: %v", err)
	}
	if envelope.Error.Status != "INVALID_ARGUMENT" {
		t.Errorf("status = %q, want INVALID_ARGUMENT", envelope.Error.Status)
	}
	if !strings.Contains(envelope.Error.Message, "application/octet-stream") {
		t.Errorf("message = %q, want the refused media type named", envelope.Error.Message)
	}
}

// Issue #31: a Gemini stream that fails after the 200 committed must carry one
// native Google RPC error envelope, not an OpenAI `event: error` frame the SDK
// reads as "invalid stream chunk" (CLIProxyAPI 249ea68d prior art).
func TestGeminiStreamWriter_PostCommitErrorIsAPIErrorEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := newGeminiStreamWriter(context.Background(), rec, "some-model")

	if _, err := sw.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"some-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	sw.WriteHeader(http.StatusBadGateway)
	sw.fail(http.StatusBadGateway, "upstream connection lost")
	sw.closeHeartbeat()

	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the committed 200", rec.Code)
	}
	if strings.Contains(body, "event: error") || strings.Contains(body, "[DONE]") {
		t.Fatalf("Gemini lane must not emit OpenAI framing: %q", body)
	}
	if !strings.Contains(body, "hi") {
		t.Errorf("content before the failure must survive: %q", body)
	}

	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	frames := strings.Split(strings.TrimSpace(body), "\n\n")
	last := frames[len(frames)-1]
	if err := json.Unmarshal([]byte(last), &envelope); err != nil {
		t.Fatalf("terminal frame is not one JSON envelope: %q (err=%v)", last, err)
	}
	if envelope.Error.Code != http.StatusBadGateway || envelope.Error.Status != "UNAVAILABLE" {
		t.Errorf("envelope = %+v, want 502 UNAVAILABLE", envelope.Error)
	}
	if !strings.Contains(envelope.Error.Message, "upstream connection lost") {
		t.Errorf("message = %q, want the failure reason", envelope.Error.Message)
	}
}

// A write that carries the terminal error and trailing content in one call must
// not let that tail reach the client: the copier's envelope is the last frame.
func TestGeminiStreamWriter_TerminalErrorDropsTrailingContent(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := newGeminiStreamWriter(context.Background(), rec, "some-model")

	if _, err := sw.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"some-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")); err != nil {
		t.Fatalf("Write content: %v", err)
	}
	// One write: the error event, then a further content event after it.
	tail := "data: {\"error\":{\"message\":\"upstream died\",\"type\":\"server_error\",\"code\":\"upstream_error\"}}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"some-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"AFTER-THE-END\"}}]}\n\n"
	if _, err := sw.Write([]byte(tail)); err != nil {
		t.Fatalf("Write error+tail: %v", err)
	}
	sw.finish()
	sw.closeHeartbeat()

	body := rec.Body.String()
	if strings.Contains(body, "AFTER-THE-END") {
		t.Fatalf("content after the terminal error reached the client: %q", body)
	}
	if strings.Count(body, `"error"`) != 1 {
		t.Fatalf("error frame count = %d, want exactly 1: %q", strings.Count(body, `"error"`), body)
	}
	if strings.Contains(body, "[DONE]") || strings.Contains(body, "event: error") {
		t.Fatalf("Gemini lane must not emit OpenAI framing: %q", body)
	}
}
