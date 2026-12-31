package translator

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"time"
)

// TranslateGeminiResponseToOpenAI converts a non-stream Gemini response to OpenAI format.
func TranslateGeminiResponseToOpenAI(geminiBody []byte) ([]byte, *OpenAIUsage, error) {
	return TranslateGeminiResponseToOpenAIWithSession(geminiBody, "", "")
}

// TranslateGeminiResponseToOpenAIWithSession converts a non-stream Gemini response and scopes thought signatures.
func TranslateGeminiResponseToOpenAIWithSession(geminiBody []byte, sessionID, model string, apiKeyID ...string) ([]byte, *OpenAIUsage, error) {
	var geminiResp GeminiResponse
	if err := json.Unmarshal(geminiBody, &geminiResp); err != nil {
		return nil, nil, fmt.Errorf("parse Gemini response: %w", err)
	}
	if len(geminiResp.Candidates) == 0 {
		if geminiResp.PromptFeedback == nil || geminiResp.PromptFeedback.BlockReason == "" {
			return nil, nil, fmt.Errorf("no candidates in Gemini response")
		}
		// A SAFETY/other prompt block answers with zero candidates. Relay it
		// as a valid completion with finish_reason content_filter instead of
		// an error that became a 502 with the block reason lost (issue #2940).
		blocked := map[string]any{
			"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   "gemini",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": ""},
				"finish_reason": "content_filter",
			}},
			"usage": map[string]any{
				"prompt_tokens":             0,
				"completion_tokens":         0,
				"cached_tokens":             0,
				"completion_tokens_details": map[string]any{"reasoning_tokens": 0},
			},
		}
		out, err := json.Marshal(blocked, json.Deterministic(true))
		if err != nil {
			return nil, nil, fmt.Errorf("marshal blocked completion: %w", err)
		}
		return out, &OpenAIUsage{}, nil
	}

	content := geminiResp.Candidates[0].Content
	finishReason := geminiResp.Candidates[0].FinishReason

	// Build OpenAI response
	var openaiContent string
	var reasoningContent string
	var toolCalls []OpenAIToolCall

	if content != nil {
		var lastSig string
		for _, part := range content.Parts {
			if part.ThoughtSignature != "" {
				lastSig = part.ThoughtSignature
			}
			if part.Text != "" && (part.Thought == nil || !*part.Thought) {
				if openaiContent != "" {
					openaiContent += part.Text
				} else {
					openaiContent = part.Text
				}
			}
			if part.Text != "" && part.Thought != nil && *part.Thought {
				reasoningContent += part.Text
			}
			if part.FunctionCall != nil {
				args, err := json.Marshal(part.FunctionCall.Args, json.Deterministic(true))
				if err != nil {
					args = []byte("{}")
				}
				fnName := UncloakToolName(part.FunctionCall.Name, nil)
				id := geminiToolCallID(part.FunctionCall.ID, fnName, len(toolCalls))
				StoreGeminiToolCallName(id, fnName, sessionID)
				sig := part.ThoughtSignature
				if sig == "" {
					sig = lastSig
				}
				if sig != "" {
					// Persist server-side: real Gemini signatures exceed 1000+ chars and violate client ID length caps.
					StoreGeminiThoughtSignature(id, sig, sessionID, model, apiKeyID...)
				}
				toolCalls = append(toolCalls, OpenAIToolCall{
					ID:   id,
					Type: "function",
					Function: OpenAIFunctionCall{
						Name:      fnName,
						Arguments: string(args),
					},
				})
			}
		}
	}

	// Map finish reason
	claudeStop := geminiFinishToOpenAI(finishReason)
	if len(toolCalls) > 0 {
		claudeStop = "tool_calls"
	}

	// Usage
	inputTokens, outputTokens, cachedTokens := 0, 0, 0
	reasoningTokens := 0
	if geminiResp.UsageMetadata != nil {
		inputTokens = geminiResp.UsageMetadata.PromptTokenCount
		outputTokens = geminiResp.UsageMetadata.CandidatesTokenCount
		cachedTokens = geminiResp.UsageMetadata.CachedContentTokenCount
		if cachedTokens == 0 {
			cachedTokens = geminiResp.UsageMetadata.CachedContentToken
		}
		if geminiResp.UsageMetadata.CandidatesTokenDetails != nil {
			reasoningTokens = geminiResp.UsageMetadata.CandidatesTokenDetails.ReasoningTokens
		}
	}

	usage := &OpenAIUsage{
		PromptTokens:     inputTokens,
		CompletionTokens: outputTokens,
		CachedTokens:     cachedTokens,
		CompletionTokensDetails: &CompletionTokensDetails{
			ReasoningTokens: reasoningTokens,
		},
	}
	resp := map[string]any{
		"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   "gemini",
		"choices": []map[string]any{{
			"index": 0,
			"message": map[string]any{
				"role":              "assistant",
				"content":           openaiContent,
				"reasoning_content": reasoningContent,
				"tool_calls":        toolCalls,
			},
			"finish_reason": claudeStop,
		}},
		"usage": map[string]any{
			"prompt_tokens":     inputTokens,
			"completion_tokens": outputTokens,
			"cached_tokens":     cachedTokens,
			"completion_tokens_details": map[string]any{
				"reasoning_tokens": reasoningTokens,
			},
		},
	}

	// Remove empty fields
	if reasoningContent == "" {
		delete(resp["choices"].([]map[string]any)[0]["message"].(map[string]any), "reasoning_content")
	}
	if len(toolCalls) == 0 {
		delete(resp["choices"].([]map[string]any)[0]["message"].(map[string]any), "tool_calls")
	}

	out, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return nil, nil, fmt.Errorf("marshal OpenAI response: %w", err)
	}
	return out, usage, nil
}

