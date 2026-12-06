package translator

import (
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// A Gemini SDK posts contents[]/systemInstruction/generationConfig/tools. The
// gateway speaks Chat internally, so the request has to become one.
func TestGeminiClientToChatRequest(t *testing.T) {
	body := []byte(`{
		"systemInstruction": {"parts": [{"text": "be terse"}]},
		"contents": [
			{"role": "user", "parts": [{"text": "hello"}]},
			{"role": "model", "parts": [{"text": "hi there"}]},
			{"role": "user", "parts": [{"text": "and again"}]}
		],
		"generationConfig": {"maxOutputTokens": 128, "temperature": 0.4, "topP": 0.9}
	}`)
	out, err := GeminiClientToChatRequest(body, "deepseek/deepseek-chat", false)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var chat map[string]any
	if err := json.Unmarshal(out, &chat); err != nil {
		t.Fatalf("parse: %v", err)
	}

	if chat["model"] != "deepseek/deepseek-chat" {
		t.Errorf("model = %v", chat["model"])
	}
	if chat["stream"] != false {
		t.Errorf("stream = %v, want false", chat["stream"])
	}
	msgs, _ := chat["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4 (system plus three turns)", len(msgs))
	}
	first := msgs[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "be terse" {
		t.Errorf("first message = %v", first)
	}
	// A Gemini `model` turn is an assistant turn in Chat.
	if role := msgs[2].(map[string]any)["role"]; role != "assistant" {
		t.Errorf("model turn became role %v, want assistant", role)
	}
	if chat["max_tokens"] != float64(128) {
		t.Errorf("max_tokens = %v, want 128", chat["max_tokens"])
	}
}

// Gemini has no native call id, so a call and its response derive the same one
// from the name. A pair that did not line up would be rejected upstream.
// A parallel-tool turn carries every functionResponse in one content block
// (upstream ef2af4def): all of them must survive as separate role:"tool"
// messages, ordered before any co-located follow-up text or calls, or the
// unanswered tool_call ids get the request rejected upstream.
func TestGeminiClientPreservesAllToolResults(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []map[string]any // role + optional tool_call_id/content/tool_calls, in order
	}{
		{
			name: "two parallel tool results become two tool messages",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","id":"call_w","response":{"result":"sunny"}}},{"functionResponse":{"name":"get_time","id":"call_t","response":{"result":"noon"}}}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_w", "content": `"sunny"`},
				{"role": "tool", "tool_call_id": "call_t", "content": `"noon"`},
			},
		},
		{
			name: "results without ids derive call_ from the name",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"result":"sunny"}}}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_get_weather", "content": `"sunny"`},
			},
		},
		{
			name: "results precede co-located follow-up text",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","id":"call_w","response":{"result":"sunny"}}},{"text":"now plan my day"}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_w", "content": `"sunny"`},
				{"role": "user", "content": "now plan my day"},
			},
		},
		{
			name: "results precede co-located follow-up calls",
			body: `{"contents":[{"role":"model","parts":[{"functionResponse":{"name":"get_weather","id":"call_w","response":{"result":"sunny"}}},{"functionCall":{"name":"get_time","args":{}}}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_w", "content": `"sunny"`},
				{"role": "assistant", "tool_calls": "present"},
			},
		},
		{
			name: "object result stringifies as the object itself",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"read_file","id":"call_f","response":{"result":{"path":"/x","size":12}}}}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_f", "content": `{"path":"/x","size":12}`},
			},
		},
		{
			name: "response without result falls back to the whole object",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","id":"call_w","response":{"report":"rain"}}}]}]}`,
			want: []map[string]any{
				{"role": "tool", "tool_call_id": "call_w", "content": `{"report":"rain"}`},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := GeminiClientToChatRequest([]byte(tt.body), "m", false)
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			var chat map[string]any
			if err := json.Unmarshal(out, &chat); err != nil {
				t.Fatalf("parse: %v", err)
			}
			msgs, _ := chat["messages"].([]any)
			if len(msgs) != len(tt.want) {
				t.Fatalf("messages = %d, want %d: %s", len(msgs), len(tt.want), string(out))
			}
			for i, want := range tt.want {
				got, _ := msgs[i].(map[string]any)
				if got["role"] != want["role"] {
					t.Errorf("msg[%d] role = %v, want %v", i, got["role"], want["role"])
				}
				if id, ok := want["tool_call_id"]; ok && got["tool_call_id"] != id {
					t.Errorf("msg[%d] tool_call_id = %v, want %v", i, got["tool_call_id"], id)
				}
				if content, ok := want["content"]; ok {
					// Compare structurally: a map round-trips through the
					// decoder, and key order inside a marshalled object is
					// not part of the contract.
					if !jsonEqual(want["content"], got["content"]) {
						t.Errorf("msg[%d] content = %v, want %v", i, got["content"], content)
					}
				}
				if _, ok := want["tool_calls"]; ok {
					if _, present := got["tool_calls"]; !present {
						t.Errorf("msg[%d] missing tool_calls", i)
					}
				}
			}
		})
	}
}

