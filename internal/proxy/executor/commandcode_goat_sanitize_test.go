package executor

import (
	json "encoding/json/v2"
	"testing"
)

func TestSanitizeCommandcodeGoatChatBody_NullAndArrayContent(t *testing.T) {
	input := []byte(`{
		"model": "deepseek/deepseek-v4.1-flash",
		"messages": [
			{"role": "system", "content": null},
			{"role": "user", "content": null},
			{"role": "user", "content": []},
			{"role": "assistant", "content": null, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "test", "arguments": "{}"}}]},
			{"role": "tool", "tool_call_id": "c1", "content": null},
			{"role": "tool", "tool_call_id": "c1", "content": []},
			{"role": "user", "content": [{"type": "tool_result", "content": "stdout_res"}]},
			{"role": "user", "content": [{"type": "text", "text": "normal text"}]}
		]
	}`)

	cleaned := sanitizeCommandcodeGoatChatBody(input)

	var req struct {
		Messages []struct {
			Role       string `json:"role"`
			Content    any    `json:"content"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(cleaned, &req); err != nil {
		t.Fatalf("unmarshal cleaned body: %v", err)
	}

	if len(req.Messages) != 5 {
		t.Fatalf("expected 5 messages (empty system and user turns dropped), got %d", len(req.Messages))
	}

	// 0: assistant null with tool_calls -> keeps nil
	if req.Messages[0].Role != "assistant" || req.Messages[0].Content != nil {
		t.Errorf("msg[0] = %+v, want assistant with nil content", req.Messages[0])
	}
	// 1: tool null -> ""
	if req.Messages[1].Role != "tool" || req.Messages[1].Content != "" {
		t.Errorf("msg[1] = %+v, want tool with empty string", req.Messages[1])
	}
	// 2: tool [] -> ""
	if req.Messages[2].Role != "tool" || req.Messages[2].Content != "" {
		t.Errorf("msg[2] = %+v, want tool with empty string", req.Messages[2])
	}
	// 3: user with tool_result converted to text
	parts, ok := req.Messages[3].Content.([]any)
	if !ok || len(parts) == 0 {
		t.Fatalf("msg[3] content not non-empty array: %v", req.Messages[3].Content)
	}
	partMap := parts[0].(map[string]any)
	if partMap["type"] != "text" || partMap["text"] != "stdout_res" {
		t.Errorf("msg[3] part[0] = %+v, want text: stdout_res", partMap)
	}
	// 4: normal user text preserved
	if req.Messages[4].Role != "user" {
		t.Errorf("msg[4] role = %q, want user", req.Messages[4].Role)
	}
}

func TestSanitizeCommandcodeGoatChatBody_DropsEmptyStringUserAndSystem(t *testing.T) {
	input := []byte(`{
		"model": "meta/muse-ember",
		"messages": [
			{"role": "system", "content": ""},
			{"role": "user"},
			{"role": "user", "content": ""},
			{"role": "user", "content": "hi"}
		]
	}`)
	cleaned := sanitizeCommandcodeGoatChatBody(input)
	var req struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(cleaned, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(req.Messages) != 1 || req.Messages[0]["content"] != "hi" {
		t.Fatalf("messages = %+v, want only non-empty user message", req.Messages)
	}
}

// The chat lane rejects reasoning_effort "none" with 400 (`expected one of
// "off"|"low"|...`) and muse-ember refuses "off" too, so "none" is dropped;
// other levels pass unchanged.
func TestSanitizeCommandcodeGoatChatBody_EffortNoneDropped(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`, ""},
		{`{"reasoning_effort":"none"}`, ""},
		{`{"reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`, "high"},
	} {
		var req map[string]any
		if err := json.Unmarshal(sanitizeCommandcodeGoatChatBody([]byte(tc.in)), &req); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.in, err)
		}
		got, has := req["reasoning_effort"]
		if tc.want == "" && has {
			t.Errorf("%s: reasoning_effort = %v, want absent", tc.in, got)
		}
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: reasoning_effort = %v, want %q", tc.in, got, tc.want)
		}
	}
	untouched := []byte(`{"reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`)
	if got := sanitizeCommandcodeGoatChatBody(untouched); string(got) != string(untouched) {
		t.Errorf("body without a fix was re-marshalled: %s", got)
	}
}
