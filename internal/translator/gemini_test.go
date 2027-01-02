package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"
)

func TestThoughtSignatureResponseRoundTrip(t *testing.T) {
	ClearGeminiThoughtSignatures()
	geminiResp := `{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [{
					"text": "Let me check the weather."
				}, {
					"functionCall": {
						"name": "get_weather",
						"args": {"location": "Jakarta"}
					},
					"thought_signature": "EvEFCu4FAQw..."
				}]
			},
			"finishReason": "STOP"
		}],
		"usageMetadata": {
			"promptTokenCount": 10,
			"candidatesTokenCount": 20
		}
	}`

	openaiBytes, usage, err := TranslateGeminiResponseToOpenAI([]byte(geminiResp))
	if err != nil {
		t.Fatalf("TranslateGeminiResponseToOpenAI failed: %v", err)
	}
	if usage == nil {
		t.Fatal("expected non-nil usage")
	}

	// Parse OpenAI response
	var openaiResp struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(openaiBytes, &openaiResp); err != nil {
		t.Fatalf("unmarshal openai response: %v", err)
	}

	if len(openaiResp.Choices) == 0 {
		t.Fatal("expected at least 1 choice")
	}
	msg := openaiResp.Choices[0].Message
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool_call, got %d", len(msg.ToolCalls))
	}
	tc := msg.ToolCalls[0]

	if tc.Function.Name != "get_weather" {
		t.Errorf("expected function name get_weather, got %s", tc.Function.Name)
	}
	if strings.Contains(tc.ID, "__ts__") || len(tc.ID) > 512 {
		t.Errorf("tool call ID %q (len %d) must be compact without __ts__ suffix", tc.ID, len(tc.ID))
	}
	if got := GetGeminiThoughtSignature(tc.ID, "", ""); got != "EvEFCu4FAQw..." {
		t.Errorf("stored thought_signature = %q, want %q", got, "EvEFCu4FAQw...")
	}
	if tc.Type != "function" {
		t.Errorf("expected type function, got %s", tc.Type)
	}

	// ── 2. OpenAI Request (echo back clean ID) → Gemini (thought_sig restored from store) ──
	// Simulate what a client sends back: the clean tool call ID echoed in assistant message
	openaiReq := `{
		"model": "gemini-3.5-flash",
		"messages": [
			{"role": "user", "content": "What is the weather in Jakarta?"},
			{
				"role": "assistant",
				"content": "Let me check the weather.",
				"tool_calls": [
					{
						"id": "` + tc.ID + `",
						"type": "function",
						"function": {
							"name": "get_weather",
							"arguments": "{\"location\":\"Jakarta\"}"
						}
					}
				]
			},
			{
				"role": "tool",
				"tool_call_id": "get_weather",
				"content": "{\"temperature\": 32, \"unit\": \"celsius\"}"
			}
		],
		"tools": [{
			"type": "function",
			"function": {
				"name": "get_weather",
				"description": "Get weather",
				"parameters": {
					"type": "object",
					"properties": {
						"location": {"type": "string"}
					}
				}
			}
		}]
	}`

	geminiBytes, err := TranslateOpenAIToGemini([]byte(openaiReq))
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	// The native Gemini generateContent endpoint only recognizes the camelCase
	// part field. The 400 "missing thought_signature" regression was caused by
	// emitting snake_case here.
	if !strings.Contains(string(geminiBytes), `"thoughtSignature":"EvEFCu4FAQw..."`) {
		t.Errorf("emitted Gemini part must use camelCase thoughtSignature, got: %s", geminiBytes)
	}
	if strings.Contains(string(geminiBytes), `"thought_signature"`) {
		t.Errorf("emitted Gemini part must NOT use snake_case thought_signature, got: %s", geminiBytes)
	}

	// Parse Gemini request
	var geminiReq struct {
		Contents []struct {
			Role  string         `json:"role"`
			Parts jsontext.Value `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(geminiBytes, &geminiReq); err != nil {
		t.Fatalf("unmarshal gemini request: %v", err)
	}

	// Find the assistant/model content
	var modelContent *struct {
		Role  string         `json:"role"`
		Parts jsontext.Value `json:"parts"`
	}
	for i := range geminiReq.Contents {
		if geminiReq.Contents[i].Role == "model" {
			modelContent = &geminiReq.Contents[i]
			break
		}
	}
	if modelContent == nil {
		t.Fatal("expected model role content in gemini request")
	}

	var parts []GeminiPart
	if err := json.Unmarshal(modelContent.Parts, &parts); err != nil {
		t.Fatalf("unmarshal parts: %v", err)
	}

	found := false
	for _, p := range parts {
		if p.FunctionCall != nil && p.FunctionCall.Name == "get_weather" {
			found = true
			if p.ThoughtSignature != "EvEFCu4FAQw..." {
				t.Errorf("thought_signature not decoded properly, got: %q", p.ThoughtSignature)
			}
			if p.FunctionCall.Args["location"] != "Jakarta" {
				t.Errorf("args not preserved: %v", p.FunctionCall.Args)
			}
		}
	}
	if !found {
		t.Fatal("functionCall get_weather not found in translated Gemini request")
	}
}

func TestThoughtSignatureStreamRoundTrip(t *testing.T) {
	state := &GeminiStreamState{}

	// Simulate a streaming chunk with functionCall + thought_signature
	geminiChunk := `{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [{
					"functionCall": {
						"name": "search_web",
						"args": {"query": "Gemini API docs"}
					},
					"thought_signature": "xyz123sig"
				}]
			},
			"finishReason": "STOP",
			"index": 0
		}]
	}`

	openaiChunk, err := TranslateGeminiChunkToOpenAI([]byte(geminiChunk), state)
	if err != nil {
		t.Fatalf("TranslateGeminiChunkToOpenAI failed: %v", err)
	}
	if openaiChunk == nil {
		t.Fatal("expected non-nil chunk")
	}

	// Output is SSE-format: "data: {...}\n\ndata: {...}\n\n"
	// First line is the role delta, second is the tool_calls delta
	lines := strings.Split(strings.TrimSpace(string(openaiChunk)), "\n\n")
	var toolCallLine string
	for _, line := range lines {
		if strings.Contains(line, "tool_calls") {
			toolCallLine = line
			break
		}
	}
	if toolCallLine == "" {
		t.Fatalf("no tool_calls line found in output:\n%s", string(openaiChunk))
	}

	// Strip "data: " prefix
	toolCallLine = strings.TrimPrefix(toolCallLine, "data: ")

	var parsed struct {
		Choices []struct {
			Delta struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(toolCallLine), &parsed); err != nil {
		t.Fatalf("unmarshal tool_call line %q: %v", toolCallLine, err)
	}

	if len(parsed.Choices) == 0 || len(parsed.Choices[0].Delta.ToolCalls) == 0 {
		t.Fatal("expected tool_calls in stream chunk")
	}
	tc := parsed.Choices[0].Delta.ToolCalls[0]
	if strings.Contains(tc.ID, "__ts__") {
		t.Errorf("stream tool call ID must not carry __ts__ suffix, got %s", tc.ID)
	}
	if got := GetGeminiThoughtSignature(tc.ID, "", ""); got != "xyz123sig" {
		t.Errorf("stored stream thought_signature = %q, want %q", got, "xyz123sig")
	}
}

func TestThoughtSignatureNoSignature(t *testing.T) {
	// When thought_signature is empty, ID should be clean
	geminiResp := `{
		"candidates": [{
			"content": {
				"parts": [{
					"functionCall": {
						"name": "test_fn",
						"args": {}
					}
				}]
			},
			"finishReason": "STOP"
		}],
		"usageMetadata": {"promptTokenCount": 1, "candidatesTokenCount": 1}
	}`

	openaiBytes, _, err := TranslateGeminiResponseToOpenAI([]byte(geminiResp))
	if err != nil {
		t.Fatalf("TranslateGeminiResponseToOpenAI: %v", err)
	}
	var resp struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(openaiBytes, &resp); err != nil {
		t.Fatalf("unmarshal the translated response: %v", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatal("the translated response has no choices")
	}

	tc := resp.Choices[0].Message.ToolCalls[0]
	if strings.Contains(tc.ID, "__ts__") {
		t.Errorf("no __ts__ expected when thought_signature is empty, got %s", tc.ID)
	}
}

func TestGeminiThoughtSignature(t *testing.T) {
	// Simulate the translation from OpenAI (derived from Anthropic tool_use) to Gemini
	openaiReq := `{
		"model": "gemini-3.5-flash",
		"messages": [
			{
				"role": "assistant",
				"content": "",
				"tool_calls": [
					{
						"id": "call_1__ts__test_signature",
						"type": "function",
						"function": {
							"name": "get_weather",
							"arguments": "{}"
						}
					}
				]
			}
		]
	}`

	geminiBytes, err := TranslateOpenAIToGemini([]byte(openaiReq))
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	var geminiReq struct {
		Contents []struct {
			Parts []GeminiPart `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(geminiBytes, &geminiReq); err != nil {
		t.Fatalf("unmarshal gemini request: %v", err)
	}

	if len(geminiReq.Contents) == 0 {
		t.Fatal("expected contents")
	}

	// The conversation is bracketed with user turns (NormalizeGeminiContents), so
	// the call is looked up across all of them rather than at a fixed index.
	var found bool
	for _, c := range geminiReq.Contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil && p.FunctionCall.Name == "get_weather" {
				found = true
				if p.ThoughtSignature != "test_signature" {
					t.Errorf("expected thought_signature to be 'test_signature', got: %q", p.ThoughtSignature)
				}
			}
		}
	}
	if !found {
		t.Fatal("expected get_weather functionCall")
	}
}