// A response missing its result key degrades to an empty JSON object, matching
// upstream's `|| {}` fallback, rather than marshalling a null.
func TestGeminiClientToolResultWithoutResponse(t *testing.T) {
	out, err := GeminiClientToChatRequest([]byte(
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","id":"call_w"}}]}]}`), "m", false)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if !strings.Contains(string(out), `"content":"{}"`) {
		t.Errorf("content = %s, want empty JSON object", string(out))
	}
}

func TestGeminiClientToolCallAndResponsePair(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"/x"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}
	]}`)
	out, err := GeminiClientToChatRequest(body, "m", false)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var chat map[string]any
	json.Unmarshal(out, &chat)
	msgs := chat["messages"].([]any)

	assistant := msgs[0].(map[string]any)
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %d", len(calls))
	}
	callID := calls[0].(map[string]any)["id"].(string)
	if callID != "call_read_file" {
		t.Errorf("call id = %q, want call_read_file", callID)
	}

	// The functionResponse is its own turn, paired by id.
	toolMsg := msgs[1].(map[string]any)
	if toolMsg["role"] != "tool" {
		t.Errorf("response turn role = %v, want tool", toolMsg["role"])
	}
	if toolMsg["tool_call_id"] != callID {
		t.Errorf("tool_call_id = %v, want %q", toolMsg["tool_call_id"], callID)
	}
}

// An inlineData part becomes an image_url block, because the Chat pipeline's
// vision path reads that shape.
func TestGeminiClientInlineDataBecomesAnImageBlock(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[
		{"text":"what is this"},
		{"inlineData":{"mimeType":"image/png","data":"AAAA"}}
	]}]}`)
	out, err := GeminiClientToChatRequest(body, "m", false)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if !strings.Contains(string(out), "data:image/png;base64,AAAA") {
		t.Errorf("image block missing: %s", out)
	}
	if !strings.Contains(string(out), "image_url") {
		t.Errorf("image_url block missing: %s", out)
	}
}

// A tool declaration keeps its schema; dropping it would send the model a tool
// with no parameters.
func TestGeminiClientToolDeclarationKeepsItsSchema(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"read_file","description":"read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}]}]}`)
	out, err := GeminiClientToChatRequest(body, "m", false)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if !strings.Contains(string(out), `"path"`) {
		t.Errorf("parameter schema was dropped: %s", out)
	}
	if !strings.Contains(string(out), `"read_file"`) {
		t.Errorf("tool name missing: %s", out)
	}
}

// The answer has to come back in the SDK's shape: candidates[].content.parts[].
func TestChatResponseToGemini(t *testing.T) {
	chat := []byte(`{"id":"c1","model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"Hello there"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`)
	out, err := ChatResponseToGemini(chat, "deepseek/deepseek-chat")
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	cands, _ := resp["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("candidates = %d", len(cands))
	}
	cand := cands[0].(map[string]any)
	if cand["finishReason"] != "STOP" {
		t.Errorf("finishReason = %v", cand["finishReason"])
	}
	content := cand["content"].(map[string]any)
	parts := content["parts"].([]any)
	if got := parts[0].(map[string]any)["text"]; got != "Hello there" {
		t.Errorf("text = %v", got)
	}
	usage, _ := resp["usageMetadata"].(map[string]any)
	if usage["totalTokenCount"] != float64(8) {
		t.Errorf("totalTokenCount = %v", usage["totalTokenCount"])
	}
}

