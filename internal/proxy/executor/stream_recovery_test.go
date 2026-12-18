package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/providers"
)

// The #2713 transparent stream-recovery tests drive ForwardOpenAI only, so
// the same files compile and fail behaviourally on a tree without the
// feature: the env switches below are inert strings there, the stream is
// relayed once, and the assertions on the retry/continuation wire fail.

// chatSSEFrames renders chat-completions delta frames as one SSE body.
func chatSSEFrames(frames ...string) string {
	var b strings.Builder
	for _, f := range frames {
		b.WriteString("data: ")
		b.WriteString(f)
		b.WriteString("\n\n")
	}
	return b.String()
}

func chatDelta(content string) string {
	return `{"choices":[{"index":0,"delta":{"content":"` + content + `"}}]}`
}

func chatFinish(reason string) string {
	return `{"choices":[{"index":0,"delta":{},"finish_reason":"` + reason + `"}]}`
}

func chatUsage(prompt, completion int) string {
	return `{"choices":[],"usage":{"prompt_tokens":` + strconv.Itoa(prompt) + `,"completion_tokens":` + strconv.Itoa(completion) + `,"total_tokens":` + strconv.Itoa(prompt+completion) + `}}`
}

func recoveryRequest(t *testing.T, srv *httptest.Server, body string) *Request {
	t.Helper()
	return &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		APIKey:   "k",
		Body:     []byte(body),
		IsStream: true,
	}
}

const streamRecoveryRequestBody = `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true}`

