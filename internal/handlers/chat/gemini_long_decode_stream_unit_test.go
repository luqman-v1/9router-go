package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/providers"
)

// longDecodeOpenAIBody is the request the follower re-sends on every hop.
const longDecodeOpenAIBody = `{"model":"gemini-4-hydrogen-high","messages":[{"role":"user","content":"prove it"}],"max_tokens":262144}`

// relayLongDecodeStream runs one turn through the streaming hop follower against
// a fake upstream: request 1 is the first hop, every later request is a
// continuation hop answered by the next entry of hops. It returns the client's
// SSE events and the wire bodies the upstream received.
func relayLongDecodeStream(t *testing.T, hops [][]string) (events []map[string]any, wire []string) {
	t.Helper()

	var mu sync.Mutex
	var bodies []string
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		n := requests
		requests++
		mu.Unlock()

		if n >= len(hops) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"bad continuation token"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		for _, frame := range hops[n] {
			_, _ = w.Write([]byte("data: " + frame + "\n\n"))
			if ok {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	first, err := http.Post(upstream.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("first hop: %v", err)
	}
	cfg := &providers.ProviderConfig{BaseURL: upstream.URL}
	stream := newLongDecodeStream(context.Background(), upstream.Client(), cfg, "key", "", longDecodeOpenAIBody, "gemini-4-hydrogen-high", "proj", first)
	relayed, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read relayed stream: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	var parsed []map[string]any
	for _, line := range strings.Split(string(relayed), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			t.Fatalf("unmarshal relayed event %q: %v", line, err)
		}
		parsed = append(parsed, event)
	}

	mu.Lock()
	wire = append([]string(nil), bodies...)
	mu.Unlock()
	return parsed, wire
}

// longDecodeEventText joins the text of every candidate part of one event.
func longDecodeEventText(event map[string]any) string {
	var text strings.Builder
	cands, _ := event["candidates"].([]any)
	for _, raw := range cands {
		cand, _ := raw.(map[string]any)
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			if s, ok := part["text"].(string); ok {
				text.WriteString(s)
			}
		}
	}
	return text.String()
}

// longDecodeEventReason returns the first candidate's finishReason.
func longDecodeEventReason(event map[string]any) string {
	cands, _ := event["candidates"].([]any)
	if len(cands) == 0 {
		return ""
	}
	cand, _ := cands[0].(map[string]any)
	reason, _ := cand["finishReason"].(string)
	return reason
}

// longDecodeStreamEvents drives the follower over the unwrapped hops every
// Gemini-shaped upstream sends.
func TestLongDecodeStreamJoinsEveryHop(t *testing.T) {
	hops := [][]string{
		{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part1 "}],"index":0}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part2"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok1"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
		},
		{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part3"}],"index":0}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":1,"totalTokenCount":21}}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"!"}],"index":0},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":7,"totalTokenCount":27}}`,
		},
	}
	events, wire := relayLongDecodeStream(t, hops)

	if len(wire) != 2 {
		t.Fatalf("upstream requests = %d, want 2", len(wire))
	}
	var text strings.Builder
	var reasons []string
	for _, event := range events {
		text.WriteString(longDecodeEventText(event))
		if reason := longDecodeEventReason(event); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if got, want := text.String(), "part1 part2part3!"; got != want {
		t.Errorf("relayed text = %q, want %q", got, want)
	}
	if len(reasons) != 1 || reasons[0] != "STOP" {
		t.Errorf("relayed finish reasons = %v, want [STOP] (the CONTINUATION finish is hidden)", reasons)
	}
	for i, event := range events {
		if strings.Contains(strings.ToLower(mustMarshalJSON(t, event)), "continuationtoken") {
			t.Errorf("event %d still carries continuationToken: %v", i, event)
		}
	}
	// The last frame's usageMetadata is the sum of every hop.
	usage, _ := events[len(events)-1]["usageMetadata"].(map[string]any)
	if usage == nil {
		t.Fatalf("last event carries no usageMetadata: %v", events[len(events)-1])
	}
	for field, want := range map[string]float64{"promptTokenCount": 30, "candidatesTokenCount": 9, "totalTokenCount": 39} {
		if got, _ := usage[field].(float64); got != want {
			t.Errorf("usageMetadata.%s = %v, want %v", field, usage[field], want)
		}
	}
}