// A Gemini SDK reads the cache-read count off usageMetadata, and a Chat
// upstream only states it nested in prompt_tokens_details. A details object
// that arrived reports its count even when that count is zero (an explicit
// cache miss); an absent or null one reports nothing, so a zero must not be
// invented, and the flat cached_tokens spelling is not a source at all.
func TestChatResponseToGeminiReportsCachedTokens(t *testing.T) {
	base := `{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005%s}}`
	cases := []struct {
		name string
		args string
		want any
	}{
		{
			name: "nested cached_tokens reported",
			args: `,"prompt_tokens_details":{"cached_tokens":800}`,
			want: float64(800),
		},
		{
			name: "nested zero is an explicit cache miss",
			args: `,"prompt_tokens_details":{"cached_tokens":0}`,
			want: float64(0),
		},
		{
			name: "unrelated nested detail does not leak",
			args: `,"prompt_tokens_details":{"cached_tokens":800,"cache_creation_tokens":4800}`,
			want: float64(800),
		},
		{
			name: "absent details object reports nothing",
			args: ``,
			want: nil,
		},
		{
			name: "null details object reports nothing",
			args: `,"prompt_tokens_details":null`,
			want: nil,
		},
		{
			name: "flat cached_tokens is not a source",
			args: `,"cached_tokens":800`,
			want: nil,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(base, tt.args))
			out, err := ChatResponseToGemini(body, "deepseek/deepseek-chat")
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			var resp map[string]any
			if err := json.Unmarshal(out, &resp); err != nil {
				t.Fatalf("parse: %v", err)
			}
			usage, ok := resp["usageMetadata"].(map[string]any)
			if !ok {
				t.Fatalf("usageMetadata missing: %s", out)
			}
			if usage["promptTokenCount"] != float64(1000) {
				t.Errorf("promptTokenCount = %v, want 1000", usage["promptTokenCount"])
			}
			if usage["candidatesTokenCount"] != float64(5) {
				t.Errorf("candidatesTokenCount = %v, want 5", usage["candidatesTokenCount"])
			}
			if usage["totalTokenCount"] != float64(1005) {
				t.Errorf("totalTokenCount = %v, want 1005", usage["totalTokenCount"])
			}
			got, present := usage["cachedContentTokenCount"]
			if tt.want == nil {
				if present {
					t.Errorf("cachedContentTokenCount = %v, want the field absent", got)
				}
				return
			}
			if !present {
				t.Fatalf("cachedContentTokenCount absent, want %v", tt.want)
			}
			if got != tt.want {
				t.Errorf("cachedContentTokenCount = %v, want %v", got, tt.want)
			}
			// Only the nested field maps; a sibling count must not surface
			// under any other usageMetadata key.
			for _, leak := range []string{"cacheCreationTokens", "cacheCreationInputTokens", "cacheWriteTokens", "cachedTokens"} {
				if _, extra := usage[leak]; extra {
					t.Errorf("unrelated nested field %s leaked into usageMetadata: %v", leak, usage)
				}
			}
		})
	}
}

// `length` is MAX_TOKENS in Gemini's vocabulary, and a client switches on it.
func TestChatResponseToGeminiMapsFinishReasons(t *testing.T) {
	cases := map[string]string{
		"stop":           "STOP",
		"length":         "MAX_TOKENS",
		"tool_calls":     "STOP",
		"content_filter": "SAFETY",
	}
	for in, want := range cases {
		chat := []byte(`{"choices":[{"message":{"content":"x"},"finish_reason":"` + in + `"}]}`)
		out, err := ChatResponseToGemini(chat, "m")
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		var resp map[string]any
		json.Unmarshal(out, &resp)
		got := resp["candidates"].([]any)[0].(map[string]any)["finishReason"]
		if got != want {
			t.Errorf("finish %q mapped to %v, want %q", in, got, want)
		}
	}
}

