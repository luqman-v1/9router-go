package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// hostedWebSSE builds one SSE answer for the loop tests.
func hostedWebSSE(t *testing.T, chunks ...map[string]any) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, chunk := range chunks {
		line, err := json.Marshal(chunk)
		if err != nil {
			t.Fatalf("marshal chunk: %v", err)
		}
		out.WriteString("data: ")
		out.Write(line)
		out.WriteString("\n\n")
	}
	out.WriteString("data: [DONE]\n\n")
	return out.Bytes()
}

func hostedWebChunk(delta map[string]any, finish any) map[string]any {
	return map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion.chunk", "model": "m",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
}

func TestPrepareHostedWebTools(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[` +
		`{"type":"web_search"},` +
		`{"type":"function","function":{"name":"weather","description":"W","parameters":{"type":"object","properties":{}}}}],` +
		`"tool_choice":"auto"}`)
	out, plan := prepareHostedWebTools(body)
	if plan == nil || !plan.Search || plan.Fetch {
		t.Fatalf("plan = %+v, want search only", plan)
	}
	var request map[string]any
	if err := json.Unmarshal(out, &request); err != nil {
		t.Fatalf("shaped body is not JSON: %v", err)
	}
	tools, _ := request["tools"].([]any)
	names := map[string]string{}
	for _, tool := range tools {
		m, _ := tool.(map[string]any)
		typ, _ := m["type"].(string)
		if typ == "web_search" {
			t.Fatalf("hosted declaration survived: %v", m)
		}
		if fn, ok := m["function"].(map[string]any); ok {
			name, _ := fn["name"].(string)
			names[name] = typ
		}
	}
	if _, ok := names["weather"]; !ok {
		t.Fatal("caller function tool was dropped")
	}
	if names[hostedSearchName] != "function" {
		t.Fatalf("web_search function not installed: %v", names)
	}

	// No hosted declaration: the body is untouched and the loop stays off.
	plain := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"weather"}}]}`)
	if got, plan := prepareHostedWebTools(plain); plan != nil || !bytes.Equal(got, plain) {
		t.Fatalf("plain body was rewritten (plan=%+v)", plan)
	}
}