// TestLongDecodeStreamWrappedHops: an upstream that wraps every frame in the
// Antigravity envelope is unwrapped for inspection and re-wrapped for the
// client, and the hop token still rides inside request.
func TestLongDecodeStreamWrappedHops(t *testing.T) {
	hops := [][]string{
		{
			`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"part1 "}],"index":0}}]}}`,
			`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"part2"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok1"}]}}`,
		},
		{
			`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"part3"}],"index":0},"finishReason":"STOP"}]}}`,
		},
	}
	events, wire := relayLongDecodeStream(t, hops)

	if len(wire) != 2 {
		t.Fatalf("upstream requests = %d, want 2", len(wire))
	}
	var sent struct {
		Request map[string]any `json:"request"`
	}
	if err := json.Unmarshal([]byte(wire[1]), &sent); err != nil {
		t.Fatalf("unmarshal hop body: %v", err)
	}
	if sent.Request["continuationToken"] != "tok1" {
		t.Errorf("request.continuationToken = %v, want tok1", sent.Request["continuationToken"])
	}

	var text strings.Builder
	var reasons []string
	for _, event := range events {
		resp, ok := event["response"].(map[string]any)
		if !ok {
			t.Fatalf("event is not wrapped: %v", event)
		}
		text.WriteString(longDecodeEventText(resp))
		if reason := longDecodeEventReason(resp); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if got, want := text.String(), "part1 part2part3"; got != want {
		t.Errorf("relayed text = %q, want %q", got, want)
	}
	if len(reasons) != 1 || reasons[0] != "STOP" {
		t.Errorf("relayed finish reasons = %v, want [STOP]", reasons)
	}
}

// TestLongDecodeStreamStopsAtHopCap: an upstream that keeps answering
// CONTINUATION is capped at maxLongDecodeHops requests, and the turn closes as
// a truncated MAX_TOKENS.
func TestLongDecodeStreamStopsAtHopCap(t *testing.T) {
	hops := make([][]string, maxLongDecodeHops+1)
	for i := range hops {
		hops[i] = []string{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"x"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok` + string(rune('a'+i)) + `"}]}`,
		}
	}
	events, wire := relayLongDecodeStream(t, hops)

	if len(wire) != maxLongDecodeHops {
		t.Fatalf("upstream requests = %d, want the cap of %d", len(wire), maxLongDecodeHops)
	}
	last := events[len(events)-1]
	if reason := longDecodeEventReason(last); reason != "MAX_TOKENS" {
		t.Errorf("last finish reason = %q, want MAX_TOKENS (event %v)", reason, last)
	}
	for i, event := range events[:len(events)-1] {
		if reason := longDecodeEventReason(event); reason != "" {
			t.Errorf("event %d finish reason = %q, want none before the truncation", i, reason)
		}
	}
}

// TestLongDecodeStreamDropsMidHopCheckpointTokens: a continuationToken that
// rides without a CONTINUATION finishReason is a mid-hop checkpoint. Its frames
// are already forwarded, so it is stripped from the client's stream and never
// starts a hop.
func TestLongDecodeStreamDropsMidHopCheckpointTokens(t *testing.T) {
	hops := [][]string{
		{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part1 "}],"index":0}}],"usageMetadata":{"totalTokenCount":5}}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part2"}],"index":0},"continuationToken":"checkpoint"}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"!"}],"index":0},"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":9}}`,
		},
	}
	events, wire := relayLongDecodeStream(t, hops)

	if len(wire) != 1 {
		t.Fatalf("upstream requests = %d, want 1 (a checkpoint token starts no hop)", len(wire))
	}
	var text strings.Builder
	var reasons []string
	for _, event := range events {
		text.WriteString(longDecodeEventText(event))
		if reason := longDecodeEventReason(event); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if got, want := text.String(), "part1 part2!"; got != want {
		t.Errorf("relayed text = %q, want %q", got, want)
	}
	if len(reasons) != 1 || reasons[0] != "STOP" {
		t.Errorf("relayed finish reasons = %v, want [STOP]", reasons)
	}
	for i, event := range events {
		if strings.Contains(strings.ToLower(mustMarshalJSON(t, event)), "continuationtoken") {
			t.Errorf("event %d still carries the checkpoint token: %v", i, event)
		}
	}
}

// TestLongDecodeStreamHopFailureTruncates: a hop that fails closes the turn as
// MAX_TOKENS carrying the usage summed so far.
func TestLongDecodeStreamHopFailureTruncates(t *testing.T) {
	hops := [][]string{
		{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part1 "}],"index":0}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"part2"}],"index":0},"finishReason":"CONTINUATION","continuationToken":"tok1"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`,
		},
		// The second request is answered with a 400 by the fake.
	}
	events, wire := relayLongDecodeStream(t, hops)

	if len(wire) != 2 {
		t.Fatalf("upstream requests = %d, want 2 (one hop plus the failed one)", len(wire))
	}
	var text strings.Builder
	for _, event := range events {
		text.WriteString(longDecodeEventText(event))
	}
	if got, want := text.String(), "part1 part2"; got != want {
		t.Errorf("relayed text = %q, want %q", got, want)
	}
	last := events[len(events)-1]
	if reason := longDecodeEventReason(last); reason != "MAX_TOKENS" {
		t.Errorf("last finish reason = %q, want MAX_TOKENS", reason)
	}
	usage, _ := last["usageMetadata"].(map[string]any)
	if usage == nil {
		t.Fatalf("truncated event carries no usageMetadata: %v", last)
	}
	if got, _ := usage["totalTokenCount"].(float64); int(got) != 12 {
		t.Errorf("usageMetadata.totalTokenCount = %v, want the 12 tokens of the hop that answered", usage["totalTokenCount"])
	}
}

// mustMarshalJSON renders a value for a substring assertion.
func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
}
