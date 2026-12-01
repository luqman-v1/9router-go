package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/thinking"
)

var billingHeaderRegex = regexp.MustCompile(`(?i)^x-anthropic-billing-header:[^\n]*(?:\r?\n)?`)

// requiresMaxCompletionTokens reports whether model needs max_completion_tokens instead of max_tokens (PR #3657).
// Matches gpt-5.x/gpt-6.x and o1/o3/o4 with hyphen; gpt-6 also rejects max_tokens
// (upstream 7c42d8f8), and the provider-scoped rename in the openai executor
// covers the OpenAI-format clients.
func requiresMaxCompletionTokens(model string) bool {
	lower := strings.ToLower(model)
	if strings.Contains(lower, "gpt-5") || strings.Contains(lower, "gpt-6") {
		return true
	}
	if strings.Contains(lower, "o1-") || strings.Contains(lower, "o3-") || strings.Contains(lower, "o4-") {
		return true
	}
	return false
}

// claudeJSONNumber reads a raw JSON member as a finite float64. Only a JSON
// number qualifies: a string-encoded "0.9", a bool, null or an absent member
// all report false, and an out-of-range literal such as 1e400 is rejected
// rather than forwarded as +Inf.
func claudeJSONNumber(raw jsontext.Value) (float64, bool) {
	if len(raw) == 0 || raw.Kind() != '0' {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// claudePositiveInt validates Claude's required max_tokens: a JSON number that
// is a whole value above zero. Zero, negatives, fractions and non-numbers are
// omitted so the upstream applies its own default instead of rejecting the
// request (CLIProxyAPI 36c837c6 #8214 prior art).
func claudePositiveInt(raw jsontext.Value) (int, bool) {
	f, ok := claudeJSONNumber(raw)
	if !ok || f <= 0 || f != math.Trunc(f) || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// claudeFiniteNumber validates Claude's optional top_p.
func claudeFiniteNumber(raw jsontext.Value) *float64 {
	f, ok := claudeJSONNumber(raw)
	if !ok {
		return nil
	}
	return &f
}

// claudeStopSequences validates Claude's optional stop_sequences into OpenAI's
// stop: a non-empty string, or the non-empty string members of an array. An
// empty result is nil so the field stays absent.
func claudeStopSequences(raw jsontext.Value) any {
	if len(raw) == 0 {
		return nil
	}
	switch raw.Kind() {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" {
			return nil
		}
		return []string{s}
	case '[':
		var items []jsontext.Value
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
		seqs := make([]string, 0, len(items))
		for _, item := range items {
			if item.Kind() != '"' {
				continue
			}
			var s string
			if json.Unmarshal(item, &s) != nil || s == "" {
				continue
			}
			seqs = append(seqs, s)
		}
		if len(seqs) == 0 {
			return nil
		}
		return seqs
	}
	return nil
}

// StripAnthropicBillingHeader removes a leading client-supplied Anthropic
// billing header from system text. The header changes every Claude Code turn
// (workload, subagent flag, client version), so leaving it in the joined
// system prompt splits the cached prefix. Upstream strips it on every
// openai-to-claude system block before joining (#5739).
func StripAnthropicBillingHeader(text string) string {
	return stripAnthropicBillingHeader(text)
}

func stripAnthropicBillingHeader(text string) string {
	return billingHeaderRegex.ReplaceAllString(text, "")
}

func parseSystemPrompt(systemRaw jsontext.Value) string {
	if len(systemRaw) == 0 {
		return ""
	}

	var sysStr string
	if err := json.Unmarshal(systemRaw, &sysStr); err == nil {
		return stripAnthropicBillingHeader(sysStr)
	}

	var sysBlocks []ClaudeSystemBlock
	if err := json.Unmarshal(systemRaw, &sysBlocks); err == nil {
		var parts []string
		for _, block := range sysBlocks {
			text := stripAnthropicBillingHeader(block.Text)
			if text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	}

	log.Warn("translator", "parse system prompt failed")
	return ""
}

func convertClaudeSystemPrompt(systemRaw jsontext.Value, preserveCacheControl bool) any {
	if len(systemRaw) == 0 {
		return ""
	}

	var sysStr string
	if err := json.Unmarshal(systemRaw, &sysStr); err == nil {
		text := stripAnthropicBillingHeader(sysStr)
		return text
	}

	var sysBlocks []ClaudeSystemBlock
	if err := json.Unmarshal(systemRaw, &sysBlocks); err != nil {
		log.Warn("translator", "parse system prompt failed")
		return ""
	}

	hasCache := false
	if preserveCacheControl {
		for _, block := range sysBlocks {
			if len(block.CacheControl) > 0 {
				hasCache = true
				break
			}
		}
	}

	if !hasCache {
		var parts []string
		for _, block := range sysBlocks {
			text := stripAnthropicBillingHeader(block.Text)
			if text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	}

	blocks := make([]OpenAIContentBlock, 0, len(sysBlocks))
	for _, block := range sysBlocks {
		text := stripAnthropicBillingHeader(block.Text)
		if text == "" && len(block.CacheControl) == 0 {
			continue
		}
		// Billing-header-only system block retaining a cache_control marker:
		// do not emit an empty text block; move the marker onto the last
		// retained block (upstream #2069).
		if text == "" && len(block.CacheControl) > 0 {
			if len(blocks) > 0 {
				blocks[len(blocks)-1].CacheControl = block.CacheControl
			}
			continue
		}
		tb := OpenAIContentBlock{
			Type: "text",
			Text: text,
		}
		if preserveCacheControl && len(block.CacheControl) > 0 {
			tb.CacheControl = block.CacheControl
		}
		blocks = append(blocks, tb)
	}
	if len(blocks) == 0 {
		return ""
	}
	return blocks
}

func isEmptySystemContent(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == ""
	case []OpenAIContentBlock:
		if len(val) == 0 {
			return true
		}
		for _, b := range val {
			if strings.TrimSpace(b.Text) != "" || len(b.CacheControl) > 0 {
				return false
			}
		}
		return true
	}
	return false
}
func systemReminderText(content string) string {
	text := strings.TrimSpace(content)
	if text == "" {
		return ""
	}
	return fmt.Sprintf("<instructions>\n%s\n</instructions>", text)
}

func collapseTextParts(parts []OpenAIContentBlock) any {
	// Only flatten content when every part is a plain text block with no
	// cache_control marker. A non-text part (image_url, file, …) already keeps
	// the content as an array so vision models receive their image parts; a
	// marker-bearing part keeps the array for the same reason — flattening to a
	// string would silently drop the breakpoint (upstream OmniRoute #19755
	// parity).
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Type != "text" || len(p.CacheControl) > 0 {
			return parts
		}
		texts = append(texts, p.Text)
	}
	return strings.Join(texts, "\n")
}

// EnsureToolCallIDs validates and repairs tool_call_id on assistant tool_calls and tool messages.
// It pairs orphaned or id-less tool messages with pending assistant tool calls (PR #4090).
func EnsureToolCallIDs(messages []OpenAIMessage) []OpenAIMessage {
	var pendingToolCallIds []string
	toolSeq := 0
	for i := range messages {
		msg := &messages[i]
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			for k := range msg.ToolCalls {
				tc := &msg.ToolCalls[k]
				if tc.ID == "" {
					tc.ID = fmt.Sprintf("call_%d_%d", toolSeq, k)
				}
				pendingToolCallIds = append(pendingToolCallIds, tc.ID)
			}
			toolSeq++
		} else if msg.Role == "tool" {
			if msg.ToolCallID != "" {
				for idx, id := range pendingToolCallIds {
					if id == msg.ToolCallID {
						pendingToolCallIds = append(pendingToolCallIds[:idx], pendingToolCallIds[idx+1:]...)
						break
					}
				}
			} else {
				if len(pendingToolCallIds) > 0 {
					msg.ToolCallID = pendingToolCallIds[0]
					pendingToolCallIds = pendingToolCallIds[1:]
				} else {
					msg.ToolCallID = fmt.Sprintf("call_tool_%d", i)
				}
			}
		}
	}
	return messages
}

func fixMissingToolResponsesOpenAI(messages []OpenAIMessage) []OpenAIMessage {
	messages = EnsureToolCallIDs(messages)
	result := make([]OpenAIMessage, len(messages))
	copy(result, messages)
	for i := 0; i < len(result); i++ {
		msg := result[i]
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			var toolCallIds []string
			for _, tc := range msg.ToolCalls {
				toolCallIds = append(toolCallIds, tc.ID)
			}
			respondedIds := make(map[string]bool)
			insertPosition := i + 1
			for j := i + 1; j < len(result); j++ {
				nextMsg := result[j]
				if nextMsg.Role == "tool" && nextMsg.ToolCallID != "" {
					respondedIds[nextMsg.ToolCallID] = true
					insertPosition = j + 1
				} else {
					break
				}
			}
			var missingIds []string
			for _, id := range toolCallIds {
				if !respondedIds[id] {
					missingIds = append(missingIds, id)
				}
			}
			if len(missingIds) > 0 {
				var missingResponses []OpenAIMessage
				for _, id := range missingIds {
					missingResponses = append(missingResponses, OpenAIMessage{
						Role:       "tool",
						ToolCallID: id,
						Content:    "[No response received]",
					})
				}
				temp := make([]OpenAIMessage, 0, len(result)+len(missingResponses))
				temp = append(temp, result[:insertPosition]...)
				temp = append(temp, missingResponses...)
				temp = append(temp, result[insertPosition:]...)
				result = temp
				i = insertPosition + len(missingResponses) - 1
			}
		}
	}
	return result
}