// TestForwardHostedWebTurnExecutesSearch covers the measured shape: the model
// calls the synthesized web_search function, the gateway executes it through
// the injected runner, and the final answer reaches the client.
func TestForwardHostedWebTurnExecutesSearch(t *testing.T) {
	first := hostedWebSSE(t,
		hostedWebChunk(map[string]any{"role": "assistant", "content": "Mencari dulu."}, nil),
		hostedWebChunk(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": hostedSearchName, "arguments": `{"query":"koko seto jozjiz"}`},
		}}}, "tool_calls"),
	)
	second := hostedWebSSE(t,
		hostedWebChunk(map[string]any{"role": "assistant", "content": "Menurut hasil pencarian, Koko Seto adalah penari."}, nil),
		hostedWebChunk(map[string]any{}, "stop"),
	)

	var sent [][]byte
	send := func(body []byte) (*http.Response, error) {
		sent = append(sent, append([]byte(nil), body...))
		payload := first
		if len(sent) == 2 {
			payload = second
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(bytes.NewReader(payload)),
		}, nil
	}

	searched := ""
	req := &Request{
		Ctx:      context.Background(),
		IsStream: true,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "HASIL PENCARIAN", nil
		},
	}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"cari tau koko seto"}],"tools":[{"type":"web_search"}]}`)
	if err := forwardHostedWebTurn(rec, req, req.Ctx, send, body, &hostedWebPlan{Search: true}); err != nil {
		t.Fatalf("forwardHostedWebTurn: %v", err)
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("search query = %q", searched)
	}
	if len(sent) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(sent))
	}

	var round2 map[string]any
	if err := json.Unmarshal(sent[1], &round2); err != nil {
		t.Fatalf("round-2 body is not JSON: %v", err)
	}
	messages, _ := round2["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("round-2 messages = %d, want user + results", len(messages))
	}
	for _, raw := range messages[1:] {
		msg, _ := raw.(map[string]any)
		if msg["role"] == "tool" {
			t.Fatalf("tool-role message cannot reach the model on this lane: %v", msg)
		}
	}
	resultsMsg, _ := messages[1].(map[string]any)
	content, _ := resultsMsg["content"].(string)
	if resultsMsg["role"] != "user" || !strings.Contains(content, "HASIL PENCARIAN") {
		t.Fatalf("results turn missing: %v", resultsMsg)
	}
	if !strings.Contains(content, "koko seto jozjiz") {
		t.Fatalf("results turn does not name the query: %q", content)
	}
	if !strings.Contains(rec.Body.String(), "Menurut hasil pencarian") {
		t.Fatalf("final answer missing from the client stream: %s", rec.Body.String())
	}
}

// TestForwardHostedWebTurnCarriesResultsIntoTheNextRound covers the measured loop:
// the model searches again on every round, so the last executed round must ask
// for prose and the following call must not leave the client with nothing.
func TestForwardHostedWebTurnCarriesResultsIntoTheNextRound(t *testing.T) {
	searchCall := hostedWebChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": hostedSearchName, "arguments": `{"query":"koko seto"}`},
	}}}, "tool_calls")
	second := hostedWebSSE(t, hostedWebChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_2", "type": "function",
		"function": map[string]any{"name": "websearch", "arguments": `{"query":"koko seto jozjiz"}`},
	}}}, "tool_calls"))
	answer := hostedWebSSE(t,
		hostedWebChunk(map[string]any{"role": "assistant", "content": "Koko Seto adalah penari."}, nil),
		hostedWebChunk(map[string]any{}, "stop"),
	)

	var sent [][]byte
	send := func(body []byte) (*http.Response, error) {
		sent = append(sent, append([]byte(nil), body...))
		payload := hostedWebSSE(t, searchCall)
		switch len(sent) {
		case 2:
			payload = second
		case 3:
			payload = answer
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(bytes.NewReader(payload)),
		}, nil
	}

	var queries []string
	req := &Request{Ctx: context.Background(), IsStream: true,
		WebSearch: func(_ context.Context, query string) (string, error) {
			queries = append(queries, query)
			return "HASIL " + query, nil
		},
	}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"cari koko seto"}],"tools":[{"type":"web_search"}]}`)
	if err := forwardHostedWebTurn(rec, req, req.Ctx, send, body, &hostedWebPlan{Search: true}); err != nil {
		t.Fatalf("forwardHostedWebTurn: %v", err)
	}
	if len(queries) != 2 || queries[1] != "koko seto jozjiz" {
		t.Fatalf("queries = %v", queries)
	}
	if len(sent) != 3 {
		t.Fatalf("upstream rounds = %d, want 3", len(sent))
	}
	var closing map[string]any
	if err := json.Unmarshal(sent[2], &closing); err != nil {
		t.Fatalf("closing body is not JSON: %v", err)
	}
	messages, _ := closing["messages"].([]any)
	last, _ := messages[len(messages)-1].(map[string]any)
	content, _ := last["content"].(string)
	if last["role"] != "user" || !strings.Contains(content, "HASIL koko seto jozjiz") {
		t.Fatalf("closing round did not carry the second result: %v", last)
	}
	if !strings.Contains(content, hostedWebResultsInstruction) {
		t.Fatalf("closing round did not ask for the answer: %v", last)
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari.") {
		t.Fatalf("answer missing: %s", rec.Body.String())
	}
}