func TestThoughtSignatureBackfill(t *testing.T) {
	// A function call with no __ts__ transport (made by a non-Gemini model, or
	// the client dropped the id) must still be signed with the default so
	// Gemini thinking models don't 400.
	openaiReq := `{
		"model": "gemini-3.5-flash",
		"messages": [
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": "", "tool_calls": [{"id": "call_plain_0", "type": "function", "function": {"name": "ScheduleWakeup", "arguments": "{\"time\":\"2026-08-13T00:00:00Z\"}"}}]}
		],
		"tools": [{"type": "function", "function": {"name": "ScheduleWakeup", "description": "wake", "parameters": {"type": "object", "properties": {"time": {"type": "string"}}}}}]
	}`

	geminiBytes, err := TranslateOpenAIToGemini([]byte(openaiReq))
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	if !strings.Contains(string(geminiBytes), `"thoughtSignature":"`+DefaultThinkingSignature+`"`) {
		t.Errorf("unsigned functionCall must be backfilled with DefaultThinkingSignature, got: %s", geminiBytes)
	}
	if strings.Contains(string(geminiBytes), `"thought_signature"`) {
		t.Errorf("must emit camelCase thoughtSignature, got: %s", geminiBytes)
	}
}

func TestReasoningContentNotEmittedAsThoughtTrue(t *testing.T) {
	// When an assistant message has reasoning_content, it must NOT be emitted with "thought": true
	// in Gemini request history, because unsigned thought parts cause 400 "Corrupted thought signature".
	openaiReq := `{
		"model": "gemini-3.7-flash",
		"messages": [
			{"role": "user", "content": "hello"},
			{
				"role": "assistant",
				"content": "Here is the result",
				"reasoning_content": "I am thinking about hello...",
				"tool_calls": [
					{
						"id": "call_1__ts__sig123",
						"type": "function",
						"function": {"name": "test_tool", "arguments": "{}"}
					}
				]
			}
		]
	}`

	geminiBytes, err := TranslateOpenAIToGemini([]byte(openaiReq))
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	if strings.Contains(string(geminiBytes), `"thought":true`) || strings.Contains(string(geminiBytes), `"thought": true`) {
		t.Errorf("history assistant messages must not contain 'thought: true' without signature, got: %s", geminiBytes)
	}
	if !strings.Contains(string(geminiBytes), "Here is the result") {
		t.Errorf("expected content to be preserved, got: %s", geminiBytes)
	}
}

