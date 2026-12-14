package executor

import (
	json "encoding/json/v2"
	"fmt"
	"strings"

	"9router/proxy/internal/translator"
)

func EnsureClaudeMessages(body []byte, model string) []byte {
	return ensureMessagesMaxTokens(body, model)
}

// EnsureClaudeMessagesFor is EnsureClaudeMessages for a Claude-shaped lane
// that is not Anthropic itself (minimax-code, opencode-zen, ...): provider
// selects the capability row that decides the thinking format.
func EnsureClaudeMessagesFor(body []byte, provider, model string) []byte {
	return ensureMessagesFor(body, provider, model)
}

// ensureMessagesMaxTokens converts an incoming request (OpenAI or Claude) into a spec-compliant
// Claude Messages API request payload:
// - Guarantees positive integer max_tokens (fallback from max_completion_tokens or default 4096)
// - Converts OpenAI tools [{type: "function", function: {name, description, parameters}}] to Claude [{name, description, input_schema}]
// - Converts OpenAI tool_choice to Claude format
// - Extracts role: "system" from messages into top-level system prompt
// - Converts assistant tool_calls to tool_use blocks and role: "tool" to user tool_result blocks
// - Merges consecutive same-role messages to uphold Claude alternating role invariant
// - Strips OpenAI-only fields like stream_options, store, max_completion_tokens, reasoning_effort
func ensureMessagesMaxTokens(body []byte, model string) []byte {
	return ensureMessagesFor(body, "claude", model)
}

func ensureMessagesFor(body []byte, provider, model string) []byte {
	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		return body
	}
	if model != "" {
		reqMap["model"] = model
	}

	// 1. max_tokens
	maxTokensVal := 0
	if mt, ok := reqMap["max_tokens"]; ok && mt != nil {
		switch v := mt.(type) {
		case float64:
			maxTokensVal = int(v)
		case int:
			maxTokensVal = v
		case int64:
			maxTokensVal = int(v)
		}
	}
	if maxTokensVal <= 0 {
		if mct, ok := reqMap["max_completion_tokens"]; ok && mct != nil {
			switch v := mct.(type) {
			case float64:
				maxTokensVal = int(v)
			case int:
				maxTokensVal = v
			case int64:
				maxTokensVal = int(v)
			}
		}
	}
	if maxTokensVal <= 0 {
		maxTokensVal = 4096
	}
	reqMap["max_tokens"] = maxTokensVal
	delete(reqMap, "max_completion_tokens")

	// 2. tools: convert OpenAI tools to Claude {name, description, input_schema}
	if tools, ok := reqMap["tools"].([]any); ok && len(tools) > 0 {
		reqMap["tools"] = convertOpenAIToolsToClaude(tools)
	}

	// 3. tool_choice: convert OpenAI tool_choice to Claude format
	if tc, ok := reqMap["tool_choice"]; ok && tc != nil {
		if convertedTC := convertToolChoiceToClaude(tc); convertedTC != nil {
			reqMap["tool_choice"] = convertedTC
		} else {
			delete(reqMap, "tool_choice")
		}
	}

	// 3b. parallel_tool_calls is OpenAI's single-tool-call policy; Claude
	// spells it as a flag on tool_choice. Without tools there is nothing to
	// restrict, so the flag would only add noise (#4581). Either way the
	// OpenAI-only key is stripped, as step 5 does for other foreign fields.
	if ptc, hasPTC := reqMap["parallel_tool_calls"]; hasPTC {
		if ptc == false && hasClaudeTools(reqMap) {
			reqMap["tool_choice"] = withDisabledParallelToolUse(reqMap["tool_choice"])
		}
		delete(reqMap, "parallel_tool_calls")
	}

	// 4. messages & system
	if msgs, ok := reqMap["messages"].([]any); ok && len(msgs) > 0 {
		extractedSys, claudeMsgs := convertOpenAIMessagesToClaude(msgs)
		reqMap["messages"] = cleanupConvertedClaudeMessages(body, claudeMsgs)
		if extractedSys != "" {
			if existingSys, ok := reqMap["system"].(string); ok && existingSys != "" {
				reqMap["system"] = existingSys + "\n\n" + extractedSys
			} else if reqMap["system"] == nil {
				reqMap["system"] = extractedSys
			}
		}
	}

	// 5. Clean OpenAI-specific fields that strict Claude API rejects.
	// Claude returns thinking text only with thinking.display "summarized", a
	// field OpenAI has no equivalent for, so the client's ask cannot survive
	// translation on its own — capture it into the Claude field first.
	// (upstream thinkingUnified captureThinking)
	applyClaudeThinkingDisplay(reqMap)
	applyClaudeThinkingType(reqMap, provider, model)
	SanitizeClaudeThinking(reqMap)
	applyClaudeThinkingOffAndToolChoice(reqMap, provider, model)
	enforceClaudeThinkingSampling(reqMap)
	// top_k is deprecated on current Claude models and never sent by Claude
	// Code; Anthropic answers HTTP 400 when a client forwards it (upstream
	// sanitizeClaudeRequestParams, decolua/9router 85e9243f).
	delete(reqMap, "top_k")
	delete(reqMap, "stream_options")
	delete(reqMap, "store")
	delete(reqMap, "reasoning_effort")
	delete(reqMap, "n")

	// MiniMax exposes a Claude-compatible endpoint but rejects Anthropic's extended
	// output_config parameter with a generic 400 "invalid params" (upstream #820).
	// M4 accepts output_config.effort, so it keeps the knob (upstream 7bf4dac6).
	if (provider == "minimax" || provider == "minimax-cn") && model != "MiniMax-M4" {
		delete(reqMap, "output_config")
	}
	// 6. Carry an OpenAI response_format onto the Claude request. It is an
	// OpenAI-only field the strict Claude API rejects, and dropping it silently
	// turns a structured-output ask into free text. Runs last, after every
	// tool/tool_choice/thinking normalization above, so its decision (forced
	// tool vs system-prompt instruction) is made on the final request state.
	translator.CarryClaudeStructuredOutput(reqMap)

	updated, err := marshalStable(reqMap)
	if err != nil {
		return body
	}
	return updated
}

