package executor

import (
	"bufio"
	"context"
	"encoding/binary"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

// ─── AgentService frame builders for the fake upstream ─────────────────────

// serverMessage{1: interaction_update{1: text_delta{1: text}}} — the lane's
// decoder reads field 1 → field 1 → field 1, matching upstream.
func cursorAgentTextFrame(text string) []byte {
	textDelta := pbStrField(cursorInteractionTextDelta, text)
	update := pbLenField(cursorInteractionTextDelta, textDelta)
	return cursorWrapFrame(pbLenField(cursorServerInteraction, update))
}

func cursorAgentThinkingFrame(text string) []byte {
	// The wire is update.thinkingDelta(4) { delta.text(1) } — upstream
	// cursor.js:770 extracts field 1 out of the field-4 wrapper.
	thinkDelta := pbStrField(cursorDeltaText, text)
	update := pbLenField(cursorInteractionThinkingDelta, thinkDelta)
	return cursorWrapFrame(pbLenField(cursorServerInteraction, update))
}

func cursorAgentKVGetFrame(id uint64) []byte {
	kv := pbVarintField(cursorKVId, id)
	kv = append(kv, pbLenField(cursorKVGet, nil)...)
	return cursorWrapFrame(pbLenField(cursorServerKV, kv))
}

func cursorAgentExecContextFrame() []byte {
	exec := pbLenField(cursorExecContext, nil)
	return cursorWrapFrame(pbLenField(cursorServerExec, exec))
}

func cursorAgentMCPCallFrame(callID, name string) []byte {
	entry := pbStrField(cursorStructKey, "city")
	entry = append(entry, pbLenField(cursorStructValue, pbStrField(cursorValueString, "SF"))...)
	args := pbLenField(cursorMCPArgsEntry, entry)
	mcp := pbStrField(cursorMCPArgsName, name)
	mcp = append(mcp, args...)
	mcp = append(mcp, pbStrField(cursorMCPArgsCallID, callID)...)
	mcp = append(mcp, pbStrField(cursorMCPArgsToolName, name)...)
	exec := pbLenField(cursorExecMCPCall, mcp)
	return cursorWrapFrame(pbLenField(cursorServerExec, exec))
}

// cursorReadConnectFrame reads one envelope frame off the client's request
// body stream (the duplex direction).
func cursorReadConnectFrame(t *testing.T, br *bufio.Reader) (flags byte, payload []byte) {
	t.Helper()
	hdr := make([]byte, 5)
	if _, err := io.ReadFull(br, hdr); err != nil {
		t.Fatalf("read client frame header: %v", err)
	}
	length := binary.BigEndian.Uint32(hdr[1:5])
	payload = make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read client frame payload: %v", err)
	}
	return hdr[0], payload
}

func cursorAgentBodyWithMessages(t *testing.T, n int) string {
	t.Helper()
	msgs := make([]map[string]any, 0, n+1)
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": "turn"})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "final question"})
	b, err := jsonv2.Marshal(map[string]any{
		"model":    "grok-4.6",
		"stream":   true,
		"messages": msgs,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func cursorAgentRequest(t *testing.T, body string, stream bool) *Request {
	t.Helper()
	return cursorLaneRequest(t, body, stream, map[string]any{
		"machineId": "123e4567-e89b-12d3-a456-426614174000",
	}, "cursor_token_abc")
}

// TestForwardCursor_AgentLaneDuplex drives one AgentService turn: the run
// frame opens the stream, the server's key-value and exec requests are
// acked mid-stream, and the text deltas become OpenAI SSE chunks.
func TestForwardCursor_AgentLaneDuplex(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent.v1.AgentService/Run" {
			t.Errorf("path = %q, want the AgentService Run path", r.URL.Path)
		}
		br := bufio.NewReader(r.Body)
		flags, runFrame := cursorReadConnectFrame(t, br)
		if flags != 0 {
			t.Errorf("run frame flags = %d, want 0", flags)
		}
		if !strings.Contains(string(runFrame), "grok-4.6") {
			t.Error("run frame is missing the model")
		}
		if !strings.Contains(string(runFrame), "final question") {
			t.Error("run frame is missing the current user message")
		}
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(cursorAgentTextFrame("Hel"))
		if flusher != nil {
			flusher.Flush()
		}
		// KvServerMessage get: the lane must ack so the stream proceeds.
		_, _ = w.Write(cursorAgentKVGetFrame(7))
		if flusher != nil {
			flusher.Flush()
		}
		ackFlags, ack := cursorReadConnectFrame(t, br)
		if ackFlags != 0 {
			t.Errorf("kv ack flags = %d, want 0", ackFlags)
		}
		if len(ack) == 0 {
			t.Error("kv ack frame is empty")
		}
		// ExecServerMessage request_context: acked with an empty success.
		_, _ = w.Write(cursorAgentExecContextFrame())
		if flusher != nil {
			flusher.Flush()
		}
		_, execAck := cursorReadConnectFrame(t, br)
		if len(execAck) == 0 {
			t.Error("exec ack frame is empty")
		}
		_, _ = w.Write(cursorAgentTextFrame("lo"))
		if flusher != nil {
			flusher.Flush()
		}
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	t.Cleanup(func() { cursorAgentTargetURL = cursorAgentURL })

	rec := httptest.NewRecorder()
	if err := ForwardCursor(rec, cursorAgentRequest(t, cursorAgentBodyWithMessages(t, 3), true)); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	got := rec.Body.String()
	for _, want := range []string{
		`"content":"Hel"`,
		`"content":"lo"`,
		`"finish_reason":"stop"`,
		`"estimated":true`,
		"data: [DONE]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in stream:\n%s", want, got)
		}
	}
}