func TestThoughtSignatureStreamMultiChunk(t *testing.T) {
	// Verify that when a thought_signature arrives in a thinking chunk (chunk 1),
	// a subsequent functionCall chunk (chunk 2) with no thought_signature inherits
	// the signature from state.LastThoughtSignature.
	state := &GeminiStreamState{}

	// Chunk 1: Thinking with thought_signature
	chunk1 := `{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [{
					"text": "Thinking about search...",
					"thought": true,
					"thought_signature": "SIG_FROM_THINKING_CHUNK"
				}]
			},
			"index": 0
		}]
	}`

	_, err := TranslateGeminiChunkToOpenAI([]byte(chunk1), state)
	if err != nil {
		t.Fatalf("chunk1 failed: %v", err)
	}
	if state.LastThoughtSignature != "SIG_FROM_THINKING_CHUNK" {
		t.Errorf("expected LastThoughtSignature to be saved, got %q", state.LastThoughtSignature)
	}

	// Chunk 2: FunctionCall without thought_signature
	chunk2 := `{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [{
					"functionCall": {
						"name": "search_tool",
						"args": {"query": "golang"}
					}
				}]
			},
			"index": 0
		}]
	}`

	id := streamedToolCallID(t, chunk2, state)
	if strings.Contains(id, "__ts__") {
		t.Errorf("functionCall in chunk2 must not append __ts__ suffix, got: %s", id)
	}
	if got := GetGeminiThoughtSignature(id, "", ""); got != "SIG_FROM_THINKING_CHUNK" {
		t.Errorf("stored thoughtSignature from chunk1 = %q, want %q", got, "SIG_FROM_THINKING_CHUNK")
	}
}