// enforceClaudeThinkingSampling ensures that when Claude thinking is enabled,
// temperature is pinned to 1.0 only if a sampling parameter (temperature or top_p)
// was present in the request. If neither was sent, temperature remains unset so newer
// models don't reject the request with "temperature is deprecated" (OmniRoute #18639).

// cleanupConvertedClaudeMessages applies the Messages-API content rule to a
// conversation this package built itself.
//
// The OpenAI to Claude conversion passes the client content arrays through
// unchanged, so a turn the client left empty — or a turn that only held parts
// this conversion drops — reaches a Claude-shaped lane as an empty content
// array, and the provider 400s the whole request. The Claude-client path never
// had that hole: SanitizeClaudePassthrough drops those turns. This calls the
// same rule from the same place (translator.DropNonContentfulClaudeMessages)
// instead of restating it, so the two paths cannot drift apart.
//
// intentionalPrefill is read from the body the client sent: an OpenAI caller
// that ends on an assistant turn asked for a prefill, and the trailing-turn
// repair must not overwrite it (translator.ClaudeIntentionalPrefill).
//
// A conversation the filter empties completely keeps its turns. Dropping the
// last one would trade an invalid empty-content turn for an equally invalid
// empty messages array, and neither shape can be answered — this way the
// caller that emptied the turn still gets the reason the provider gives.
func cleanupConvertedClaudeMessages(clientBody []byte, claudeMsgs []any) []any {
	cleaned, dropped := translator.DropNonContentfulClaudeMessages(
		claudeMsgs, translator.ClaudeIntentionalPrefill(clientBody))
	if !dropped || len(cleaned) == 0 {
		return claudeMsgs
	}
	return cleaned
}