// TestForwardOpenAI_StreamRecoveryRetriesTruncationBeforeFirstByte: with the
// holdback on, an upstream that closes before any byte reached the client is
// retried invisibly — the client sees only the second attempt's stream, with
// its real terminal and exactly one [DONE].
func TestForwardOpenAI_StreamRecoveryRetriesTruncationBeforeFirstByte(t *testing.T) {
	t.Setenv("STREAM_RECOVERY_ENABLED", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if hits.Add(1) == 1 {
			// Truncation: one partial frame, then the connection closes
			// with no finish_reason and no [DONE].
			_, _ = w.Write([]byte(chatSSEFrames(chatDelta("par"))))
			return
		}
		_, _ = w.Write([]byte(chatSSEFrames(
			chatDelta("partial but recovered"),
			chatFinish("stop"),
			"[DONE]",
		)))
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := ForwardOpenAI(rec, recoveryRequest(t, srv, streamRecoveryRequestBody)); err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	body := rec.Body.String()
	if got := hits.Load(); got != 2 {
		t.Errorf("upstream hits = %d, want 2 (one invisible retry before commit)", got)
	}
	if !strings.Contains(body, "recovered") {
		t.Errorf("second attempt's text missing from relay:\n%s", body)
	}
	if strings.Contains(body, `"content":"par"`) {
		t.Errorf("first attempt's held bytes leaked to the client:\n%s", body)
	}
	if strings.Contains(body, "network_error") {
		t.Errorf("a retried truncation surfaced as a network_error terminal:\n%s", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Errorf("want exactly one [DONE], got:\n%s", body)
	}
}

// TestForwardOpenAI_StreamRecoveryNeverRetriesAfterCommit: once the byte cap
// committed the holdback, a truncation keeps today's behaviour — the bytes
// already delivered stand, the failure is reported in-band, and no upstream
// request is spent.
func TestForwardOpenAI_StreamRecoveryNeverRetriesAfterCommit(t *testing.T) {
	t.Setenv("STREAM_RECOVERY_ENABLED", "1")
	var hits atomic.Int32
	filler := strings.Repeat("x", 70*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		hits.Add(1)
		_, _ = w.Write([]byte(chatSSEFrames(chatDelta(filler))))
		// Close mid-turn: no finish_reason, no [DONE].
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := ForwardOpenAI(rec, recoveryRequest(t, srv, streamRecoveryRequestBody)); err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	body := rec.Body.String()
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d, want 1 (post-commit truncation is never retried)", got)
	}
	if !strings.Contains(body, "network_error") {
		t.Errorf("a post-commit truncation must close with the network_error terminal:\n%s", body[:min(len(body), 400)])
	}
}

// TestForwardOpenAI_LengthContinuationExtendsLengthStop: a genuine
// finish_reason length after delivered text is held, ONE continuation request
// goes to the same upstream prefilled with the delivered text, and the client
// sees the suffix, a single terminal, a single [DONE], and usage summing both
// runs.
func TestForwardOpenAI_LengthContinuationExtendsLengthStop(t *testing.T) {
	t.Setenv("STREAM_LENGTH_CONTINUATION_ENABLED", "1")
	var hits atomic.Int32
	var mu sync.Mutex
	var continuationBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 2 {
			var payload struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
				MaxTokens *int `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			last := payload.Messages[len(payload.Messages)-1]
			mu.Lock()
			continuationBody = last.Role + "|" + last.Content + "|max_tokens=" + itoa(*payload.MaxTokens)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if n == 1 {
			_, _ = w.Write([]byte(chatSSEFrames(
				chatDelta("The quick brown fox"),
				chatFinish("length"),
				chatUsage(10, 3),
				"data: [DONE]",
			)))
			return
		}
		// The continuation echoes the delivered tail (overlap >= the seam
		// minimum) and then continues.
		_, _ = w.Write([]byte(chatSSEFrames(
			chatDelta("quick brown fox jumps"),
			chatFinish("stop"),
			chatUsage(10, 7),
			"data: [DONE]",
		)))
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := ForwardOpenAI(rec, recoveryRequest(t, srv, streamRecoveryRequestBody)); err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	body := rec.Body.String()
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream hits = %d, want 2 (original + one bounded continuation)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(continuationBody, "assistant|The quick brown fox|") {
		t.Errorf("continuation request missing the assistant prefill: %q", continuationBody)
	}
	if !strings.Contains(continuationBody, "max_tokens=2048") {
		t.Errorf("continuation request missing the bounded extra-token cap: %q", continuationBody)
	}
	if !strings.Contains(body, "jumps") {
		t.Errorf("continuation suffix missing from the relay:\n%s", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Errorf("want exactly one [DONE], got:\n%s", body)
	}
	if strings.Count(body, `"finish_reason"`) != 1 {
		t.Errorf("want exactly one terminal, got:\n%s", body)
	}
	if strings.Contains(body, `"finish_reason":"length"`) {
		t.Errorf("the held length terminal leaked to the client:\n%s", body)
	}
	if !strings.Contains(body, `"completion_tokens":10`) || !strings.Contains(body, `"prompt_tokens":20`) {
		t.Errorf("usage must sum both runs, got:\n%s", body)
	}
}

// TestForwardOpenAI_LengthContinuationSkipsWhenClientLimitSpent: a limit the
// client set itself is never extended — when its own max_tokens is already
// spent, the original frames go out unchanged and no extra request is spent.
func TestForwardOpenAI_LengthContinuationSkipsWhenClientLimitSpent(t *testing.T) {
	t.Setenv("STREAM_LENGTH_CONTINUATION_ENABLED", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		hits.Add(1)
		_, _ = w.Write([]byte(chatSSEFrames(
			chatDelta("short"),
			chatFinish("length"),
			chatUsage(10, 3),
			"data: [DONE]",
		)))
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"max_tokens":3}`
	if err := ForwardOpenAI(rec, recoveryRequest(t, srv, body)); err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d, want 1 (client limit spent: no extension)", got)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"finish_reason":"length"`) {
		t.Errorf("the original frames must go out unchanged:\n%s", out)
	}
}

// TestForwardOpenAI_LengthContinuationFallsBackOnToolCall: a turn that used
// tools is never continued — the original frames go out unchanged.
func TestForwardOpenAI_LengthContinuationFallsBackOnToolCall(t *testing.T) {
	t.Setenv("STREAM_LENGTH_CONTINUATION_ENABLED", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		hits.Add(1)
		_, _ = w.Write([]byte(chatSSEFrames(
			chatDelta("calling"),
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{}"}}]}}]}`,
			chatFinish("length"),
			chatUsage(10, 3),
			"data: [DONE]",
		)))
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	if err := ForwardOpenAI(rec, recoveryRequest(t, srv, streamRecoveryRequestBody)); err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream hits = %d, want 1 (tool use is never continued)", got)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"finish_reason":"length"`) || !strings.Contains(out, "tool_calls") {
		t.Errorf("the original frames must go out unchanged:\n%s", out)
	}
}