func TestTranslateGeminiResponseToOpenAI_PropagatesThoughtSig(t *testing.T) {
	// In non-stream, if thought_signature is on the thinking part, it should propagate to functionCall
	geminiResp := `{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [
					{
						"text": "Let me think...",
						"thought": true,
						"thought_signature": "SIG_ON_THOUGHT_PART"
					},
					{
						"functionCall": {
							"name": "lookup",
							"args": {"id": 1}
						}
					}
				]
			},
			"finishReason": "STOP"
		}]
	}`

	openaiBytes, _, err := TranslateGeminiResponseToOpenAI([]byte(geminiResp))
	if err != nil {
		t.Fatalf("TranslateGeminiResponseToOpenAI failed: %v", err)
	}

	if strings.Contains(string(openaiBytes), "__ts__") {
		t.Errorf("functionCall tool_call id must not append __ts__ suffix, got: %s", string(openaiBytes))
	}
	id := firstToolCallID(t, openaiBytes)
	if got := GetGeminiThoughtSignature(id, "", ""); got != "SIG_ON_THOUGHT_PART" {
		t.Errorf("stored thought_signature from thought part = %q, want %q", got, "SIG_ON_THOUGHT_PART")
	}
}

func TestTranslateGeminiResponseToOpenAIWithSession_ScopedRoundTrip(t *testing.T) {
	ClearGeminiThoughtSignatures()
	sigA, sigB := strings.Repeat("A", 1900), strings.Repeat("B", 1900)
	resp := func(sig string) []byte {
		return []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_shared","name":"read_file","args":{}},"thoughtSignature":"` + sig + `"}]},"finishReason":"STOP"}]}`)
	}
	outA, _, err := TranslateGeminiResponseToOpenAIWithSession(resp(sigA), "sess-A", "claude-opus-4-6-thinking", "key-1")
	if err != nil {
		t.Fatalf("sess-A: %v", err)
	}
	if id := firstToolCallID(t, outA); id != "call_shared" || strings.Contains(id, "__ts__") || len(id) > 512 {
		t.Fatalf("tool call ID = %q (len %d), want clean call_shared", id, len(id))
	}
	_, _, _ = TranslateGeminiResponseToOpenAIWithSession(resp(sigB), "sess-B", "claude-opus-4-6-thinking", "key-1")
	reqBody := []byte(`{"model":"claude-opus-4-6-thinking","messages":[{"role":"assistant","content":"","tool_calls":[{"id":"call_shared","type":"function","function":{"name":"read_file","arguments":"{}"}}]}]}`)
	for _, tc := range []struct{ sess, want string }{{"sess-A", sigA}, {"sess-B", sigB}} {
		if gBytes, err := TranslateOpenAIToGeminiWithSession(reqBody, tc.sess, "key-1"); err != nil || !strings.Contains(string(gBytes), tc.want) {
			t.Errorf("%s replay missed stored sig (err=%v)", tc.sess, err)
		}
	}
	_, _, _ = TranslateGeminiResponseToOpenAIWithSession(resp(sigA), "", "gemini-3.8-flash", "key-A")
	_, _, _ = TranslateGeminiResponseToOpenAIWithSession(resp(sigB), "", "gemini-3.8-flash", "key-B")
	if GetGeminiThoughtSignature("call_shared", "", "gemini-3.8-flash", "key-A") != sigA || GetGeminiThoughtSignature("call_shared", "", "gemini-3.8-flash", "key-B") != sigB {
		t.Error("apiKey-scoped non-stream signatures did not isolate cleanly")
	}
}

