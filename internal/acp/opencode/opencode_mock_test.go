package opencode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// newToolMock starts an upstream that asks for the client's tool when the
// request advertises tools, and answers with plain text otherwise. It returns
// the upstream's base URL.
//
// The upstream is what makes the tool call deterministic: the model is asked
// for a tool call, so the agent reaches for the tool the gateway published.
// OpenCode also makes an auxiliary request (a title) that carries no tools;
// that one is answered with text so it does not consume the tool request.
func newToolMock(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if requestHasTools(r) {
			writeChunk(w, `{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"router_client_tools_lookup_weather","arguments":"{\"city\":\"Paris\"}"}}]}`, "tool_calls")
			return
		}
		writeChunk(w, `{"role":"assistant","content":"done"}`, "stop")
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// requestHasTools reports whether the request offers any tool to the model.
func requestHasTools(r *http.Request) bool {
	var body struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return false
	}
	return len(body.Tools) > 0
}

// writeChunk writes one OpenAI chat completion chunk as an SSE frame.
func writeChunk(w http.ResponseWriter, delta, finish string) {
	frame := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"mock","choices":[{"index":0,"delta":` +
		delta + `,"finish_reason":"` + finish + `"}]}`
	_, _ = w.Write([]byte("data: " + frame + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}