// TranslateGeminiChunkToOpenAI converts a Gemini SSE stream chunk to OpenAI SSE format.
func TranslateGeminiChunkToOpenAI(chunk []byte, state *GeminiStreamState) ([]byte, error) {
	if len(bytes.TrimSpace(chunk)) == 0 {
		return nil, nil
	}

	var geminiChunk GeminiStreamChunk
	if err := json.Unmarshal(chunk, &geminiChunk); err != nil {
		return nil, fmt.Errorf("parse Gemini stream chunk: %w", err)
	}

	blocked := len(geminiChunk.Candidates) == 0 && geminiChunk.UsageMetadata == nil &&
		geminiChunk.PromptFeedback != nil && geminiChunk.PromptFeedback.BlockReason != ""
	if len(geminiChunk.Candidates) == 0 && geminiChunk.UsageMetadata == nil && !blocked {
		return nil, nil
	}

	// Initialize state
	if state.MessageId == "" {
		state.MessageId = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if state.Model == "" {
		state.Model = "gemini"
	}

	var results []map[string]any

	// A prompt block arrives with zero candidates and no usage (issue #2940):
	// emit the terminal finish chunk so the client's stream closes with a
	// finish_reason instead of just ending. One frame — a blocked turn has no
	// content delta.
	if blocked {
		results = append(results, map[string]any{
			"id":      state.MessageId,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   state.Model,
			"choices": []map[string]any{
				{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": "content_filter",
				},
			},
		})
	}

	// First chunk setup
	if !blocked && !state.MessageStartSent {
		state.MessageStartSent = true
		results = append(results, map[string]any{
			"id":      state.MessageId,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   state.Model,
			"choices": []map[string]any{
				{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": nil,
				},
			},
		})
	}

	if len(geminiChunk.Candidates) > 0 {
		candidate := geminiChunk.Candidates[0]

		if candidate.Content != nil {
			for _, part := range candidate.Content.Parts {
				if part.ThoughtSignature != "" {
					state.LastThoughtSignature = part.ThoughtSignature
				}
				delta := map[string]any{}
				if part.Text != "" && (part.Thought == nil || !*part.Thought) {
					delta["content"] = part.Text
				}
				if part.Text != "" && part.Thought != nil && *part.Thought {
					delta["reasoning_content"] = part.Text
				}
				if part.FunctionCall != nil {
					args, err := json.Marshal(part.FunctionCall.Args, json.Deterministic(true))
					if err != nil {
						args = []byte("{}")
					}
					fnName := UncloakToolName(part.FunctionCall.Name, nil)
					id := geminiToolCallID(part.FunctionCall.ID, fnName, state.ToolCallCount)
					// The id is opaque (it may be Gemini's own token), so the tool
					// it belongs to is recorded rather than encoded in it: a client
					// that echoes only role:"tool" messages leaves the reverse
					// direction with nothing else to pair the result by. The index
					// in the generated form keeps parallel calls distinct —
					// UnixNano alone does not, it does not tick within a chunk.
					StoreGeminiToolCallName(id, fnName, state.SessionID)
					sig := part.ThoughtSignature
					if sig == "" {
						sig = state.LastThoughtSignature
					}
					if sig != "" {
						// Persist server-side; leave session empty when absent so StoreGeminiThoughtSignature scopes by APIKeyId.
						sigModel := state.SignatureModel
						if sigModel == "" {
							sigModel = state.Model
						}
						StoreGeminiThoughtSignature(id, sig, state.SessionID, sigModel, state.APIKeyId)
					}
					delta["tool_calls"] = []map[string]any{
						{
							"index": state.ToolCallCount,
							"id":    id,
							"type":  "function",
							"function": map[string]any{
								"name":      fnName,
								"arguments": string(args),
							},
						},
					}
					state.ToolCallCount++
				}
				if len(delta) > 0 {
					if !state.RoleSent {
						delta["role"] = "assistant"
						state.RoleSent = true
					}
					results = append(results, map[string]any{
						"id":      state.MessageId,
						"object":  "chat.completion.chunk",
						"created": time.Now().Unix(),
						"model":   state.Model,
						"choices": []map[string]any{
							{
								"index":         0,
								"delta":         delta,
								"finish_reason": nil,
							},
						},
					})
				}
			}
		}

		// Finish reason
		if candidate.FinishReason != "" {
			openAIStop := geminiFinishToOpenAI(candidate.FinishReason)

			if state.ToolCallCount > 0 && openAIStop == "stop" {
				openAIStop = "tool_calls"
			}

			inputTokens, outputTokens, cachedTokens := 0, 0, 0
			if geminiChunk.UsageMetadata != nil {
				inputTokens = geminiChunk.UsageMetadata.PromptTokenCount
				outputTokens = geminiChunk.UsageMetadata.CandidatesTokenCount
				cachedTokens = geminiChunk.UsageMetadata.CachedContentTokenCount
				if cachedTokens == 0 {
					cachedTokens = geminiChunk.UsageMetadata.CachedContentToken
				}
			}

			state.Usage = &OpenAIUsage{
				PromptTokens:     inputTokens,
				CompletionTokens: outputTokens,
				CachedTokens:     cachedTokens,
			}

			results = append(results, map[string]any{
				"id":      state.MessageId,
				"object":  "chat.completion.chunk",
				"created": time.Now().Unix(),
				"model":   state.Model,
				"choices": []map[string]any{
					{
						"index": 0,
						"delta": func() map[string]any {
							d := map[string]any{}
							if !state.RoleSent {
								d["role"] = "assistant"
								state.RoleSent = true
							}
							return d
						}(),
						"finish_reason": openAIStop,
					},
				},
				"usage": map[string]any{
					"prompt_tokens":     inputTokens,
					"completion_tokens": outputTokens,
					"cached_tokens":     cachedTokens,
					"total_tokens":      inputTokens + outputTokens,
				},
			})
		}
	}

	if geminiChunk.UsageMetadata != nil {
		inputTokens := geminiChunk.UsageMetadata.PromptTokenCount
		outputTokens := geminiChunk.UsageMetadata.CandidatesTokenCount
		cachedTokens := geminiChunk.UsageMetadata.CachedContentTokenCount
		if cachedTokens == 0 {
			cachedTokens = geminiChunk.UsageMetadata.CachedContentToken
		}
		state.Usage = &OpenAIUsage{
			PromptTokens:     inputTokens,
			CompletionTokens: outputTokens,
			CachedTokens:     cachedTokens,
		}
		if len(geminiChunk.Candidates) == 0 {
			results = append(results, map[string]any{
				"id":      state.MessageId,
				"object":  "chat.completion.chunk",
				"created": time.Now().Unix(),
				"model":   state.Model,
				"choices": []any{},
				"usage": map[string]any{
					"prompt_tokens":     inputTokens,
					"completion_tokens": outputTokens,
					"cached_tokens":     cachedTokens,
					"total_tokens":      inputTokens + outputTokens,
				},
			})
		}
	}

	if len(results) == 0 {
		return nil, nil
	}

	// Format as multiple SSE lines
	var buf bytes.Buffer
	for _, res := range results {
		payload, err := json.Marshal(res, json.Deterministic(true))
		if err != nil {
			continue
		}
		fmt.Fprintf(&buf, "data: %s\n\n", payload)
	}
	return buf.Bytes(), nil
}