func TestWrapForAntigravityPreservesThoughtSignature(t *testing.T) {
	geminiBody := []byte(`{"contents":[{"role":"model","parts":[{"thoughtSignature":"SIG123","functionCall":{"name":"get_weather","args":{}}}]}],"tools":[{"functionDeclarations":[{"name":"get_weather"}]}]}`)
	wrapped, err := WrapForAntigravity(geminiBody, "proj-1", "gemini-3.7-flash")
	if err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(string(wrapped), `"thoughtSignature":"SIG123"`) {
		t.Fatalf("expected thoughtSignature:SIG123 in wrapped output, got: %s", string(wrapped))
	}
}

func TestTranslateOpenAIToGemini_MultipleSystemMessagesPreserved(t *testing.T) {
	openaiJSON := []byte(`{
		"model": "gemini-2.5-flash",
		"messages": [
			{"role": "system", "content": "System instruction 1: behave well."},
			{"role": "system", "content": "System instruction 2: format as json."},
			{"role": "user", "content": "Hello"}
		]
	}`)

	geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	var req GeminiRequest
	if err := json.Unmarshal(geminiBytes, &req); err != nil {
		t.Fatalf("unmarshal translated request: %v", err)
	}

	if req.SystemInstruction == nil {
		t.Fatal("expected SystemInstruction to be populated")
	}
	if len(req.SystemInstruction.Parts) != 2 {
		t.Fatalf("expected 2 parts in SystemInstruction, got %d", len(req.SystemInstruction.Parts))
	}
	if req.SystemInstruction.Parts[0].Text != "System instruction 1: behave well." {
		t.Errorf("part 0 mismatch: %s", req.SystemInstruction.Parts[0].Text)
	}
	if req.SystemInstruction.Parts[1].Text != "System instruction 2: format as json." {
		t.Errorf("part 1 mismatch: %s", req.SystemInstruction.Parts[1].Text)
	}
}

