package translator

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// The non-streaming lane: one OpenAI response body in, one Claude Messages
// body out. It has no session state, so it stands apart from the streaming
// translator that follows it.

// IsClaudeMessageBody reports whether the body is already an Anthropic
// Messages response (`type:"message"`, `role:"assistant"`). A Chat Completions
// body never carries that pair — its discriminator is `object:"chat.completion"`
// — so the check cannot sweep an OpenAI reply in.
func IsClaudeMessageBody(body []byte) bool {
	var probe struct {
		Type string `json:"type"`
		Role string `json:"role"`
	}
	if json.Unmarshal(bytes.TrimSpace(body), &probe) != nil {
		return false
	}
	return probe.Type == "message" && probe.Role == "assistant"
}

// TranslateOpenAIToClaude translates an OpenAI non-streaming response into a
// Claude non-streaming response. The seed prices the rendered usage block with
// the pair the ledger will record; a zero seed leaves the cost fields out.
func TranslateOpenAIToClaude(openaiResp []byte, seed PricingSeed) ([]byte, *OpenAIUsage, error) {
	trimmed := bytes.TrimSpace(openaiResp)
	if len(trimmed) == 0 {
		return nil, nil, fmt.Errorf("empty response body")
	}

	var resp OpenAIResponse
	if err := json.Unmarshal(openaiResp, &resp); err != nil {
		return nil, nil, fmt.Errorf("failed to parse OpenAI response: %w", err)
	}

	// An upstream that answers the Messages wire (an anthropic-compatible node,
	// minimax-code, a claude member inside a /v1/messages combo) reaches this
	// translate=true lane with a body that is already the shape the client
	// asked for. Relay it unchanged — "no choices" here turned a good answer
	// into a 502 and pushed the combo to the next member.
	if IsClaudeMessageBody(openaiResp) {
		return openaiResp, ParseClaudeUsage(openaiResp), nil
	}

	if len(resp.Choices) == 0 {
		return nil, nil, fmt.Errorf("no choices in OpenAI response")
	}

	choice := resp.Choices[0]
	msg := choice.Message

	msgID := resp.ID
	if msgID == "" {
		msgID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	} else {
		msgID = strings.Replace(msgID, "chatcmpl-", "", 1)
		if msgID == "" || msgID == "chat" {
			msgID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
		}
	}
	modelName := resp.Model
	if modelName == "" {
		modelName = "claude-3-5-sonnet"
	}

	var contentBlocks []map[string]any

	// Reasoning
	reasoning := msg.ReasoningContent
	if reasoning == "" {
		reasoning = msg.ReasonResult
	}
	if reasoning == "" {
		reasoning = msg.Reasoning
	}
	if reasoning != "" {
		contentBlocks = append(contentBlocks, map[string]any{
			"type":     "thinking",
			"thinking": reasoning,
		})
	}

	// DSML tool calls parsed from inline content (DeepSeek-family upstreams
	// emit <|DSML| invoke ...> blocks instead of structured tool_calls).
	var dsmlToolCalls []DSMLToolRequest

	// Text content — strip DeepSeek DSML tool invocation blocks out of it so
	// clients never see raw markup, and promote any invokes to tool_use blocks.
	// extractContentString also accepts array-shaped content parts (#2918),
	// mirroring the streaming lane's tolerance of the same bodies.
	textContent := extractContentString(msg.Content)
	if textContent != "" {
		cleaned, dsmlCalls := extractDSMLFromContent(textContent, nil)
		if cleaned != "" {
			contentBlocks = append(contentBlocks, map[string]any{
				"type": "text",
				"text": cleaned,
			})
		}
		dsmlToolCalls = append(dsmlToolCalls, dsmlCalls...)
	}

	// Tool calls — don't fallback to ID when Function.Name is empty (see decolua/9router#2077, #3685)
	// Using call_ ID as tool name causes "No such tool available: call_..." in Claude Code.
	for _, tc := range msg.ToolCalls {
		if tc.Function == nil || tc.Function.Name == "" {
			continue
		}
		toolName := UncloakToolName(tc.Function.Name, nil)
		if toolName == "" {
			continue
		}
		var input jsontext.Value
		if tc.Function != nil && tc.Function.Arguments != "" {
			sanitized := sanitizeToolArgs(toolName, tc.Function.Arguments)
			input = SafeToolCallInput(sanitized)
		} else {
			input = jsontext.Value("{}")
		}
		contentBlocks = append(contentBlocks, map[string]any{
			"type":  "tool_use",
			"id":    SanitizeClaudeToolID(tc.ID),
			"name":  toolName,
			"input": input,
		})
	}

	// DSML tool calls parsed from inline content (DeepSeek-family upstreams emit
	// <|DSML| invoke ...> blocks instead of structured tool_calls).
	for _, call := range dsmlToolCalls {
		var input jsontext.Value
		if call.Arguments != "" {
			input = SafeToolCallInput(call.Arguments)
		} else {
			input = jsontext.Value("{}")
		}
		contentBlocks = append(contentBlocks, map[string]any{
			"type":  "tool_use",
			"id":    call.ID,
			"name":  call.Name,
			"input": input,
		})
	}

	if len(contentBlocks) == 0 {
		contentBlocks = []map[string]any{}
	}

	// Stop reason
	claudeStop := "end_turn"
	if choice.FinishReason != nil {
		switch *choice.FinishReason {
		case "stop":
			claudeStop = "end_turn"
		case "length":
			claudeStop = "max_tokens"
		case "tool_calls":
			claudeStop = "tool_use"
		case "content_filter":
			claudeStop = "refusal"
		}
	}

	// Usage
	inputTokens, outputTokens, cachedTokens, cacheCreationTokens := 0, 0, 0, 0
	var details *CompletionTokensDetails
	if resp.Usage != nil {
		inputTokens = resp.Usage.PromptTokens
		outputTokens = resp.Usage.CompletionTokens
		details = resp.Usage.CompletionTokensDetails
		cachedTokens = resp.Usage.GetCachedTokens()
		cacheCreationTokens = resp.Usage.CacheCreationInputTokens
	}
	usage := &OpenAIUsage{
		PromptTokens:             inputTokens,
		CompletionTokens:         outputTokens,
		CachedTokens:             cachedTokens,
		CacheCreationInputTokens: cacheCreationTokens,
		CompletionTokensDetails:  details,
		PromptCacheIncluded:      true,
	}
	// Stamp the cost the ledger will record, then carry it on the wire beside
	// the counts it was computed from (issue #2688).
	usage.StampCost(seed.Provider, seed.Model)
	// Anthropic's input_tokens counts only uncached input; OpenAI's
	// prompt_tokens already includes the cached subset. Splitting them here
	// keeps Claude Code (which sums input + cache_read + cache_creation)
	// from double-counting the cached tokens.
	uncachedInput := inputTokens - cachedTokens
	if uncachedInput < 0 {
		uncachedInput = 0
	}
	claudeUsageMap := map[string]any{
		"input_tokens":  uncachedInput,
		"output_tokens": outputTokens,
	}
	if cachedTokens > 0 {
		claudeUsageMap["cache_read_input_tokens"] = cachedTokens
	}
	if cacheCreationTokens > 0 {
		claudeUsageMap["cache_creation_input_tokens"] = cacheCreationTokens
	}
	if usage.CostDetails != nil {
		claudeUsageMap["cost"] = usage.Cost
		claudeUsageMap["cost_details"] = usage.CostDetails
	}

	result := map[string]any{
		"id":            msgID,
		"type":          "message",
		"role":          "assistant",
		"model":         modelName,
		"content":       contentBlocks,
		"stop_reason":   claudeStop,
		"stop_sequence": nil,
		"usage":         claudeUsageMap,
	}

	out, err := json.Marshal(result)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal Claude response: %w", err)
	}
	return out, usage, nil
}