// TestForwardCursor_AgentLaneToolCall maps an MCP tool call onto SSE tool
// call chunks and ends the turn with finish_reason tool_calls.
func TestForwardCursor_AgentLaneToolCall(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		br := bufio.NewReader(r.Body)
		cursorReadConnectFrame(t, br)
		_, _ = w.Write(cursorAgentMCPCallFrame("call_77", "get_weather"))
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	t.Cleanup(func() { cursorAgentTargetURL = cursorAgentURL })

	rec := httptest.NewRecorder()
	if err := ForwardCursor(rec, cursorAgentRequest(t, cursorAgentBodyWithMessages(t, 3), true)); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	got := rec.Body.String()
	for _, want := range []string{
		`"id":"call_77"`,
		`"name":"get_weather"`,
		`"finish_reason":"tool_calls"`,
		"data: [DONE]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in stream:\n%s", want, got)
		}
	}
}

// TestForwardCursor_AgentLaneTrailerAuth: a Connect trailer carrying an
// auth error surfaces as 401 so the account rotates instead of an empty
// turn being retried forever.
func TestForwardCursor_AgentLaneTrailerAuth(t *testing.T) {
	fx := loadCursorFixtures(t)
	trailerBody := cursorFixtureB64(t, fx.TrailerAuth)
	framed := append([]byte{cursorFlagTrailer}, trailerBody[1:]...)
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		br := bufio.NewReader(r.Body)
		cursorReadConnectFrame(t, br)
		_, _ = w.Write(framed)
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	t.Cleanup(func() { cursorAgentTargetURL = cursorAgentURL })

	rec := httptest.NewRecorder()
	err := ForwardCursor(rec, cursorAgentRequest(t, cursorAgentBodyWithMessages(t, 3), false))
	var ue *proxy.UpstreamError
	if !errorsAsUpstream(err, &ue) {
		t.Fatalf("error = %v, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "ERROR_NOT_LOGGED_IN") {
		t.Errorf("body = %s, want the trailer message", ue.Body)
	}
}

// TestForwardCursor_AgentLaneEmptyTurnRetry: a long session that streams
// zero deltas retries once with a tail-only frame.
func TestForwardCursor_AgentLaneEmptyTurnRetry(t *testing.T) {
	var firstFrame, retryFrame []byte
	requests := 0
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		br := bufio.NewReader(r.Body)
		_, frame := cursorReadConnectFrame(t, br)
		requests++
		if requests == 1 {
			firstFrame = frame
			// Empty turn: HTTP 200, zero deltas.
			return
		}
		retryFrame = frame
		_, _ = w.Write(cursorAgentTextFrame("recovered"))
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	t.Cleanup(func() { cursorAgentTargetURL = cursorAgentURL })

	rec := httptest.NewRecorder()
	if err := ForwardCursor(rec, cursorAgentRequest(t, cursorAgentBodyWithMessages(t, 90), true)); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	if requests != 2 {
		t.Fatalf("upstream requests = %d, want the initial turn plus one retry", requests)
	}
	if strings.Contains(string(firstFrame), "[9router]") {
		t.Error("the first frame must carry the full history")
	}
	if !strings.Contains(string(retryFrame), "[9router]") {
		t.Error("the retry frame must carry the tail-only note")
	}
	if !strings.Contains(rec.Body.String(), "recovered") {
		t.Errorf("stream = %s, want the recovered answer", rec.Body.String())
	}
}

// TestForwardCursor_AgentLaneNonStream folds the turn into one completion
// with the reasoning captured separately.
func TestForwardCursor_AgentLaneNonStream(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		br := bufio.NewReader(r.Body)
		cursorReadConnectFrame(t, br)
		_, _ = w.Write(cursorAgentThinkingFrame("private reasoning"))
		_, _ = w.Write(cursorAgentTextFrame("visible answer"))
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	t.Cleanup(func() { cursorAgentTargetURL = cursorAgentURL })

	rec := httptest.NewRecorder()
	if err := ForwardCursor(rec, cursorAgentRequest(t, cursorAgentBodyWithMessages(t, 3), false)); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	var out map[string]any
	if err := jsonv2.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON: %v\n%s", err, rec.Body.String())
	}
	choices, _ := out["choices"].([]any)
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg["content"] != "visible answer" {
		t.Errorf("content = %v, want visible answer", msg["content"])
	}
	if msg["reasoning_content"] != "private reasoning" {
		t.Errorf("reasoning_content = %v", msg["reasoning_content"])
	}
}