func TestTranslateOpenAIToGemini_StopAndPenalties(t *testing.T) {
	t.Run("stop string-or-array and penalties carried into genConfig", func(t *testing.T) {
		openaiJSON := []byte(`{
			"model": "gemini-2.5-flash",
			"messages": [{"role": "user", "content": "Hello"}],
			"stop": ["\n\n", "END"],
			"frequency_penalty": 0.5,
			"presence_penalty": -0.2,
			"temperature": 0.7
		}`)

		geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
		if err != nil {
			t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
		}

		var req GeminiRequest
		if err := json.Unmarshal(geminiBytes, &req); err != nil {
			t.Fatalf("unmarshal translated request: %v", err)
		}
		var genConfig map[string]any
		if err := json.Unmarshal(req.GenerationConfig, &genConfig); err != nil {
			t.Fatalf("unmarshal generationConfig: %v", err)
		}

		stopSeqs, ok := genConfig["stopSequences"].([]any)
		if !ok || len(stopSeqs) != 2 {
			t.Fatalf("expected stopSequences [\"\\n\\n\",\"END\"], got %v", genConfig["stopSequences"])
		}
		if stopSeqs[0] != "\n\n" || stopSeqs[1] != "END" {
			t.Errorf("stopSequences mismatch: %v", stopSeqs)
		}
		if genConfig["frequencyPenalty"] != 0.5 {
			t.Errorf("expected frequencyPenalty 0.5, got %v", genConfig["frequencyPenalty"])
		}
		if genConfig["presencePenalty"] != -0.2 {
			t.Errorf("expected presencePenalty -0.2, got %v", genConfig["presencePenalty"])
		}
		if genConfig["temperature"] != 0.7 {
			t.Errorf("expected temperature 0.7, got %v", genConfig["temperature"])
		}
	})

	t.Run("stop as plain string", func(t *testing.T) {
		openaiJSON := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"Hi"}],"stop":"END"}`)
		geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
		if err != nil {
			t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
		}
		var req GeminiRequest
		if err := json.Unmarshal(geminiBytes, &req); err != nil {
			t.Fatalf("unmarshal translated request: %v", err)
		}
		if len(req.GenerationConfig) == 0 {
			t.Fatalf("expected non-empty generationConfig, got: %s", geminiBytes)
		}
		var genConfig map[string]any
		if err := json.Unmarshal(req.GenerationConfig, &genConfig); err != nil {
			t.Fatalf("unmarshal generationConfig: %v", err)
		}
		stopSeqs, ok := genConfig["stopSequences"].([]any)
		if !ok || len(stopSeqs) != 1 || stopSeqs[0] != "END" {
			t.Errorf("expected stopSequences [\"END\"], got %v", genConfig["stopSequences"])
		}
	})

	t.Run("body without stop and penalties omits the keys", func(t *testing.T) {
		openaiJSON := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"Hi"}]}`)
		geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
		if err != nil {
			t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
		}
		for _, key := range []string{"stopSequences", "frequencyPenalty", "presencePenalty"} {
			if strings.Contains(string(geminiBytes), `"`+key+`"`) {
				t.Errorf("expected %s to be absent, got: %s", key, geminiBytes)
			}
		}
	})
}

