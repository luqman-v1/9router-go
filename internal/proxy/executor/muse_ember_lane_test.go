package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/providers"
)

// museEmberToolHistory is the second-turn request an agent client sends
// after executing the model's first tool call: an assistant tool_calls
// turn plus its tool result. On the chat lane the inference gate's
// adapter mints a function_call_output with no valid output for that
// result and answers 400 validation_error (input/N/output), so the
// client completes exactly one turn and never continues. Muse Ember's
// roster entry lists Responses as its only API, so the history must
// travel there instead, where the converter emits a plain string output
// (the subq-savant shape, #2075).
const museEmberToolHistory = `{
	"model":"oc/muse-ember-1.1-free",
	"stream":false,
	"messages":[
		{"role":"system","content":"You are a coding assistant."},
		{"role":"user","content":"cek cuaca jakarta"},
		{"role":"assistant","content":"","tool_calls":[
			{"id":"call_e1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Jakarta\"}"}}
		]},
		{"role":"tool","tool_call_id":"call_e1","content":"sunny, 31C"}
	],
	"tools":[{"type":"function","function":{"name":"get_weather","description":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]
}`

// assertMuseEmberResponsesBody checks the wire body is Responses-shaped
// and the tool result carries its text in output (the field the gate
// validates).
func assertMuseEmberResponsesBody(t *testing.T, body []byte) {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	if _, leaked := parsed["messages"]; leaked {
		t.Fatalf("chat messages leaked to the responses endpoint: %s", body)
	}
	if parsed["model"] != "muse-ember-1.1-free" {
		t.Errorf("model = %v, want the bare catalog id", parsed["model"])
	}
	items, _ := parsed["input"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected a non-empty input array, got: %s", body)
	}
	var sawCall, sawOutput bool
	for i, raw := range items {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "function_call":
			if item["call_id"] == "call_e1" {
				sawCall = true
			}
		case "function_call_output":
			text, ok := item["output"].(string)
			if !ok {
				t.Fatalf("input[%d] output is %T, want string: %s", i, item["output"], body)
			}
			if item["call_id"] == "call_e1" && text == "sunny, 31C" {
				sawOutput = true
			}
		}
	}
	if !sawCall {
		t.Errorf("missing function_call call_e1 in %s", body)
	}
	if !sawOutput {
		t.Errorf("missing function_call_output for call_e1 with the tool result text in %s", body)
	}
}

func TestForwardOpencode_MuseEmberToolHistoryUsesResponses(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responsesEventStream("done")))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"}
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        cfg,
		APIKey:        "",
		Body:          []byte(museEmberToolHistory),
		IsStream:      false,
		TranslateResp: false,
	}
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasSuffix(gotPath, "/responses") {
		t.Fatalf("muse-ember must travel the responses lane, got path %q", gotPath)
	}
	assertMuseEmberResponsesBody(t, gotBody)
}

func TestForwardOpencodeGoFree_MuseEmberUsesResponses(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responsesEventStream("done")))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL + "/zen/go/v1/chat/completions"}
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        cfg,
		APIKey:        "",
		Body:          []byte(strings.Replace(museEmberToolHistory, "oc/muse-ember-1.1-free", "ocg/muse-ember-1.1-free", 1)),
		IsStream:      false,
		TranslateResp: false,
	}
	if err := ForwardOpencodeGo(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeGo: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/inference/openai/v1/responses" {
		t.Fatalf("go free lane must reach the inference responses gate, got %q", gotPath)
	}
	assertMuseEmberResponsesBody(t, gotBody)
}