// TestForwardHostedWebTurnPassesThroughWithoutCalls keeps ordinary turns
// single-shot: no web call means no second upstream request.
func TestForwardHostedWebTurnPassesThroughWithoutCalls(t *testing.T) {
	answer := hostedWebSSE(t,
		hostedWebChunk(map[string]any{"role": "assistant", "content": "jawaban biasa"}, nil),
		hostedWebChunk(map[string]any{}, "stop"),
	)
	calls := 0
	send := func(body []byte) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(bytes.NewReader(answer)),
		}, nil
	}
	req := &Request{Ctx: context.Background(), IsStream: true}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`)
	if err := forwardHostedWebTurn(rec, req, req.Ctx, send, body, &hostedWebPlan{Search: true}); err != nil {
		t.Fatalf("forwardHostedWebTurn: %v", err)
	}
	if calls != 1 {
		t.Fatalf("upstream rounds = %d, want 1", calls)
	}
	if !strings.Contains(rec.Body.String(), "jawaban biasa") {
		t.Fatalf("answer missing: %s", rec.Body.String())
	}
}

// TestForwardHostedWebTurnKeepsClientToolCalls leaves calls the client owns
// alone: only the synthesized names are executed.
func TestForwardHostedWebTurnKeepsClientToolCalls(t *testing.T) {
	answer := hostedWebSSE(t,
		hostedWebChunk(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": "call_client", "type": "function",
			"function": map[string]any{"name": "weather", "arguments": `{"city":"jakarta"}`},
		}}}, "tool_calls"),
	)
	calls := 0
	send := func(body []byte) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(bytes.NewReader(answer)),
		}, nil
	}
	req := &Request{Ctx: context.Background(), IsStream: true,
		WebSearch: func(context.Context, string) (string, error) {
			t.Fatal("search must not run for a client tool call")
			return "", nil
		},
	}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`)
	if err := forwardHostedWebTurn(rec, req, req.Ctx, send, body, &hostedWebPlan{Search: true}); err != nil {
		t.Fatalf("forwardHostedWebTurn: %v", err)
	}
	if calls != 1 {
		t.Fatalf("upstream rounds = %d, want 1", calls)
	}
	if !strings.Contains(rec.Body.String(), `"weather"`) {
		t.Fatalf("client tool call missing from the stream: %s", rec.Body.String())
	}
}

// The injected-builtin plan must stay scoped to the names this request's own
// shaping injected: a builtin the caller declared itself is never executed by
// the gateway, and no injection means no loop at all.
func TestInjectedWebPlanAllowsOnlyInjectedBuiltins(t *testing.T) {
	if plan := injectedWebPlan(nil, nil); plan != nil {
		t.Fatalf("plan = %+v, want nil when nothing was injected", plan)
	}
	plan := injectedWebPlan(nil, map[string]bool{"websearch": true})
	if plan == nil || !plan.BuiltinSearch || plan.BuiltinFetch || plan.Search || plan.Fetch {
		t.Fatalf("plan = %+v, want builtin search only", plan)
	}
	if !plan.allows("websearch") {
		t.Fatal("injected websearch must be allowed")
	}
	if plan.allows("webfetch") {
		t.Fatal("webfetch was not injected and must not be allowed")
	}
	if plan.allows("weather") {
		t.Fatal("client tool must not be allowed")
	}

	hosted := &hostedWebPlan{Search: true}
	merged := injectedWebPlan(hosted, map[string]bool{"webfetch": true})
	if !merged.Search || !merged.BuiltinFetch || merged.BuiltinSearch {
		t.Fatalf("merged = %+v, want hosted search plus builtin fetch", merged)
	}
	if !merged.allows("websearch") || !merged.allows("webfetch") {
		t.Fatal("hosted search and builtin fetch must both be allowed")
	}

	// A caller-declared websearch produces no injection, so a web call to it
	// stays the caller's even on a v2 lane.
	original := []byte(`{"tools":[{"type":"function","function":{"name":"websearch"}}]}`)
	shaped := []byte(`{"tools":[{"type":"function","function":{"name":"websearch"}},{"type":"function","function":{"name":"webfetch"}}]}`)
	injected := openCodeInjectedWebToolNames(original, shaped)
	if injected["websearch"] || !injected["webfetch"] {
		t.Fatalf("injected = %v, want webfetch only", injected)
	}
	if p := injectedWebPlan(nil, injected); p == nil || p.BuiltinSearch || !p.BuiltinFetch {
		t.Fatalf("caller-declared plan = %+v, want builtin fetch only", p)
	}
}