func TestTranslateOpenAIToGemini_ThinkingOutputFloor(t *testing.T) {
	t.Run("reasoning effort high with small max_tokens", func(t *testing.T) {
		openaiJSON := []byte(`{
			"model": "gemini-3.8-flash-high",
			"reasoning_effort": "high",
			"max_tokens": 1000,
			"messages": [{"role": "user", "content": "hi"}]
		}`)

		geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
		if err != nil {
			t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(geminiBytes, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}

		gc, ok := m["generationConfig"].(map[string]any)
		if !ok {
			t.Fatal("expected generationConfig")
		}
		tc, ok := gc["thinkingConfig"].(map[string]any)
		if !ok {
			t.Fatal("expected thinkingConfig")
		}
		// gemini-3.8 is a gemini-level model: thinkingLevel, not thinkingBudget.
		if tc["thinkingLevel"] != "high" {
			t.Errorf("thinkingLevel = %v, want high", tc["thinkingLevel"])
		}
		if maxTokens := gc["maxOutputTokens"].(float64); maxTokens != 65535 {
			t.Errorf("maxOutputTokens = %v, want floor 65535", maxTokens)
		}
	})

	t.Run("thinking budget explicit override", func(t *testing.T) {
		openaiJSON := []byte(`{
			"model": "gemini-2.5-pro",
			"thinking_budget": 4096,
			"max_tokens": 2048,
			"messages": [{"role": "user", "content": "hi"}]
		}`)

		geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
		if err != nil {
			t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(geminiBytes, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}

		gc := m["generationConfig"].(map[string]any)
		tc, ok := gc["thinkingConfig"].(map[string]any)
		if !ok {
			t.Fatal("expected thinkingConfig")
		}
		if tc["thinkingBudget"] != 4096.0 {
			t.Errorf("thinkingBudget = %v, want 4096", tc["thinkingBudget"])
		}
		// 4096 budget maps to level medium; floor 16384.
		if maxTokens := gc["maxOutputTokens"].(float64); maxTokens != 16384 {
			t.Errorf("maxOutputTokens = %v, want 16384", maxTokens)
		}
	})
}

func TestHardenAntigravityRequest_GuardsThinkingBudget(t *testing.T) {
	reqBody := []byte(`{
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
		"generationConfig": {
			"maxOutputTokens": 2048,
			"thinkingConfig": {
				"thinkingBudget": 4096,
				"includeThoughts": true
			}
		}
	}`)

	hardened := hardenAntigravityRequest(reqBody, "gemini-3-flash")
	var m map[string]any
	if err := json.Unmarshal(hardened, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	gc := m["generationConfig"].(map[string]any)
	maxTokens := gc["maxOutputTokens"].(float64)
	if maxTokens <= 4096 {
		t.Errorf("expected maxOutputTokens (%v) > 4096", maxTokens)
	}
}

func TestTranslateOpenAIToGemini_CarriesToolCallIDs(t *testing.T) {
	// Antigravity routes Claude through Vertex Anthropic, which rebuilds a
	// tool_use block per functionCall and rejects the request with
	// "tool_use.id: Field required" when the id is missing.
	openaiJSON := []byte(`{
		"model": "antigravity/claude-opus-4-6-thinking",
		"messages": [
			{"role": "user", "content": "List files."},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "call_abc123", "type": "function", "function": {"name": "bash", "arguments": "{\"command\":\"ls\"}"}}
			]},
			{"role": "tool", "tool_call_id": "call_abc123", "content": "file1.txt"},
			{"role": "user", "content": "How many files?"}
		]
	}`)

	geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}

	var req GeminiRequest
	if err := json.Unmarshal(geminiBytes, &req); err != nil {
		t.Fatalf("unmarshal translated request: %v", err)
	}

	var callID, respID string
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil && p.FunctionCall.Name == "bash" {
				callID = p.FunctionCall.ID
			}
			if p.FunctionResponse != nil && p.FunctionResponse.Name == "bash" {
				respID = p.FunctionResponse.ID
			}
		}
	}
	if callID != "call_abc123" {
		t.Errorf("functionCall id = %q, want %q", callID, "call_abc123")
	}
	if respID != "call_abc123" {
		t.Errorf("functionResponse id = %q, want %q", respID, "call_abc123")
	}
}

