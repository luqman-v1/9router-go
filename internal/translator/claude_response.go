package translator

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// ClaudeToOpenAIStreamState holds streaming translation state from Claude to OpenAI format.
type ClaudeToOpenAIStreamState struct {
	MessageID         string
	Model             string
	Created           int64
	RoleSent          bool
	FinishReasonSent  bool
	FinishReason      string
	NextToolCallIndex int
	ToolCalls         map[int]*ClaudeStreamToolCall // key: block_index
	Usage             *OpenAIUsage

	// structuredTextBlocks marks block indices whose tool_use is the
	// gateway's forced structured-output tool (StructuredOutputTool),
	// rewritten to text so the JSON lands in message.content (key:
	// block_index).
	structuredTextBlocks map[int]bool
}

// modelUnknown is what a Messages stream that omits `model` falls back to
// when the request did not name one either. It is a placeholder, not a claim
// about which model answered: a real model id hardcoded here outlives the
// model it names, and the client echoes it in every chunk.
const modelUnknown = "unknown"

// ClaudeStreamToolCall tracks an in-flight tool call block.
type ClaudeStreamToolCall struct {
	Index int
	ID    string
	Name  string
	// StreamedInput records that at least one input_json_delta arrived for
	// this block. A tool that takes no input sends none, so its streamed
	// arguments stay "" — which OpenAI clients reject when they parse them
	// as JSON. content_block_stop closes such a call with "{}".
	StreamedInput bool
}