func convertToolChoice(choiceRaw *jsontext.Value) any {
	if choiceRaw == nil {
		return "auto"
	}
	var choiceStr string
	if err := json.Unmarshal(*choiceRaw, &choiceStr); err == nil {
		return choiceStr
	}
	var choiceObj ClaudeToolChoice
	if err := json.Unmarshal(*choiceRaw, &choiceObj); err == nil {
		switch choiceObj.Type {
		case "auto":
			return "auto"
		case "any":
			return "required"
		case "none":
			// "none" forbids tool calls; folding it into "auto" would hand the
			// model a permission the client withheld (parity #4577).
			return "none"
		case "tool":
			return map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": choiceObj.Name,
				},
			}
		}
	}
	log.Warn("translator", "convert tool choice failed", "raw", string(*choiceRaw))
	return "auto"
}

// claudeDisablesParallelToolUse reports whether a Claude tool_choice object
// forbids parallel tool calls. The flag is Claude-only, so it never appears on
// the string form or on a payload without a tool_choice object.
func claudeDisablesParallelToolUse(choiceRaw jsontext.Value) bool {
	var choiceObj ClaudeToolChoice
	if err := json.Unmarshal(choiceRaw, &choiceObj); err != nil {
		return false
	}
	return choiceObj.DisableParallelToolUse
}

