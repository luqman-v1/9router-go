package chat

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
)

// longDecodeSSEFrames are the SSE frames of one hop of a Hydrogen long-decode
// answer: the first hop ends with finishReason CONTINUATION and a
// continuationToken, the last hop answers STOP.
var longDecodeSSEFrames = [][]string{
	{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"part1 "}],"index":0}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"part2"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok1"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
	},
	{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"part3"}],"index":0}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"part4"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok2"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
	},
	{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"part5"}],"index":0}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"!"}],"index":0},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
	},
}

// writeLongDecodeSSE answers one hop of the long-decode fake upstream.
func writeLongDecodeSSE(w http.ResponseWriter, frames []string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	for _, frame := range frames {
		_, _ = w.Write([]byte("data: " + frame + "\n\n"))
		flusher.Flush()
	}
}

// longDecodeStreamRecorder captures every wire body the fake upstream receives
// and answers request n with hop n's frames. failAt names a request index that
// answers 400 instead — the failing continuation hop.
type longDecodeStreamRecorder struct {
	mu     sync.Mutex
	bodies []string
	hops   int
	failAt int
}

func (rec *longDecodeStreamRecorder) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rec.mu.Lock()
	rec.bodies = append(rec.bodies, string(body))
	n := rec.hops
	rec.hops++
	failAt := rec.failAt
	rec.mu.Unlock()

	if failAt > 0 && n == failAt {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"bad continuation token"}}`))
		return
	}
	writeLongDecodeSSE(w, longDecodeSSEFrames[n])
}

// collectSSEFrames splits a client SSE body into its data payloads.
func collectSSEFrames(body string) []string {
	var frames []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") || strings.TrimSpace(strings.TrimPrefix(line, "data: ")) == "[DONE]" {
			continue
		}
		frames = append(frames, strings.TrimPrefix(line, "data: "))
	}
	return frames
}

// longDecodeStreamText joins the content deltas of the client's SSE frames.
func longDecodeStreamText(frames []string) string {
	var text strings.Builder
	for _, frame := range frames {
		var parsed struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(frame), &parsed); err != nil {
			continue
		}
		for _, c := range parsed.Choices {
			text.WriteString(c.Delta.Content)
		}
	}
	return text.String()
}

// longDecodeStreamFinishReasons collects the finish reasons the client saw.
func longDecodeStreamFinishReasons(frames []string) []string {
	var reasons []string
	for _, frame := range frames {
		var parsed struct {
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(frame), &parsed); err != nil {
			continue
		}
		for _, c := range parsed.Choices {
			if c.FinishReason != nil && *c.FinishReason != "" {
				reasons = append(reasons, *c.FinishReason)
			}
		}
	}
	return reasons
}

// longDecodeStreamUsage returns the usage of the last frame that carries one.
func longDecodeStreamUsage(frames []string) map[string]any {
	var usage map[string]any
	for _, frame := range frames {
		var parsed struct {
			Usage map[string]any `json:"usage"`
		}
		if err := json.Unmarshal([]byte(frame), &parsed); err != nil {
			continue
		}
		if len(parsed.Usage) > 0 {
			usage = parsed.Usage
		}
	}
	return usage
}

// runLongDecodeStream drives one streaming request through the full chat
// handler against the fake upstream and returns the client's SSE frames.
func runLongDecodeStream(t *testing.T, rec *longDecodeStreamRecorder, upstreamURL, maxTokens string) []string {
	t.Helper()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	agData, _ := json.Marshal(map[string]any{
		"apiKey":      "test-ag-hydrogen-stream",
		"accessToken": "test-ag-hydrogen-stream",
		"baseUrl":     upstreamURL,
		"projectId":   "test-proj-hydrogen",
		"providerSpecificData": map[string]any{
			"projectId": "test-proj-hydrogen",
		},
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ag-hydrogen-stream', 'antigravity', 'oauth', 'AG Hydrogen Stream', 1, 1, ?, '2026-09-03T00:00:00Z', '2026-09-03T00:00:00Z')`, string(agData)); err != nil {
		t.Fatalf("seed antigravity: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	reqBody := `{
		"model": "antigravity/gemini-4-hydrogen-high",
		"messages": [{"role": "user", "content": "prove it"}],
		"stream": true,
		"max_tokens": ` + maxTokens + `
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()

	handler.HandleChatCompletions(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	return collectSSEFrames(rec2.Body.String())
}

// TestE2E_GeminiHydrogen_LongDecodeStreamHops: a streamed Hydrogen answer that
// still holds budget ends hop 1 with finishReason CONTINUATION and a
// continuationToken. The gateway must re-send the identical request with the
// token inside the Antigravity envelope, join every hop's parts into one turn,
// hide the intermediate finish, and report the summed usage.
func TestE2E_GeminiHydrogen_LongDecodeStreamHops(t *testing.T) {
	rec := &longDecodeStreamRecorder{}
	upstream := httptest.NewServer(http.HandlerFunc(rec.serve))
	defer upstream.Close()

	frames := runLongDecodeStream(t, rec, upstream.URL, "262144")

	if got, want := longDecodeStreamText(frames), "part1 part2part3part4part5!"; got != want {
		t.Errorf("streamed text = %q, want %q (frames: %v)", got, want, frames)
	}
	if got := longDecodeStreamFinishReasons(frames); len(got) != 1 || got[0] != "stop" {
		t.Errorf("client finish reasons = %v, want [stop]", got)
	}

	rec.mu.Lock()
	wire := append([]string(nil), rec.bodies...)
	rec.mu.Unlock()
	if len(wire) != len(longDecodeSSEFrames) {
		t.Fatalf("upstream requests = %d, want %d (bodies: %v)", len(wire), len(longDecodeSSEFrames), wire)
	}
	wantTokens := []string{"", "tok1", "tok2"}
	firstModel := ""
	for i, body := range wire {
		var hop struct {
			Model   string `json:"model"`
			Request struct {
				ContinuationToken string `json:"continuationToken"`
			} `json:"request"`
		}
		if err := json.Unmarshal([]byte(body), &hop); err != nil {
			t.Fatalf("unmarshal hop %d body: %v", i+1, err)
		}
		if hop.Request.ContinuationToken != wantTokens[i] {
			t.Errorf("hop %d continuationToken = %q, want %q", i+1, hop.Request.ContinuationToken, wantTokens[i])
		}
		if i == 0 {
			firstModel = hop.Model
			continue
		}
		if hop.Model != firstModel {
			t.Errorf("hop %d model = %q, want the identical request's %q", i+1, hop.Model, firstModel)
		}
	}

	// Every hop's usage is summed into the client's final frame.
	usage := longDecodeStreamUsage(frames)
	if usage == nil {
		t.Fatalf("no usage frame in the client stream (frames: %v)", frames)
	}
	// Three hops of 2 output tokens each and 10 prompt tokens per hop.
	if ct, _ := usage["completion_tokens"].(float64); int(ct) != 6 {
		t.Errorf("completion_tokens = %v, want the 6 tokens of all three hops", usage["completion_tokens"])
	}
	if pt, _ := usage["prompt_tokens"].(float64); int(pt) != 30 {
		t.Errorf("prompt_tokens = %v, want 30 (10 per hop)", usage["prompt_tokens"])
	}
}

// TestE2E_GeminiHydrogen_LongDecodeStreamHopFails: when a continuation hop fails
// the turn ends truncated — the client keeps the parts of the hops that
// answered, the token never reaches the client, and the finish becomes
// MAX_TOKENS instead of a silent stop.
func TestE2E_GeminiHydrogen_LongDecodeStreamHopFails(t *testing.T) {
	rec := &longDecodeStreamRecorder{failAt: 2}
	upstream := httptest.NewServer(http.HandlerFunc(rec.serve))
	defer upstream.Close()

	frames := runLongDecodeStream(t, rec, upstream.URL, "262144")

	// Two hops answered; the third request is the one that failed.
	rec.mu.Lock()
	requests := rec.hops
	rec.mu.Unlock()
	if requests != 3 {
		t.Errorf("upstream requests = %d, want 3 (two hops plus the failed one)", requests)
	}
	if got, want := longDecodeStreamText(frames), "part1 part2part3part4"; got != want {
		t.Errorf("streamed text = %q, want %q (frames: %v)", got, want, frames)
	}
	if got := longDecodeStreamFinishReasons(frames); len(got) != 1 || got[0] != "length" {
		t.Errorf("client finish reasons = %v, want [length] (MAX_TOKENS)", got)
	}
	if strings.Contains(strings.Join(frames, "\n"), "continuationToken") {
		t.Errorf("continuationToken must not reach the client: %v", frames)
	}
}

// TestE2E_GeminiHydrogen_ShortStreamUntouched: a Hydrogen request that asks for
// no more than one hop's output is relayed unchanged — no second request goes
// upstream even though the answer ends CONTINUATION, and the client sees the
// truncated stop that exists before this change.
func TestE2E_GeminiHydrogen_ShortStreamUntouched(t *testing.T) {
	rec := &longDecodeStreamRecorder{}
	upstream := httptest.NewServer(http.HandlerFunc(rec.serve))
	defer upstream.Close()

	frames := runLongDecodeStream(t, rec, upstream.URL, "8192")

	rec.mu.Lock()
	requests := rec.hops
	rec.mu.Unlock()
	if requests != 1 {
		t.Errorf("upstream requests = %d, want 1 (a short request needs no hop)", requests)
	}
	if got, want := longDecodeStreamText(frames), "part1 part2"; got != want {
		t.Errorf("streamed text = %q, want %q (frames: %v)", got, want, frames)
	}
	if got := longDecodeStreamFinishReasons(frames); len(got) != 1 || got[0] != "stop" {
		t.Errorf("client finish reasons = %v, want [stop]", got)
	}
}