// TranslateClaudeChunkToOpenAI converts a single Claude SSE payload into OpenAI SSE format chunk(s).
func TranslateClaudeChunkToOpenAI(payload []byte, state *ClaudeToOpenAIStreamState) ([]byte, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, nil
	}

	var raw map[string]any
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, nil // ignore non-json or malformed SSE line (e.g. ping)
	}

	eventType, _ := raw["type"].(string)
	if eventType == "" || eventType == "ping" {
		return nil, nil
	}

	if state.Created == 0 {
		state.Created = time.Now().Unix()
	}
	if state.ToolCalls == nil {
		state.ToolCalls = make(map[int]*ClaudeStreamToolCall)
	}

	var buf bytes.Buffer

	writeChunk := func(delta map[string]any, finishReason *string, usage *OpenAIUsage) {
		chunkObj := map[string]any{
			"id":      state.MessageID,
			"object":  "chat.completion.chunk",
			"created": state.Created,
			"model":   state.Model,
			"choices": []map[string]any{
				{
					"index":         0,
					"delta":         delta,
					"finish_reason": finishReason,
				},
			},
		}
		if usage != nil {
			chunkObj["usage"] = usage
		}
		data, err := json.Marshal(chunkObj)
		if err == nil {
			buf.WriteString("data: ")
			buf.Write(data)
			buf.WriteString("\n\n")
		}
	}

	switch eventType {
	case "message_start":
		msg, _ := raw["message"].(map[string]any)
		if msg != nil {
			id, _ := msg["id"].(string)
			if id != "" {
				state.MessageID = "chatcmpl-" + id
			}
			model, _ := msg["model"].(string)
			if model != "" {
				state.Model = model
			}
			if u, ok := msg["usage"].(map[string]any); ok {
				rawUsage, err := json.Marshal(u)
				if err == nil {
					cached := CachedTokensFromJSON(rawUsage)
					cacheCreate := usageInt(u["cache_creation_input_tokens"])
					// A gateway that nests the write instead of reporting the
					// flat Anthropic key still has to have it counted.
					if n, ok := cacheCreationTokensFromUsage(rawUsage); ok {
						cacheCreate = n
					}
					cache5m, cache1h := claudeCacheCreationFromMap(u["cache_creation"])
					state.Usage = NormalizeClaudeUsage(&OpenAIUsage{
						PromptTokens:               usageInt(u["input_tokens"]),
						CachedTokens:               cached,
						CacheCreationInputTokens:   cacheCreate,
						CacheCreation5mInputTokens: cache5m,
						CacheCreation1hInputTokens: cache1h,
					})
				}
			}
		}
		if state.MessageID == "" {
			state.MessageID = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
		}
		if state.Model == "" {
			state.Model = modelUnknown
		}
		if !state.RoleSent {
			state.RoleSent = true
			writeChunk(map[string]any{"role": "assistant"}, nil, nil)
		}

	case "content_block_start":
		idxVal, _ := raw["index"].(float64)
		blockIdx := int(idxVal)
		block, _ := raw["content_block"].(map[string]any)
		if block != nil {
			bType, _ := block["type"].(string)
			if bType == "tool_use" {
				if name, _ := block["name"].(string); name == StructuredOutputTool {
					// The gateway's forced structured-output tool, not a client
					// tool: rewrite the block to text so the JSON lands in
					// message.content.
					if state.structuredTextBlocks == nil {
						state.structuredTextBlocks = make(map[int]bool)
					}
					state.structuredTextBlocks[blockIdx] = true
					writeChunk(map[string]any{"content": ""}, nil, nil)
				} else {
					callIdx := state.NextToolCallIndex
					state.NextToolCallIndex++
					toolID, _ := block["id"].(string)
					toolName, _ := block["name"].(string)
					state.ToolCalls[blockIdx] = &ClaudeStreamToolCall{
						Index: callIdx,
						ID:    toolID,
						Name:  toolName,
					}
					writeChunk(map[string]any{
						"tool_calls": []map[string]any{
							{
								"index": callIdx,
								"id":    toolID,
								"type":  "function",
								"function": map[string]any{
									"name":      toolName,
									"arguments": "",
								},
							},
						},
					}, nil, nil)
				}
			}
		}

	case "content_block_delta":
		idxVal, _ := raw["index"].(float64)
		blockIdx := int(idxVal)
		delta, _ := raw["delta"].(map[string]any)
		if delta != nil {
			dType, _ := delta["type"].(string)
			switch dType {
			case "text_delta":
				if text, ok := delta["text"].(string); ok && text != "" {
					writeChunk(map[string]any{"content": text}, nil, nil)
				}
			case "thinking_delta":
				if thinking, ok := delta["thinking"].(string); ok && thinking != "" {
					writeChunk(map[string]any{"reasoning_content": thinking}, nil, nil)
				}
			case "input_json_delta":
				if partial, ok := delta["partial_json"].(string); ok {
					if tc, exists := state.ToolCalls[blockIdx]; exists {
						tc.StreamedInput = true
						writeChunk(map[string]any{
							"tool_calls": []map[string]any{
								{
									"index": tc.Index,
									"id":    tc.ID,
									"function": map[string]any{
										"arguments": partial,
									},
								},
							},
						}, nil, nil)
					} else if state.structuredTextBlocks != nil && state.structuredTextBlocks[blockIdx] {
						// Unwrapped structured-output block: the JSON lands in
						// message.content, not in a tool call.
						writeChunk(map[string]any{"content": partial}, nil, nil)
					}
				}
			}
		}

	case "content_block_stop":
		// A tool that takes no input streams no input_json_delta, so its
		// arguments are still "". OpenAI clients parse the accumulated
		// arguments as JSON and reject "" (the non-streaming path already
		// sends "{}"), so close it as an empty object. Mirrors upstream
		// decolua/9router f597cd2d.
		idxVal, _ := raw["index"].(float64)
		blockIdx := int(idxVal)
		if tc, exists := state.ToolCalls[blockIdx]; exists && !tc.StreamedInput {
			tc.StreamedInput = true // close once, even if the event repeats
			writeChunk(map[string]any{
				"tool_calls": []map[string]any{
					{
						"index": tc.Index,
						"id":    tc.ID,
						"function": map[string]any{
							"arguments": "{}",
						},
					},
				},
			}, nil, nil)
		}

	case "message_delta":
		if u, ok := raw["usage"].(map[string]any); ok {
			outTokens, _ := u["output_tokens"].(float64)
			if state.Usage == nil {
				state.Usage = &OpenAIUsage{}
			}
			state.Usage.CompletionTokens = int(outTokens)
		}
		if delta, ok := raw["delta"].(map[string]any); ok {
			if stopReason, ok := delta["stop_reason"].(string); ok && stopReason != "" {
				finishReason := "stop"
				switch stopReason {
				case "tool_use":
					finishReason = "tool_calls"
					if len(state.structuredTextBlocks) > 0 {
						// The only tool was the gateway's forced
						// structured-output tool, unwrapped to text: the turn
						// is a normal answer, not a tool call.
						finishReason = "stop"
					}
				case "max_tokens":
					finishReason = "length"
				case "end_turn", "stop_sequence":
					finishReason = "stop"
				case "refusal":
					// A refusal is a blocked turn, not a clean stop: without
					// this mapping the client sees finish_reason "stop" with
					// an empty message, indistinguishable from a real answer
					// (parity with decolua/9router#4210).
					finishReason = "content_filter"
				}
				// A refusal carries no content blocks at all. Surface
				// Anthropic's own explanation as message text so the client
				// shows *why* the turn is empty instead of a blank reply.
				if stopReason == "refusal" {
					if details, ok := delta["stop_details"].(map[string]any); ok {
						if explanation, ok := details["explanation"].(string); ok && explanation != "" {
							writeChunk(map[string]any{"content": explanation}, nil, nil)
						}
					}
				}
				state.FinishReason = finishReason
				state.FinishReasonSent = true
				writeChunk(map[string]any{}, &finishReason, state.Usage)
			}
		}

	case "message_stop":
		if !state.FinishReasonSent {
			finishReason := state.FinishReason
			if finishReason == "" {
				if len(state.ToolCalls) > 0 {
					finishReason = "tool_calls"
				} else {
					finishReason = "stop"
				}
			}
			state.FinishReasonSent = true
			writeChunk(map[string]any{}, &finishReason, state.Usage)
		}
		buf.WriteString("data: [DONE]\n\n")
	}

	if buf.Len() == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// claudeCacheCreationFromMap reads the per-window cache-write split out of a
