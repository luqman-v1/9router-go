package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// subqSavantToolHistory is the request shape that made the gate answer
// 400 validation_error on `input/4/output`: a Chat Completions body whose
// assistant turn called a tool and whose two `tool` messages carry the
// results in content. The gate converts tool messages into
// function_call_output items and rejects the missing/unsupported output, so
// the model must be served on /responses, where the converter emits a plain
// string output.
const subqSavantToolHistory = `{
	"model":"oc/subq-savant-1.4-free",
	"stream":false,
	"messages":[
		{"role":"system","content":"You are a coding assistant."},
		{"role":"user","content":"cari tau siapa koko seto jozjiz di internet"},
		{"role":"assistant","content":"","tool_calls":[
			{"id":"call_a1","type":"function","function":{"name":"websearch","arguments":"{\"query\":\"koko seto jozjiz\"}"}},
			{"id":"call_a2","type":"function","function":{"name":"websearch","arguments":"{\"query\":\"koko seto jozjiz instagram\"}"}}
		]},
		{"role":"tool","tool_call_id":"call_a1","content":"Tool websearch not found"},
		{"role":"tool","tool_call_id":"call_a2","content":"Tool websearch not found"}
	]
}`

// assertSubqSavantResponsesBody checks the wire body is Responses-shaped and
// every tool result carries its text in output (the field the gate validates).
func assertSubqSavantResponsesBody(t *testing.T, body []byte) {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	if _, leaked := parsed["messages"]; leaked {
		t.Fatalf("chat messages leaked to the responses endpoint: %s", body)
	}
	if parsed["model"] != "subq-savant-1.4-free" {
		t.Errorf("model = %v, want the bare catalog id", parsed["model"])
	}
	items, _ := parsed["input"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected a non-empty input array, got: %s", body)
	}
	outputs := map[string]string{}
	calls := map[string]bool{}
	for i, raw := range items {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "function_call":
			cid, _ := item["call_id"].(string)
			calls[cid] = true
		case "function_call_output":
			cid, _ := item["call_id"].(string)
			text, ok := item["output"].(string)
			if !ok {
				t.Fatalf("input[%d] (%s) output is %T, want string: %s", i, cid, item["output"], body)
			}
			outputs[cid] = text
		}
	}
	for _, cid := range []string{"call_a1", "call_a2"} {
		if !calls[cid] {
			t.Errorf("missing function_call %q in %s", cid, body)
		}
		if outputs[cid] != "Tool websearch not found" {
			t.Errorf("function_call_output %q = %q, want the tool result text", cid, outputs[cid])
		}
	}
}

func TestForwardOpencode_SubqSavantToolHistoryUsesResponses(t *testing.T) {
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
		Body:          []byte(subqSavantToolHistory),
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
		t.Fatalf("subq-savant must travel the responses lane, got path %q", gotPath)
	}
	if strings.Contains(gotPath, "/chat/completions") {
		t.Fatalf("chat lane must not be used: %q", gotPath)
	}
	assertSubqSavantResponsesBody(t, gotBody)
}

func TestForwardOpencodeGoFree_SubqSavantUsesResponses(t *testing.T) {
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
		Body:          []byte(strings.Replace(subqSavantToolHistory, "oc/subq-savant-1.4-free", "ocg/subq-savant-1.4-free", 1)),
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
	var parsed map[string]any
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	items, _ := parsed["input"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected a Responses input array, got: %s", gotBody)
	}
}

func responsesWebSearchStream() string {
	return "event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","name":"websearch","call_id":"call_web_1","arguments":""}}` + "\n\n" +
		"event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"call_id":"call_web_1","delta":"{\"query\":\"koko seto jozjiz\"}"}` + "\n\n" +
		"event: response.function_call_arguments.done\n" +
		`data: {"type":"response.function_call_arguments.done","output_index":0,"call_id":"call_web_1","name":"websearch","arguments":"{\"query\":\"koko seto jozjiz\"}"}` + "\n\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","name":"websearch","call_id":"call_web_1","arguments":"{\"query\":\"koko seto jozjiz\"}"}}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","name":"websearch","call_id":"call_web_1","arguments":"{\"query\":\"koko seto jozjiz\"}"}],"usage":{"input_tokens":10,"output_tokens":5}}}` + "\n\n"
}

func responsesClientToolStream() string {
	return "event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_client","type":"function_call","name":"calculator","call_id":"call_client_1","arguments":""}}` + "\n\n" +
		"event: response.function_call_arguments.done\n" +
		`data: {"type":"response.function_call_arguments.done","output_index":0,"call_id":"call_client_1","name":"calculator","arguments":"{\"x\":2}"}` + "\n\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"fc_client","type":"function_call","name":"calculator","call_id":"call_client_1","arguments":"{\"x\":2}"}}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_client","type":"function_call","name":"calculator","call_id":"call_client_1","arguments":"{\"x\":2}"}],"usage":{"input_tokens":10,"output_tokens":5}}}` + "\n\n"
}

// The gate's v2 fingerprint always injects websearch. When the model calls
// it, the gateway must execute it and re-ask, rather than handing a Chat
// client a tool call it cannot run.
func TestForwardOpencode_SubqSavantBuiltinWebSearchIsExecuted(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(nil), body...))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(responsesWebSearchStream()))
			return
		}
		_, _ = w.Write([]byte(responsesEventStream("Koko Seto adalah penari")))
	}))
	defer srv.Close()

	searched := ""
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		Body:          []byte(`{"model":"oc/subq-savant-1.4-free","stream":false,"messages":[{"role":"user","content":"cari di internet siapa koko seto jozjiz"}]}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "Koko Seto hasil pencarian", nil
		},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("executed queries = %q", searched)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(bodies))
	}
	var round2 map[string]any
	if err := json.Unmarshal(bodies[1], &round2); err != nil {
		t.Fatalf("round-2 body not JSON: %v", err)
	}
	items, _ := round2["input"].([]any)
	found := false
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["type"] != "message" || item["role"] != "user" {
			continue
		}
		for _, rawPart := range item["content"].([]any) {
			part, _ := rawPart.(map[string]any)
			if text, _ := part["text"].(string); strings.Contains(text, "Koko Seto hasil pencarian") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("round-2 input lacks executed results: %s", bodies[1])
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari") {
		t.Fatalf("final answer missing: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("builtin web call leaked to client: %s", rec.Body.String())
	}
}

