package semanticcache

import (
	"testing"

	"9router/proxy/internal/translator"
)

func assistantMessage(reasoning, toolCallID string, calls []translator.OpenAIToolCall) translator.OpenAIMessage {
	return translator.OpenAIMessage{
		Role:             "assistant",
		Content:          "done",
		ReasoningContent: reasoning,
		ToolCallID:       toolCallID,
		ToolCalls:        calls,
	}
}

func toolCall(name, args string) []translator.OpenAIToolCall {
	return []translator.OpenAIToolCall{
		{ID: "call-1", Type: "function", Function: translator.OpenAIFunctionCall{Name: name, Arguments: args}},
	}
}

func messageRequest(msg translator.OpenAIMessage) *translator.OpenAIRequest {
	return &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{msg},
	}
}

// A cached answer is only valid for the exact conversation that produced it.
// The message loop in BuildCacheKey hashes role and content, so two assistant
// turns that carry different reasoning, a different tool-call payload, or a
// different tool-result id currently collide and serve each other's response.
func TestBuildCacheKeySeparatesMessageToolCallsAndReasoning(t *testing.T) {
	if a, b := BuildCacheKey("", messageRequest(assistantMessage("reason-a", "", toolCall("fetch", `{"a":1}`))), nil, ""),
		BuildCacheKey("", messageRequest(assistantMessage("reason-b", "", toolCall("fetch", `{"a":1}`))), nil, ""); a == b {
		t.Errorf("reasoning content did not change the cache key")
	}
	if a, b := BuildCacheKey("", messageRequest(assistantMessage("reason", "", toolCall("fetch", `{"a":1}`))), nil, ""),
		BuildCacheKey("", messageRequest(assistantMessage("reason", "", toolCall("fetch", `{"a":2}`))), nil, ""); a == b {
		t.Errorf("tool calls did not change the cache key")
	}
	if a, b := BuildCacheKey("", messageRequest(assistantMessage("reason", "call-1", toolCall("fetch", `{"a":1}`))), nil, ""),
		BuildCacheKey("", messageRequest(assistantMessage("reason", "call-2", toolCall("fetch", `{"a":1}`))), nil, ""); a == b {
		t.Errorf("tool call id did not change the cache key")
	}
}