func TestTranslateOpenAIToGemini_ToolCallIDDropsThoughtSigSuffix(t *testing.T) {
	// The __ts__<sig> suffix is 9router-go's private transport for thought
	// signatures. It must not reach the wire nor break call/response pairing.
	openaiJSON := []byte(`{
		"model": "gemini-3.8-flash",
		"messages": [
			{"role": "user", "content": "Run it."},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "call_get_weather_0__ts__SIG123", "type": "function", "function": {"name": "get_weather", "arguments": "{}"}}
			]},
			{"role": "tool", "tool_call_id": "call_get_weather_0__ts__SIG123", "content": "sunny"}
		]
	}`)

	geminiBytes, err := TranslateOpenAIToGemini(openaiJSON)
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini failed: %v", err)
	}
	if strings.Contains(string(geminiBytes), "__ts__") {
		t.Fatalf("thought-signature transport suffix leaked into the Gemini body: %s", string(geminiBytes))
	}

	var req GeminiRequest
	if err := json.Unmarshal(geminiBytes, &req); err != nil {
		t.Fatalf("unmarshal translated request: %v", err)
	}

	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil && p.FunctionCall.ID != "call_get_weather_0" {
				t.Errorf("functionCall id = %q, want %q", p.FunctionCall.ID, "call_get_weather_0")
			}
			if p.FunctionResponse != nil && p.FunctionResponse.ID != "call_get_weather_0" {
				t.Errorf("functionResponse id = %q, want %q", p.FunctionResponse.ID, "call_get_weather_0")
			}
		}
	}
}
func TestTranslateGeminiChunkToOpenAI_DefersRoleAssistant(t *testing.T) {
	t.Run("empty prefill does not emit role assistant", func(t *testing.T) {
		state := &GeminiStreamState{}
		chunk := []byte(`{"candidates": [{"content": {"role": "model", "parts": []}}]}`)
		out, err := TranslateGeminiChunkToOpenAI(chunk, state)
		if err != nil {
			t.Fatalf("TranslateGeminiChunkToOpenAI failed: %v", err)
		}
		if out == nil {
			t.Fatal("expected non-nil output (message start)")
		}
		if strings.Contains(string(out), `"role":"assistant"`) {
			t.Errorf("role assistant must be deferred on empty prefill chunk, got: %s", out)
		}
	})

	t.Run("role assistant merges into first real content delta once", func(t *testing.T) {
		state := &GeminiStreamState{}
		// Chunk 1: empty prefill — role deferred
		chunk1 := []byte(`{"candidates": [{"content": {"parts": []}}]}`)
		if out, err := TranslateGeminiChunkToOpenAI(chunk1, state); err != nil {
			t.Fatalf("chunk1: %v", err)
		} else if strings.Contains(string(out), `"role":"assistant"`) {
			t.Errorf("chunk1 must not emit role assistant, got: %s", out)
		}
		// Chunk 2: real text — role assistant appears here, merged with content
		chunk2 := []byte(`{"candidates": [{"content": {"parts": [{"text": "hi"}]}}]}`)
		out, err := TranslateGeminiChunkToOpenAI(chunk2, state)
		if err != nil {
			t.Fatalf("chunk2: %v", err)
		}
		chunks := decodeOpenAISSE(t, out)
		var found bool
		for _, c := range chunks {
			choices, _ := c["choices"].([]any)
			if len(choices) == 0 {
				continue
			}
			choice, _ := choices[0].(map[string]any)
			delta, _ := choice["delta"].(map[string]any)
			if role, _ := delta["role"].(string); role == "assistant" {
				if content, _ := delta["content"].(string); content != "hi" {
					t.Errorf("role assistant should carry content, got delta %v", delta)
				}
				found = true
			}
		}
		if !found {
			t.Errorf("expected role assistant merged into first content chunk, got: %s", out)
		}
	})

	t.Run("premature EOF emits role assistant on terminal finish", func(t *testing.T) {
		state := &GeminiStreamState{}
		// No content ever arrives; the stream ends with finishReason STOP only.
		chunk3 := []byte(`{"candidates": [{"finishReason": "STOP"}]}`)
		out, err := TranslateGeminiChunkToOpenAI(chunk3, state)
		if err != nil {
			t.Fatalf("terminal chunk: %v", err)
		}
		chunks := decodeOpenAISSE(t, out)
		var terminal map[string]any
		for _, c := range chunks {
			choice, _ := c["choices"].([]any)
			if len(choice) > 0 {
				terminal = choice[0].(map[string]any)
			}
		}
		if terminal == nil {
			t.Fatalf("no choice chunk found in output: %s", out)
		}
		delta, _ := terminal["delta"].(map[string]any)
		if role, _ := delta["role"].(string); role != "assistant" {
			t.Errorf("terminal chunk must carry role assistant on premature EOF, got delta %v", delta)
		}
		if fr, _ := terminal["finish_reason"].(string); fr != "stop" {
			t.Errorf("expected finish_reason stop, got %q", fr)
		}
	})
}