func convertOpenAIMessagesToClaude(messages []any) (systemText string, claudeMessages []any) {
	// Anthropic requires tool_use.id / tool_use_id to match ^[a-zA-Z0-9_-]+$.
	// History from other upstreams (e.g. Gemini) can contain ids with other
	// characters; rewrite them deterministically, with a single mapping shared
	// across the whole conversation so tool_use and tool_result stay paired.
	toolIDMap := map[string]string{}
	var systemParts []string
	intermediate := make([]map[string]any, 0, len(messages))

	for _, m := range messages {
		msgMap, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msgMap["role"].(string)

		// Anthropic allows only user/assistant/system; OpenAI's newer
		// "developer" role is the same thing as system.
		if role == "system" || role == "developer" {
			// Upstream #5739: client billing headers vary per Claude Code turn and
			// must not enter the cached system prompt. Anthropic only ignores the
			// header when it is the separate system[0] block supplied by cloaking.
			switch c := msgMap["content"].(type) {
			case string:
				text := translator.StripAnthropicBillingHeader(c)
				if strings.TrimSpace(text) != "" {
					systemParts = append(systemParts, text)
				}
			case []any:
				for _, block := range c {
					if bMap, ok := block.(map[string]any); ok {
						if text, ok := bMap["text"].(string); ok {
							text = translator.StripAnthropicBillingHeader(text)
							if strings.TrimSpace(text) != "" {
								systemParts = append(systemParts, text)
							}
						}
					}
				}
			}
			continue
		}

		if role == "tool" {
			toolCallID, _ := msgMap["tool_call_id"].(string)
			toolCallID = sanitizeToolUseID(toolCallID, toolIDMap)
			contentVal := convertClaudeImageParts(msgMap["content"])
			// is_error is optional to Anthropic but REQUIRED by some gateways
			// that re-serialize the block through a strict Rust struct — Zed
			// answers "missing field `is_error`" to a request Anthropic itself
			// accepts. Emitting it always keeps one body valid on both.
			isError := translator.ToolResultIsError(msgMap)
			intermediate = append(intermediate, map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": toolCallID,
						"content":     contentVal,
						"is_error":    isError,
					},
				},
			})
			continue
		}

		if role == "assistant" {
			if toolCalls, hasTC := msgMap["tool_calls"].([]any); hasTC && len(toolCalls) > 0 {
				var contentBlocks []any
				if cStr, ok := msgMap["content"].(string); ok && cStr != "" {
					contentBlocks = append(contentBlocks, map[string]any{
						"type": "text",
						"text": cStr,
					})
				} else if cArr, ok := msgMap["content"].([]any); ok && len(cArr) > 0 {
					contentBlocks = append(contentBlocks, convertClaudeImageParts(cArr).([]any)...)
				}
				for _, tc := range toolCalls {
					tcMap, ok := tc.(map[string]any)
					if !ok {
						continue
					}
					id, _ := tcMap["id"].(string)
					id = sanitizeToolUseID(id, toolIDMap)
					fn, _ := tcMap["function"].(map[string]any)
					name := ""
					var inputMap any = map[string]any{}
					if fn != nil {
						name, _ = fn["name"].(string)
						if argsStr, ok := fn["arguments"].(string); ok && strings.TrimSpace(argsStr) != "" {
							var parsed any
							if err := json.Unmarshal([]byte(argsStr), &parsed); err == nil && parsed != nil {
								inputMap = parsed
							}
						}
					}
					contentBlocks = append(contentBlocks, map[string]any{
						"type":  "tool_use",
						"id":    id,
						"name":  name,
						"input": inputMap,
					})
				}
				// The rebuilt turn carries only what the Messages API accepts: the
				// client's remaining keys are its OpenAI shape, not Claude's.
				intermediate = append(intermediate, map[string]any{
					"role":    "assistant",
					"content": contentBlocks,
				})
				continue
			}
		}

		// Nothing to reshape on this turn, but it still arrives in the client's
		// OpenAI shape. Replayed assistant turns are the ones that matter: an
		// OpenAI client echoes back the `reasoning_content` this proxy streamed
		// to it, and Anthropic rejects the field as an extra input, poisoning
		// every later turn of that conversation.
		intermediate = append(intermediate, claudeMessage(msgMap))
	}

	intermediate = dropImageEmptiedMessages(intermediate)

	var merged []any
	for _, m := range intermediate {
		if len(merged) == 0 {
			merged = append(merged, m)
			continue
		}
		prev := merged[len(merged)-1].(map[string]any)
		if prev["role"] == m["role"] {
			prev["content"] = combineClaudeContent(prev["content"], m["content"])
		} else {
			merged = append(merged, m)
		}
	}

	systemText = strings.Join(systemParts, "\n\n")
	return systemText, merged
}

// claudeMessageAllowedKeys are the only keys a Messages API message object
// accepts. Anthropic answers anything else with
// "messages.<n>.<key>: Extra inputs are not permitted" and refuses the request.
var claudeMessageAllowedKeys = map[string]bool{
	"role":    true,
	"content": true,
}

// claudeMessage returns msgMap reduced to the keys the Messages API accepts.
func claudeMessage(msgMap map[string]any) map[string]any {
	clean := make(map[string]any, len(claudeMessageAllowedKeys))
	for k, v := range msgMap {
		if claudeMessageAllowedKeys[k] {
			clean[k] = v
		}
	}
	if content, has := clean["content"]; has {
		converted := convertClaudeImageParts(content)
		clean["content"] = converted
		if emptiedByImageDrop(content, converted) {
			clean[imageEmptiedMarker] = true
		}
	}
	return clean
}

func combineClaudeContent(c1, c2 any) any {
	return append(normalizeClaudeBlocks(c1), normalizeClaudeBlocks(c2)...)
}

func normalizeClaudeBlocks(c any) []any {
	if c == nil {
		return []any{}
	}
	switch v := c.(type) {
	case string:
		if v == "" {
			return []any{}
		}
		return []any{map[string]any{"type": "text", "text": v}}
	case []any:
		return v
	case map[string]any:
		return []any{v}
	default:
		return []any{map[string]any{"type": "text", "text": fmt.Sprint(v)}}
	}
}
