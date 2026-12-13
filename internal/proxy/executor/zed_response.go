package executor

// Zed's reply translation: folding the provider-native event streams into the
// single document a non-streaming client expects.

import (
	"bytes"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/proxy"
)

// zedBodyModel reads the model id out of the request body when the dispatch
// layer did not extract one.
func zedBodyModel(body []byte) string {
	var probe struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return ""
	}
	return probe.Model
}

// zedAggregateClaudeSSE folds an Anthropic event stream into the single
// Messages document a non-streaming client expects.
func zedAggregateClaudeSSE(raw []byte) ([]byte, error) {
	var (
		id, model, stopReason string
		usage                 = map[string]any{}
		blocks                = map[int]map[string]any{}
		order                 []int
		partials              = map[int]*strings.Builder{}
		sawAny                bool
		errRaw                []byte
	)

	_ = proxy.ScanStream(bytes.NewReader(raw), func(payload []byte) {
		if errRaw != nil {
			return
		}
		var event map[string]any
		if err := json.Unmarshal(payload, &event); err != nil {
			return
		}
		sawAny = true
		switch zedAsString(event["type"]) {
		case "error":
			errRaw = append([]byte(nil), payload...)
		case "message_start":
			msg, _ := event["message"].(map[string]any)
			id = zedAsString(msg["id"])
			model = zedAsString(msg["model"])
			if u, ok := msg["usage"].(map[string]any); ok {
				for k, v := range u {
					usage[k] = v
				}
			}
		case "content_block_start":
			index := zedAsInt(event["index"])
			block, _ := event["content_block"].(map[string]any)
			copied := make(map[string]any, len(block))
			for k, v := range block {
				copied[k] = v
			}
			blocks[index] = copied
			order = append(order, index)
			partials[index] = &strings.Builder{}
		case "content_block_delta":
			index := zedAsInt(event["index"])
			delta, _ := event["delta"].(map[string]any)
			block := blocks[index]
			if block == nil {
				block = map[string]any{"type": zedAsString(delta["type"])}
				blocks[index] = block
				order = append(order, index)
			}
			switch zedAsString(delta["type"]) {
			case "text_delta":
				block["text"] = zedAsString(block["text"]) + zedAsString(delta["text"])
			case "thinking_delta":
				block["thinking"] = zedAsString(block["thinking"]) + zedAsString(delta["thinking"])
			case "signature_delta":
				block["signature"] = zedAsString(delta["signature"])
			case "input_json_delta":
				if partials[index] == nil {
					partials[index] = &strings.Builder{}
				}
				partials[index].WriteString(zedAsString(delta["partial_json"]))
			}
		case "content_block_stop":
			index := zedAsInt(event["index"])
			builder := partials[index]
			if builder == nil || builder.Len() == 0 {
				return
			}
			var input any
			if err := json.Unmarshal([]byte(builder.String()), &input); err == nil {
				blocks[index]["input"] = input
			}
		case "message_delta":
			delta, _ := event["delta"].(map[string]any)
			if s := zedAsString(delta["stop_reason"]); s != "" {
				stopReason = s
			}
			if u, ok := event["usage"].(map[string]any); ok {
				for k, v := range u {
					usage[k] = v
				}
			}
		}
	})

	if errRaw != nil {
		return nil, &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: errRaw}
	}
	if !sawAny {
		return nil, proxy.UpstreamFailure(http.StatusBadGateway, proxy.NoCompletionInStream)
	}

	sort.Ints(order)
	content := make([]any, 0, len(order))
	for _, index := range order {
		block := blocks[index]
		if block == nil {
			continue
		}
		if zedAsString(block["type"]) == "tool_use" && block["input"] == nil {
			block["input"] = map[string]any{}
		}
		content = append(content, block)
	}

	message := map[string]any{
		"id":      id,
		"type":    "message",
		"role":    "assistant",
		"model":   model,
		"content": content,
	}
	if stopReason != "" {
		message["stop_reason"] = stopReason
	}
	if len(usage) > 0 {
		message["usage"] = usage
	}
	aggregated, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("zed: marshal aggregated claude response: %w", err)
	}
	return aggregated, nil
}

// zedResponsesJSONToChat converts a non-streamed Responses object into an
// OpenAI chat-completion document.
func zedResponsesJSONToChat(raw []byte) ([]byte, error) {
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("zed: parse responses body: %w", err)
	}

	var text strings.Builder
	var reasoning strings.Builder
	var toolCalls []any
	for _, itemRaw := range zedAsSlice(resp["output"]) {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			continue
		}
		switch zedAsString(item["type"]) {
		case "message":
			for _, partRaw := range zedAsSlice(item["content"]) {
				part, isMap := partRaw.(map[string]any)
				if !isMap {
					continue
				}
				text.WriteString(zedAsString(part["text"]))
			}
		case "reasoning":
			for _, partRaw := range zedAsSlice(item["summary"]) {
				part, isMap := partRaw.(map[string]any)
				if !isMap {
					continue
				}
				reasoning.WriteString(zedAsString(part["text"]))
			}
		case "function_call":
			toolCalls = append(toolCalls, map[string]any{
				"id":   zedAsString(item["call_id"]),
				"type": "function",
				"function": map[string]any{
					"name":      zedAsString(item["name"]),
					"arguments": zedAsString(item["arguments"]),
				},
			})
		}
	}

	message := map[string]any{"role": "assistant", "content": text.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
	}

	created := time.Now().Unix()
	completion := map[string]any{
		"id":      zedAsString(resp["id"]),
		"object":  "chat.completion",
		"created": created,
		"model":   zedAsString(resp["model"]),
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": zedResponsesFinishReason(resp, len(toolCalls) > 0),
		}},
	}
	if usage, ok := resp["usage"].(map[string]any); ok {
		chatUsage := map[string]any{}
		if v := zedAsInt(usage["input_tokens"]); v > 0 {
			chatUsage["prompt_tokens"] = v
		}
		if v := zedAsInt(usage["output_tokens"]); v > 0 {
			chatUsage["completion_tokens"] = v
		}
		if v := zedAsInt(usage["total_tokens"]); v > 0 {
			chatUsage["total_tokens"] = v
		}
		if len(chatUsage) > 0 {
			completion["usage"] = chatUsage
		}
	}
	if id := zedAsString(completion["id"]); id == "" {
		completion["id"] = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if model := zedAsString(completion["model"]); model == "" {
		delete(completion, "model")
	}
	converted, err := json.Marshal(completion)
	if err != nil {
		return nil, fmt.Errorf("zed: marshal chat completion: %w", err)
	}
	return converted, nil
}

// zedResponsesFinishReason maps a Responses status/incomplete reason onto the
// chat-completions finish_reason vocabulary.
func zedResponsesFinishReason(resp map[string]any, hasToolCalls bool) string {
	if hasToolCalls {
		return "tool_calls"
	}
	if zedAsString(resp["status"]) == "incomplete" {
		if details, ok := resp["incomplete_details"].(map[string]any); ok {
			if zedAsString(details["reason"]) == "max_output_tokens" {
				return "length"
			}
		}
		return "length"
	}
	return "stop"
}