// TranslateClaudeToOpenAI converts a Claude request payload to an OpenAI request payload.
//
// targetProvider and targetModel name the upstream the payload is headed for.
// When they name an OpenRouter model served by Anthropic (provider "openrouter"
// and a wire model under the "anthropic/" prefix), the Claude cache_control
// breakpoints survive the conversion so the request-side filter can keep them:
// Anthropic's own API honours them, and stripping them cost every
// Anthropic-backed OpenRouter model its prompt cache. Every other target drops
// the markers, and the OpenAI filter strips them again from the request body
// (upstream OmniRoute #19755 parity). Pass "" for either when the caller does
// not know the target; the markers are then dropped.
func TranslateClaudeToOpenAI(claudeBody []byte, targetProvider, targetModel string) ([]byte, error) {
	// The passthrough lane drops argumentless tool calls in
	// SanitizeClaudePassthrough; a converted lane needs the same rule before the
	// history is reshaped, or the model keeps reading its own bare call.
	claudeBody = DropArgumentlessToolCalls(claudeBody)
	claudeBody = applyInlineToolEdits(claudeBody)

	var creq ClaudeRequest
	if err := json.Unmarshal(claudeBody, &creq); err != nil {
		return nil, fmt.Errorf("unmarshal Claude request body: %w", err)
	}

	var oreq OpenAIRequest
	oreq.Model = creq.Model
	oreq.Temperature = creq.Temperature
	// gpt-5/o-series use max_completion_tokens (PR #3657)
	if maxTokens, ok := claudePositiveInt(creq.MaxTokens); ok {
		if requiresMaxCompletionTokens(creq.Model) {
			oreq.MaxCompletionTokens = &maxTokens
		} else {
			oreq.MaxTokens = &maxTokens
		}
	}
	oreq.TopP = claudeFiniteNumber(creq.TopP)
	oreq.Stop = claudeStopSequences(creq.StopSequence)
	oreq.Stream = creq.Stream
	preserveCacheControl := PreservesClaudeCacheControl(targetProvider, targetModel)

	sysContent := convertClaudeSystemPrompt(creq.System, preserveCacheControl)
	if !isEmptySystemContent(sysContent) {
		oreq.Messages = append(oreq.Messages, OpenAIMessage{
			Role:    "system",
			Content: sysContent,
		})
	}

	for i, msg := range creq.Messages {
		converted, err := convertClaudeMessage(msg, preserveCacheControl)
		if err != nil {
			return nil, fmt.Errorf("convert msg[%d]: %w", i, err)
		}
		oreq.Messages = append(oreq.Messages, converted...)
	}

	oreq.Messages = fixMissingToolResponsesOpenAI(oreq.Messages)

	if len(creq.Tools) > 0 {
		var otools []OpenAITool
		for _, tool := range creq.Tools {
			ot := OpenAITool{
				Type: "function",
				Function: OpenAIFunction{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  tool.InputSchema,
					Strict:      tool.Strict,
				},
			}
			if preserveCacheControl && len(tool.CacheControl) > 0 {
				ot.CacheControl = tool.CacheControl
			}
			otools = append(otools, ot)
		}
		oreq.Tools = otools
	}

	if creq.ToolChoice != nil {
		oreq.ToolChoice = convertToolChoice(creq.ToolChoice)
	}

	// Claude states the single-tool-call policy inside tool_choice; OpenAI
	// states it beside it (parity with decolua/9router#4581).
	if creq.ToolChoice != nil && claudeDisablesParallelToolUse(*creq.ToolChoice) {
		oreq.ParallelToolCalls = new(false)
	}

	// Claude thinking config → OpenAI reasoning_effort (unified maps).
	if creq.Thinking != nil {
		if creq.Thinking.Type == "enabled" {
			if lvl := thinking.BudgetToLevel(creq.Thinking.Budget); lvl != "" {
				oreq.ReasoningEffort = lvl
			} else {
				oreq.ReasoningEffort = "medium"
			}
		} else if creq.Thinking.Type == "disabled" {
			// "none" is the OpenAI dialect the thinking pipeline reads. A
			// provider that forbids disabling clamps it to minimal; one that
			// allows it forwards the disable. Dropping it here would leave the
			// client asking for no reasoning with the provider default.
			oreq.ReasoningEffort = "none"
		} else if creq.Thinking.Type == "adaptive" {
			effort := "high"
			if creq.OutputConfig != nil && creq.OutputConfig.Effort != "" {
				eff := strings.ToLower(creq.OutputConfig.Effort)
				if eff == "xhigh" || eff == "auto" {
					effort = "high"
				} else {
					effort = eff
				}
			}
			oreq.ReasoningEffort = effort
		}
	} else if creq.OutputConfig != nil && creq.OutputConfig.Effort != "" {
		eff := strings.ToLower(creq.OutputConfig.Effort)
		if eff == "xhigh" || eff == "auto" {
			oreq.ReasoningEffort = "high"
		} else {
			oreq.ReasoningEffort = eff
		}
	}

	if preserveCacheControl {
		// Anthropic answers a request carrying more than four cache_control
		// breakpoints with a 400, so keep at most the last four markers the
		// client sent. The OpenAI filter preserves them from here, so a
		// marker dropped now is one the upstream would otherwise reject.
		capOpenAICacheControlBlocks(&oreq)
	}

	out, err := json.Marshal(oreq, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal OpenAI request: %w", err)
	}
	return out, nil
}
