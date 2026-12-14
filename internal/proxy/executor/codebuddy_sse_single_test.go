package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// The upstream normalizer (decolua/9router 84fac8ce, open-sse/utils/
// codebuddyStream.js) guarantees the CodeBuddy lane emits downstream exactly
// one well-formed chat.completion SSE sequence — or a typed upstream error —
// even when the upstream frames are malformed or partial. These tests drive
// ForwardCodebuddyCN's stream path with a fake upstream, so what is asserted
// is what the client receives on the wire.

type cbSSEChunk struct {
	Choices []struct {
		Index        int     `json:"index"`
		Delta        any     `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage  any    `json:"usage"`
	Error  any    `json:"error"`
	Type   string `json:"type"`
	Object string `json:"object"`
}

// runCodebuddyStream feeds parts to the fake upstream (each flushed
// separately, so the relay sees the same split frames a real CodeBuddy
// stream produces) and returns the downstream body.
func runCodebuddyStream(t *testing.T, parts ...string) (string, error) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "999") // upstream lies; the relay must not forward it
		w.WriteHeader(http.StatusOK)
		for _, part := range parts {
			_, _ = w.Write([]byte(part))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	defer ts.Close()

	cfg := &providers.ProviderConfig{BaseURL: ts.URL}
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   ts.Client(),
		Config:   cfg,
		APIKey:   "test-token",
		IsStream: true,
		Body:     []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"ping"}]}`),
	}
	err := ForwardCodebuddyCN(rec, req)
	return rec.Body.String(), err
}

// cbDataPayloads returns every `data:` payload on the downstream wire, plus
// the number of [DONE] sentinel lines.
func cbDataPayloads(t *testing.T, out string) (payloads []string, doneCount int) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(trimmed[len("data:"):])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			doneCount++
			continue
		}
		payloads = append(payloads, payload)
	}
	return payloads, doneCount
}

// cbParsePayloads asserts every relayed data payload is valid JSON: a
// malformed frame on the downstream wire is exactly the defect this suite
// pins. Returns the parsed chunks.
func cbParsePayloads(t *testing.T, payloads []string) []cbSSEChunk {
	t.Helper()
	var chunks []cbSSEChunk
	for _, p := range payloads {
		var c cbSSEChunk
		if err := json.Unmarshal([]byte(p), &c); err != nil {
			t.Errorf("malformed downstream data frame: %q (%v)", p, err)
			continue
		}
		chunks = append(chunks, c)
	}
	return chunks
}

func cbFrame(delta string, finish string) string {
	fr := "null"
	if finish != "" {
		fr = `"` + finish + `"`
	}
	return fmt.Sprintf(`data: {"id":"chatcmpl-test","model":"glm-5.2","created":1,`+
		`"choices":[{"index":0,"delta":%s,"finish_reason":%s}]}%s`, delta, fr, "\n\n")
}

func cbFinishReasons(t *testing.T, chunks []cbSSEChunk) []*string {
	t.Helper()
	var frs []*string
	for _, c := range chunks {
		for _, ch := range c.Choices {
			frs = append(frs, ch.FinishReason)
		}
	}
	return frs
}

// Case 1 (upstream "emits one terminal reason and sentinel even if DONE is
// duplicated or split"): an empty finish_reason must read as null, the
// terminal must exist exactly once, the sentinel exactly once — a split and
// a duplicated [DONE] must not produce either two sentinels or a truncated
// partial line downstream.
func TestForwardCodebuddyCN_StreamSingleValidCompletion(t *testing.T) {
	out, err := runCodebuddyStream(t,
		cbFrame(`{"content":"hello"}`, ""),
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":2}}\n\n",
		"data: [DO", // split sentinel
		"NE]\n\n",
		"data: [DONE]\n\n", // duplicate sentinel
	)
	if err != nil {
		t.Fatalf("ForwardCodebuddyCN: %v", err)
	}
	if got := strings.Count(out, "[DONE]"); got != 1 {
		t.Fatalf("downstream [DONE] count = %d, want 1; body:\n%s", got, out)
	}
	payloads, _ := cbDataPayloads(t, out)
	chunks := cbParsePayloads(t, payloads)
	if len(chunks) == 0 {
		t.Fatalf("no completion chunks downstream; body:\n%s", out)
	}
	frs := cbFinishReasons(t, chunks)
	if len(frs) == 0 {
		t.Fatal("no choices reached the client")
	}
	// The padding frame's finish_reason must arrive as JSON null, never "".
	if frs[0] != nil {
		t.Errorf("first frame finish_reason = %q, want null", *frs[0])
	}
	for i, fr := range frs {
		if fr != nil && *fr == "" {
			t.Errorf("chunk %d carries the out-of-schema finish_reason \"\"", i)
		}
	}
	terminal := 0
	var last *string
	for _, fr := range frs {
		if fr != nil {
			terminal++
			last = fr
		}
	}
	if terminal != 1 {
		t.Fatalf("terminal finish_reason count = %d, want 1; reasons: %v", terminal, frs)
	}
	if last == nil || *last != "stop" {
		t.Errorf("terminal finish_reason = %v, want stop", last)
	}
	// Every data payload must be JSON or the sentinel — a split "data: [DO"
	// leaking through reads as a malformed frame.
	if !strings.Contains(out, `"usage"`) {
		t.Errorf("usage frame lost downstream; body:\n%s", out)
	}
}

