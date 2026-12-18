package executor

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
)

type seenWorkBuddy struct {
	body map[string]any
	head http.Header
}

func exerciseWorkBuddyWire(t *testing.T, body string, streaming bool) (seenWorkBuddy, *httptest.ResponseRecorder, error) {
	t.Helper()
	var seen seenWorkBuddy
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.UnmarshalRead(r.Body, &seen.body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		seen.head = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := &providers.ProviderConfig{BaseURL: server.URL + "/v2/chat/completions", StaticHeaders: map[string]string{"X-Test-Channel": "WorkBuddy"}}
	req := &Request{Ctx: t.Context(), Client: server.Client(), Config: cfg, Body: []byte(body), IsStream: streaming}
	w := httptest.NewRecorder()
	err := ForwardWorkBuddy(w, req)
	return seen, w, err
}

func TestWorkBuddyBoundary_StreamingPayloadAlwaysTrue(t *testing.T) {
	for _, stream := range []string{"false", "true"} {
		seen, _, err := exerciseWorkBuddyWire(t, `{"model":"test","stream":`+stream+`,"messages":[{"role":"user","content":"hello"}]}`, false)
		if err != nil {
			t.Fatalf("stream=%s: %v", stream, err)
		}
		if seen.body["stream"] != true {
			t.Errorf("upstream stream=%v from client stream=%s; must be true", seen.body["stream"], stream)
		}
		if seen.head.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept=%q; read body only while streaming", seen.head.Get("Accept"))
		}
	}
}

func TestWorkBuddyBoundary_PreservesIDsAndDirectCallFrame(t *testing.T) {
	for _, clientStream := range []bool{false, true} {
		seen, _, err := exerciseWorkBuddyWire(t, `{"model":"test","stream":true,"messages":[{"role":"user","content":"own account"}]}`, clientStream)
		if err != nil {
			t.Fatal(err)
		}
		message := seen.head.Get("X-Conversation-Message-ID")
		if len(message) != 32 || len(seen.head.Get("X-Request-ID")) != 32 || message != seen.head.Get("X-Request-ID") {
			t.Errorf("request/message IDs must be matching fresh 32-char IDs, got request=%q message=%q", seen.head.Get("X-Request-ID"), message)
		}
		turn := seen.head.Get("X-Conversation-Request-ID")
		if len(turn) != 32 || turn == message {
			t.Errorf("turn ID must not alias message ID, got turn=%q message=%q", turn, message)
		}
		if seen.head.Get("X-Conversation-ID") == "" || seen.head.Get("X-Agent-Type") != "" || seen.head.Get("X-Parent-Conversation-ID") != "" || seen.head.Get("X-Root-Request-ID") != "" {
			t.Error("direct API call needs conversation ID, without IDE-only frame headers")
		}
	}
}