// A streaming chunk that carries only a role announcement has nothing a Gemini
// client can display, and must not be emitted.
func TestChatChunkToGeminiDropsEmptyDeltas(t *testing.T) {
	roleOnly := []byte(`{"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`)
	if _, ok := ChatChunkToGemini(roleOnly, "m"); ok {
		t.Error("a role-only delta was emitted")
	}

	content := []byte(`{"choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`)
	frame, ok := ChatChunkToGemini(content, "m")
	if !ok {
		t.Fatal("a content delta was dropped")
	}
	if !strings.Contains(string(frame), `"Hi"`) {
		t.Errorf("frame lost the text: %s", frame)
	}

	// Reasoning arrives as a thought part, which the SDK renders separately.
	reasoning := []byte(`{"choices":[{"index":0,"delta":{"reasoning_content":"thinking"},"finish_reason":null}]}`)
	frame, ok = ChatChunkToGemini(reasoning, "m")
	if !ok {
		t.Fatal("a reasoning delta was dropped")
	}
	if !strings.Contains(string(frame), `"thought":true`) {
		t.Errorf("frame does not mark the part as a thought: %s", frame)
	}
}

// Gemini's promptTokenCount already includes the cache read, so a client that
// bills or traces cache hits needs cachedContentTokenCount reported separately.
// Presence is tracked at two levels: the outer nil is "no details object (or
// JSON null)", the inner nil is "details present but no cached_tokens (or null)".
// Only a non-nil inner pointer is an explicit count, including an explicit zero.
// Upstream new-api c53dcf3356 (#8333).
func TestChatResponseToGeminiCachedContentTokenPresence(t *testing.T) {
	const base = `"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]`
	tests := []struct {
		name       string
		body       string
		wantCached any // nil = key must be absent
	}{
		{
			name:       "positive nested count",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cached_tokens":800}}}`,
			wantCached: float64(800),
		},
		{
			name:       "explicit zero stays visible",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cached_tokens":0}}}`,
			wantCached: float64(0),
		},
		{
			name:       "empty details object stays absent",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{}}}`,
			wantCached: nil,
		},
		{
			name:       "unrelated details field stays absent",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cache_creation_tokens":7}}}`,
			wantCached: nil,
		},
		{
			name:       "null cached_tokens stays absent",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cached_tokens":null}}}`,
			wantCached: nil,
		},
		{
			name:       "null details object stays absent",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":null}}`,
			wantCached: nil,
		},
		{
			name:       "absent details stays absent",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005}}`,
			wantCached: nil,
		},
		{
			// `cached_tokens` at the top of `usage` is the Responses shape; no
			// Go Chat producer emits it, so the converter reads only nested.
			name:       "flat cached_tokens is not the chat shape",
			body:       `{` + base + `,"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"cached_tokens":12}}`,
			wantCached: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := ChatResponseToGemini([]byte(tt.body), "m")
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			var resp map[string]any
			if err := json.Unmarshal(out, &resp); err != nil {
				t.Fatalf("parse: %v", err)
			}
			usage, ok := resp["usageMetadata"].(map[string]any)
			if !ok {
				t.Fatalf("usageMetadata missing: %s", out)
			}
			// Totals must not move: the cache read is a subset of the prompt.
			if usage["promptTokenCount"] != float64(1000) || usage["candidatesTokenCount"] != float64(5) || usage["totalTokenCount"] != float64(1005) {
				t.Errorf("totals changed: %v", usage)
			}
			got, present := usage["cachedContentTokenCount"]
			if tt.wantCached == nil {
				if present {
					t.Errorf("cachedContentTokenCount = %v, want absent", got)
				}
				return
			}
			if !present {
				t.Fatalf("cachedContentTokenCount absent, want %v", tt.wantCached)
			}
			if got != tt.wantCached {
				t.Errorf("cachedContentTokenCount = %v, want %v", got, tt.wantCached)
			}
		})
	}
}