// TestForwardCursor_AutoModelResolvesFromCatalog: a "default" model id is
// resolved from the live GetUsableModels catalog before the run frame.
func TestForwardCursor_AutoModelResolvesFromCatalog(t *testing.T) {
	var runFrameSeen []byte
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent.v1.AgentService/GetUsableModels":
			// ModelDetails: field 1 {1: id, 4: name}; AvailableModels:
			// field 2 {1: name, 5: supportsAgent}.
			detail := pbStrField(1, "claude-4.5-sonnet")
			detail = append(detail, pbStrField(4, "Claude 4.5 Sonnet")...)
			avail := pbStrField(1, "claude-4.5-sonnet")
			avail = append(avail, pbVarintField(5, 1)...)
			body := pbLenField(1, detail)
			body = append(body, pbLenField(2, avail)...)
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(body)
		case "/agent.v1.AgentService/Run":
			br := bufio.NewReader(r.Body)
			_, frame := cursorReadConnectFrame(t, br)
			runFrameSeen = frame
			_, _ = w.Write(cursorAgentTextFrame("picked"))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	})
	cursorAgentTargetURL = srv.URL + "/agent.v1.AgentService/Run"
	cursorModelsTargetURL = srv.URL + "/agent.v1.AgentService/GetUsableModels"
	t.Cleanup(func() {
		cursorAgentTargetURL = cursorAgentURL
		cursorModelsTargetURL = cursorModelsURL
	})

	body, err := jsonv2.Marshal(map[string]any{
		"model":    "default",
		"stream":   true,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := ForwardCursor(rec, cursorAgentRequest(t, string(body), true)); err != nil {
		t.Fatalf("ForwardCursor: %v", err)
	}
	if !strings.Contains(string(runFrameSeen), "claude-4.5-sonnet") {
		t.Errorf("run frame = %q, want the catalog-resolved model", runFrameSeen)
	}
	if !strings.Contains(rec.Body.String(), "picked") {
		t.Errorf("stream = %s", rec.Body.String())
	}
}

// TestCursorModelsCacheSweepsExpiredOnInsert: inserting a fresh catalog
// sweeps expired per-session keys under the same lock, so cache entries for
// rotated client sessions cannot accumulate for the life of the process
// (issue #2822).
func TestCursorModelsCacheSweepsExpiredOnInsert(t *testing.T) {
	srv := cursorH2Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent.v1.AgentService/GetUsableModels" {
			t.Errorf("path = %q, want GetUsableModels", r.URL.Path)
		}
		// ModelDetails: field 1 {1: id, 4: name}; AvailableModels:
		// field 2 {1: name, 5: supportsAgent}.
		detail := pbStrField(1, "claude-4.5-sonnet")
		detail = append(detail, pbStrField(4, "Claude 4.5 Sonnet")...)
		avail := pbStrField(1, "claude-4.5-sonnet")
		avail = append(avail, pbVarintField(5, 1)...)
		body := pbLenField(1, detail)
		body = append(body, pbLenField(2, avail)...)
		w.Header().Set("Content-Type", "application/proto")
		_, _ = w.Write(body)
	})
	cursorModelsTargetURL = srv.URL + "/agent.v1.AgentService/GetUsableModels"
	t.Cleanup(func() { cursorModelsTargetURL = cursorModelsURL })

	cursorModelsCacheMu.Lock()
	cursorModelsCache = map[string]cursorModelsCacheEntry{
		"expired-session": {expiresAt: cursorLaneTime().Add(-time.Minute), models: []cursorModelEntry{{ID: "stale"}}},
	}
	cursorModelsCacheMu.Unlock()

	headers := http.Header{}
	headers.Set("x-session-id", "fresh-session")
	models, err := cursorFetchUsableModels(context.Background(), srv.Client(), headers)
	if err != nil {
		t.Fatalf("cursorFetchUsableModels: %v", err)
	}
	if len(models) == 0 || models[0].ID != "claude-4.5-sonnet" {
		t.Errorf("models = %v, want the stub catalog", models)
	}
	cursorModelsCacheMu.Lock()
	defer cursorModelsCacheMu.Unlock()
	if len(cursorModelsCache) != 1 {
		t.Errorf("len(cursorModelsCache) = %d, want 1 — the expired entry must be swept on insert", len(cursorModelsCache))
	}
	if _, ok := cursorModelsCache["fresh-session"]; !ok {
		t.Error("fresh entry was not cached")
	}
}