// decoded usage map. A chunk without the object yields (0, 0), which the
// dashboard renders as "not reported" rather than "no 5-minute write".
func claudeCacheCreationFromMap(raw any) (int, int) {
	m, ok := raw.(map[string]any)
	if !ok {
		return 0, 0
	}
	return usageInt(m["ephemeral_5m_input_tokens"]), usageInt(m["ephemeral_1h_input_tokens"])
}

func usageInt(value any) int {
	switch n := value.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

// TranslateClaudeResponseToOpenAI converts a non-streaming Claude Messages JSON response to OpenAI format.
func TranslateClaudeResponseToOpenAI(claudeBody []byte) ([]byte, error) {
	var raw struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Role    string `json:"role"`
		Model   string `json:"model"`
		Content []struct {
			Type     string         `json:"type"`
			Text     string         `json:"text,omitempty"`
			Thinking string         `json:"thinking,omitempty"`
			ID       string         `json:"id,omitempty"`
			Name     string         `json:"name,omitempty"`
			Input    jsontext.Value `json:"input,omitempty"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			InputTokens              int                  `json:"input_tokens"`
			OutputTokens             int                  `json:"output_tokens"`
			CacheReadInputTokens     int                  `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int                  `json:"cache_creation_input_tokens"`
			CacheCreation            *claudeCacheCreation `json:"cache_creation"`
		} `json:"usage"`
	}

	if err := json.Unmarshal(claudeBody, &raw); err != nil {
		return nil, fmt.Errorf("unmarshal Claude response: %w", err)
	}

	var contentBuilder strings.Builder
	var reasoningBuilder strings.Builder
	var toolCalls []map[string]any
	// structuredUnwrapped is set when a content block is the gateway's forced
	// structured-output tool (CarryClaudeStructuredOutput): its JSON input is
	// rewritten into message.content instead of a tool call.
	structuredUnwrapped := false

	for _, block := range raw.Content {
		switch block.Type {
		case "text":
			contentBuilder.WriteString(block.Text)
		case "thinking":
			reasoningBuilder.WriteString(block.Thinking)
		case "tool_use":
			if block.Name == StructuredOutputTool {
				argsStr := string(block.Input)
				if argsStr == "" {
					argsStr = "{}"
				}
				contentBuilder.WriteString(argsStr)
				structuredUnwrapped = true
				continue
			}
			argsStr := string(block.Input)
			if argsStr == "" {
				argsStr = "{}"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   block.ID,
				"type": "function",
				"function": map[string]any{
					"name":      block.Name,
					"arguments": argsStr,
				},
			})
		}
	}

	finishReason := "stop"
	switch raw.StopReason {
	case "tool_use":
		finishReason = "tool_calls"
		if structuredUnwrapped {
			// The only tool was the gateway's forced structured-output tool,
			// unwrapped to text: the turn is a normal answer, not a tool call.
			finishReason = "stop"
		}
	case "max_tokens":
		finishReason = "length"
	case "end_turn", "stop_sequence":
		finishReason = "stop"
	case "refusal":
		// Blocked turn, not a clean stop (parity with decolua/9router#4210).
		finishReason = "content_filter"
	}

	msgObj := map[string]any{
		"role":    "assistant",
		"content": contentBuilder.String(),
	}
	if reasoningBuilder.Len() > 0 {
		msgObj["reasoning_content"] = reasoningBuilder.String()
	}
	if len(toolCalls) > 0 {
		msgObj["tool_calls"] = toolCalls
	}

	cacheCreate := raw.Usage.CacheCreationInputTokens
	var rawEnv struct {
		Usage jsontext.Value `json:"usage"`
	}
	if json.Unmarshal(claudeBody, &rawEnv) == nil {
		if n, ok := cacheCreationTokensFromUsage(rawEnv.Usage); ok {
			cacheCreate = n
		}
	}
	usage := NormalizeClaudeUsage(&OpenAIUsage{
		PromptTokens:             raw.Usage.InputTokens,
		CompletionTokens:         raw.Usage.OutputTokens,
		CachedTokens:             raw.Usage.CacheReadInputTokens,
		CacheCreationInputTokens: cacheCreate,
	})
	raw.Usage.CacheCreation.apply(usage)
	respObj := map[string]any{
		"id":      "chatcmpl-" + raw.ID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   raw.Model,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       msgObj,
				"finish_reason": finishReason,
			},
		},
		"usage": map[string]any{
			"prompt_tokens":               usage.PromptTokens,
			"completion_tokens":           usage.CompletionTokens,
			"total_tokens":                usage.PromptTokens + usage.CompletionTokens,
			"cached_tokens":               usage.GetCachedTokens(),
			"cache_creation_input_tokens": usage.CacheCreationInputTokens,
		},
	}

	return json.Marshal(respObj)
}