// The final chunk carries the finish reason and the usage block; a client reads
// both from the same frame.
func TestChatChunkToGeminiFinalChunkCarriesUsage(t *testing.T) {
	final := []byte(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`)
	frame, ok := ChatChunkToGemini(final, "m")
	if !ok {
		t.Fatal("the final chunk was dropped")
	}
	var parsed map[string]any
	if err := json.Unmarshal(frame, &parsed); err != nil {
		t.Fatalf("parse: %v", err)
	}
	cand := parsed["candidates"].([]any)[0].(map[string]any)
	if cand["finishReason"] != "STOP" {
		t.Errorf("finishReason = %v", cand["finishReason"])
	}
	usage, _ := parsed["usageMetadata"].(map[string]any)
	if usage["totalTokenCount"] != float64(8) {
		t.Errorf("usageMetadata missing or wrong: %v", parsed["usageMetadata"])
	}
}

// The tool-result payload is what the provider parses, so it must be
// byte-stable: json/v2 re-marshals decoded maps in unstable member order, and
// a payload that shifts between runs would make provider-side caching and
// fixture comparisons non-deterministic. The converter therefore re-emits the
// verbatim result bytes the client sent (upstream's JSON.stringify also
// preserves member order).
func TestGeminiClientToolResultPayloadByteStable(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"read_file","id":"call_f","response":{"result":{"path":"/x","size":12,"alpha":1,"beta":2,"gamma":3}}}}]}]}`)
	seen := map[string]bool{}
	for range 300 {
		out, err := GeminiClientToChatRequest(body, "m", false)
		if err != nil {
			t.Fatalf("convert: %v", err)
		}
		var chat struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(out, &chat); err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(chat.Messages) != 1 {
			t.Fatalf("messages = %d, want 1", len(chat.Messages))
		}
		seen[chat.Messages[0].Content] = true
	}
	if len(seen) != 1 {
		for s := range seen {
			t.Errorf("distinct payload: %s", s)
		}
		t.Fatalf("payload unstable: %d distinct bodies across 300 runs", len(seen))
	}
}

// A Gemini SDK client posts file attachments as inlineData parts. Only an
// image is actually an image: a text/* , application/json or +json payload is
// decoded from base64 and handed to the model as text, in the position the
// part held; anything binary is refused rather than relabeled. Issue #2005;
// upstream decolua/9router master@90e7293152 carries the same decode for the
// Antigravity direction.
func TestGeminiClientInlineTextAttachments(t *testing.T) {
	// UTF-8 throughout: accents and an emoji, so a decode that dropped or
	// mangled multibyte content fails here.
	doc := "# Hướng dẫn 🌿\nNội dung tiếng Việt"
	jsonDoc := `{"ok":true,"note":"café"}`

	tests := []struct {
		name  string
		parts string
		want  []string
	}{
		{
			name:  "a text/plain attachment joins the text run it sits in",
			parts: `[{"text":"Read this file:"},{"inlineData":{"mimeType":"text/plain","data":"` + b64(doc) + `"}}]`,
			want:  []string{"text:Read this file:\n" + doc},
		},
		{
			name:  "an application/json attachment decodes",
			parts: `[{"inlineData":{"mimeType":"application/json","data":"` + b64(jsonDoc) + `"}}]`,
			want:  []string{"text:" + jsonDoc},
		},
		{
			name:  "a +json attachment decodes",
			parts: `[{"inlineData":{"mimeType":"application/ld+json","data":"` + b64(jsonDoc) + `"}}]`,
			want:  []string{"text:" + jsonDoc},
		},
		{
			name:  "a charset parameter does not derail the decode",
			parts: `[{"inlineData":{"mimeType":"TEXT/PLAIN; charset=utf-8","data":"` + b64("café") + `"}}]`,
			want:  []string{"text:café"},
		},
		{
			name:  "an image stays an image_url, between the text parts",
			parts: `[{"text":"before"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}},{"text":"after"}]`,
			want: []string{
				"text:before",
				"image:data:image/png;base64,AAAA",
				"text:after",
			},
		},
		{
			name:  "an image/* subtype reading +xml stays an image",
			parts: `[{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zz48L3N2Zz4="}}]`,
			want:  []string{"image:data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="},
		},
		{
			name:  "an image MIME keeps its case and parameters verbatim",
			parts: `[{"inlineData":{"mimeType":"IMAGE/PNG; name=example.png","data":"iVBORw0KGgo="}}]`,
			want:  []string{"image:data:IMAGE/PNG; name=example.png;base64,iVBORw0KGgo="},
		},
		{
			name: "a decoded attachment after an image keeps its position",
			parts: `[{"text":"look"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}}` +
				`,{"inlineData":{"mimeType":"text/plain","data":"` + b64(doc) + `"}},{"text":"done"}]`,
			want: []string{
				"text:look",
				"image:data:image/png;base64,AAAA",
				"text:" + doc + "\ndone",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"contents":[{"role":"user","parts":` + tt.parts + `}]}`)
			out, err := GeminiClientToChatRequest(body, "m", false)
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			var chat struct {
				Messages []struct {
					Content any `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(out, &chat); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(chat.Messages) != 1 {
				t.Fatalf("messages = %d, want 1: %s", len(chat.Messages), out)
			}
			got := renderChatBlocks(t, chat.Messages[0].Content)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("content blocks = %q, want %q", got, tt.want)
			}
		})
	}
}