func TestForwardOpencode_SubqSavantClientToolCallPassesThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responsesClientToolStream()))
	}))
	defer srv.Close()

	searched := false
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		Body:          []byte(`{"model":"oc/subq-savant-1.4-free","stream":false,"messages":[{"role":"user","content":"hitung"},{"tool_calls":[{"id":"x","type":"function","function":{"name":"calculator","arguments":"{\"x\":2}"}}]}],"tools":[{"type":"function","function":{"name":"calculator","description":"calc","parameters":{"type":"object","properties":{"x":{"type":"number"}}}}}]}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = true
			return "must not run", nil
		},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if searched {
		t.Fatal("client-owned calculator call was treated as builtin web")
	}
	if !strings.Contains(rec.Body.String(), `"name":"calculator"`) {
		t.Fatalf("client tool call disappeared: %s", rec.Body.String())
	}
}

func TestForwardOpencode_NativeResponsesClientIsNotBuffered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responsesWebSearchStream()))
	}))
	defer srv.Close()

	req := &Request{
		Ctx:           translator.WithClientFormat(context.Background(), translator.ClientFormatResponses),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		Body:          []byte(`{"model":"oc/subq-savant-1.4-free","stream":true,"input":"hi"}`),
		IsStream:      true,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			return "", context.DeadlineExceeded
		},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if !strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("native responses function_call was altered: %s", rec.Body.String())
	}
}

// A model this build has never heard of, declared Responses-only by its
// feed, must take the same lane without a code change.
func TestForwardOpencode_DynamicResponsesOnlyModelUsesResponsesLane(t *testing.T) {
	providers.SetDynamicModelFormats("opencode", map[string]providers.ModelFormats{
		"brand-new-responses-free": {TargetFormat: providers.FormatOpenAIResponses, SupportedFormats: []string{providers.FormatOpenAIResponses}},
	})
	t.Cleanup(func() { providers.ClearDynamicModelFormats("opencode") })

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = io.ReadAll(r.Body)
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
		Body:          []byte(`{"model":"oc/brand-new-responses-free","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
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
		t.Fatalf("dynamic responses-only model must travel /responses, got %q", gotPath)
	}
}

// chatWebSearchStream is one chat-completion SSE turn whose only tool call is
// the gate's builtin websearch.
func chatWebSearchStream() string {
	return "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"id\":\"call_web_1\",\"type\":\"function\",\"index\":0,\"function\":{\"name\":\"websearch\",\"arguments\":\"{\\\"query\\\":\\\"koko seto jozjiz\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
}

func chatTextStream(text string) string {
	quoted := strings.ReplaceAll(text, `"`, `\"`)
	return "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"" + quoted + "\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
}

// The free chat lane shapes every request with the v2 fingerprint, which
// injects websearch even when the client declared no web tool. A call to it
// must execute at the gateway and re-ask instead of leaking to a Chat client
// that has no handler for it.
func TestForwardOpencode_FreeChatBuiltinWebSearchIsExecuted(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(nil), body...))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(chatWebSearchStream()))
			return
		}
		_, _ = w.Write([]byte(chatTextStream("Koko Seto adalah penari")))
	}))
	defer srv.Close()

	searched := ""
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		Body:          []byte(`{"model":"oc/deepseek-v4-flash-free","stream":false,"messages":[{"role":"user","content":"cari di internet siapa koko seto jozjiz"}]}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "Koko Seto hasil pencarian", nil
		},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("executed queries = %q", searched)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(bodies))
	}
	if !strings.Contains(string(bodies[1]), "Koko Seto hasil pencarian") {
		t.Fatalf("round-2 body lacks executed results: %s", bodies[1])
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari") {
		t.Fatalf("final answer missing: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("builtin web call leaked to client: %s", rec.Body.String())
	}
}

// A websearch the caller declared itself is the caller's tool: the shaper
// keeps that declaration, so the loop must not intercept its calls.
func TestForwardOpencode_FreeChatClientDeclaredWebsearchPassesThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(chatWebSearchStream()))
	}))
	defer srv.Close()

	searched := false
	req := &Request{
		Ctx:           t.Context(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		Body:          []byte(`{"model":"oc/deepseek-v4-flash-free","stream":false,"messages":[{"role":"user","content":"cari"}],"tools":[{"type":"function","function":{"name":"websearch","description":"caller web","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}}]}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = true
			return "must not run", nil
		},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpencode(rec, req); err != nil {
		t.Fatalf("ForwardOpencode: %v", err)
	}
	if searched {
		t.Fatal("caller-declared websearch was intercepted")
	}
	if !strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("caller websearch call disappeared: %s", rec.Body.String())
	}
}