// Case 2 (upstream "retains an upstream length finish when followed by an
// empty delta"): a real terminal reason must survive, and the trailing
// empty-delta padding must not reopen the turn or add a second terminal.
func TestForwardCodebuddyCN_StreamRetainsLengthFinish(t *testing.T) {
	out, err := runCodebuddyStream(t,
		cbFrame(`{"content":"partial"}`, ""),
		cbFrame(`{}`, "length"),
		cbFrame(`{}`, ""),
		"data: [DONE]\n\n",
	)
	if err != nil {
		t.Fatalf("ForwardCodebuddyCN: %v", err)
	}
	payloads, doneCount := cbDataPayloads(t, out)
	if doneCount != 1 {
		t.Fatalf("[DONE] count = %d, want 1; body:\n%s", doneCount, out)
	}
	chunks := cbParsePayloads(t, payloads)
	var frs []string
	for _, fr := range cbFinishReasons(t, chunks) {
		if fr == nil {
			frs = append(frs, "<nil>")
		} else {
			frs = append(frs, *fr)
		}
	}
	want := []string{"<nil>", "length", "<nil>"}
	if len(frs) != len(want) {
		t.Fatalf("finish_reason sequence = %v, want %v; body:\n%s", frs, want, out)
	}
	for i := range want {
		if frs[i] != want[i] {
			t.Fatalf("finish_reason sequence = %v, want %v", frs, want)
		}
	}
}

// Case 3 (upstream "uses tool_calls for a cleanly terminated tool turn").
func TestForwardCodebuddyCN_StreamToolCallsFinish(t *testing.T) {
	out, err := runCodebuddyStream(t,
		cbFrame(`{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"f","arguments":""}}]}`, ""),
		"data: [DONE]\n\n",
	)
	if err != nil {
		t.Fatalf("ForwardCodebuddyCN: %v", err)
	}
	payloads, doneCount := cbDataPayloads(t, out)
	if doneCount != 1 {
		t.Fatalf("[DONE] count = %d, want 1; body:\n%s", doneCount, out)
	}
	chunks := cbParsePayloads(t, payloads)
	frs := cbFinishReasons(t, chunks)
	terminal := 0
	var last *string
	for _, fr := range frs {
		if fr != nil {
			terminal++
			last = fr
		}
	}
	if terminal != 1 || last == nil || *last != "tool_calls" {
		t.Fatalf("terminal finish_reasons = %v, want exactly one \"tool_calls\"; body:\n%s", frs, out)
	}
}

// Case 4 (upstream "does not invent a successful finish when an upstream
// error interrupts the turn"): an in-band error chunk followed by [DONE]
// must close the turn with a typed upstream error — never a fabricated
// finish_reason.
func TestForwardCodebuddyCN_StreamErrorNoInventedFinish(t *testing.T) {
	out, err := runCodebuddyStream(t,
		cbFrame(`{"content":"partial"}`, ""),
		"data: {\"error\":{\"message\":\"upstream failed\"}}\n\n",
		"data: [DONE]\n\n",
	)
	if err == nil {
		t.Fatalf("error-only stream must fail the turn; body:\n%s", out)
	}
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("error = %T (%v), want *proxy.UpstreamError", err, err)
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		// A real (non-null, non-network_error) finish_reason beside an
		// upstream error is a fabricated successful close. The padding
		// frames' JSON null is legitimate.
		if strings.Contains(trimmed, `"finish_reason":"stop"`) || strings.Contains(trimmed, `"finish_reason": "stop"`) {
			t.Errorf("fabricated finish_reason beside an upstream error: %s", trimmed)
		}
	}
	if !strings.Contains(out, `"error"`) {
		t.Errorf("downstream carries no typed error frame; body:\n%s", out)
	}
	payloads, doneCount := cbDataPayloads(t, out)
	if doneCount != 1 {
		t.Errorf("[DONE] count = %d, want 1; body:\n%s", doneCount, out)
	}
	if len(payloads) == 0 {
		t.Errorf("no data frames downstream; body:\n%s", out)
	}
}

// Case 5 (the normalizer's `chunk?.type === "error"` guard): an error event
// that carries `type: "error"` instead of an `error` object must also fail
// the turn instead of gaining a fabricated successful finish.
func TestForwardCodebuddyCN_StreamTypeErrorNoInventedFinish(t *testing.T) {
	out, err := runCodebuddyStream(t,
		cbFrame(`{"content":"partial"}`, ""),
		"data: {\"type\":\"error\",\"code\":500,\"message\":\"upstream failed\"}\n\n",
		"data: [DONE]\n\n",
	)
	if err == nil {
		t.Fatalf("type:error stream must fail the turn; body:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, `"finish_reason":"stop"`) {
			t.Errorf("fabricated successful finish beside a type:error frame: %s", trimmed)
		}
	}
}