// The refusal cases: a payload the endpoint cannot hand to the model as text
// is an HTTP 400 through the handler, not a silent relabeling.
func TestGeminiClientInlineDataRejections(t *testing.T) {
	atBound := strings.Repeat("a", maxInlineTextBytes)
	nonUTF8 := b64(string([]byte{0xff, 0xfe}))

	tests := []struct {
		name    string
		parts   string
		wantErr string
	}{
		{
			name:    "an unsupported binary media type",
			parts:   `[{"inlineData":{"mimeType":"application/octet-stream","data":"AAEC"}}]`,
			wantErr: "unsupported inline data media type",
		},
		{
			name:    "an invalid base64 payload",
			parts:   `[{"inlineData":{"mimeType":"text/plain","data":"not base64!"}}]`,
			wantErr: "invalid inline text data",
		},
		{
			name:    "a payload that is not UTF-8",
			parts:   `[{"inlineData":{"mimeType":"text/plain","data":"` + nonUTF8 + `"}}]`,
			wantErr: "not valid UTF-8",
		},
		{
			name:    "a decoded payload over the size bound",
			parts:   `[{"inlineData":{"mimeType":"text/plain","data":"` + b64(atBound+"a") + `"}}]`,
			wantErr: "exceeds 1048576 bytes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"contents":[{"role":"user","parts":` + tt.parts + `}]}`)
			out, err := GeminiClientToChatRequest(body, "m", false)
			if err == nil {
				t.Fatalf("a refused payload was accepted: %s", out)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to name %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// The decoded-size bound is inclusive: a payload at the ceiling is a document
// the model can be asked about, one byte more is not.
func TestGeminiClientInlineTextAttachmentSizeBoundary(t *testing.T) {
	atBound := strings.Repeat("a", maxInlineTextBytes)
	body := []byte(`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"text/plain","data":"` + b64(atBound) + `"}}]}]}`)
	out, err := GeminiClientToChatRequest(body, "m", false)
	if err != nil {
		t.Fatalf("a payload at the %d-byte ceiling was refused: %v", maxInlineTextBytes, err)
	}
	var chat struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &chat); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if text, _ := chat.Messages[0].Content.(string); text != atBound {
		t.Errorf("content length = %d, want %d", len(text), len(atBound))
	}
}

// renderChatBlocks flattens a message's content into one "kind:value" string
// per block, in order, so a table can name the exact sequence the parts must
// produce: a plain-string content is a single text block, the way a
// text-only message has always travelled.
func renderChatBlocks(t *testing.T, content any) []string {
	t.Helper()
	switch v := content.(type) {
	case string:
		return []string{"text:" + v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("block is not an object: %v", item)
			}
			switch m["type"] {
			case "text":
				text, _ := m["text"].(string)
				out = append(out, "text:"+text)
			case "image_url":
				img, _ := m["image_url"].(map[string]any)
				url, _ := img["url"].(string)
				out = append(out, "image:"+url)
			default:
				t.Fatalf("unexpected block type %v", m["type"])
			}
		}
		return out
	default:
		t.Fatalf("unexpected content shape %T", content)
		return nil
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
