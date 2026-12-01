package translator

import (
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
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

func convertClaudeMessage(msg ClaudeMessage, preserveCacheControl bool) ([]OpenAIMessage, error) {
	if msg.Role == "system" {
		var contentStr string
		if err := json.Unmarshal(msg.Content, &contentStr); err == nil {
			rem := systemReminderText(contentStr)
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
			return nil, nil
		}

		var singleBlock ClaudeContentBlock
		if err := json.Unmarshal(msg.Content, &singleBlock); err == nil && singleBlock.Text != "" {
			rem := systemReminderText(singleBlock.Text)
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
			return nil, nil
		}

		var contentBlocks []ClaudeContentBlock
		if err := json.Unmarshal(msg.Content, &contentBlocks); err == nil {
			var textParts []string
			for _, block := range contentBlocks {
				if block.Type == "text" && block.Text != "" {
					textParts = append(textParts, block.Text)
				}
			}
			rem := systemReminderText(strings.Join(textParts, "\n"))
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
		}
		return nil, nil
	}

	role := "user"
	if msg.Role == "assistant" {
		role = "assistant"
	}

	var simpleContent string
	if err := json.Unmarshal(msg.Content, &simpleContent); err == nil {
		if role == "user" && strings.TrimSpace(simpleContent) == "" {
			return nil, nil
		}
		return []OpenAIMessage{{Role: role, Content: simpleContent}}, nil
	}

	var blocks []ClaudeContentBlock
	var singleBlock ClaudeContentBlock
	if err := json.Unmarshal(msg.Content, &singleBlock); err == nil && (singleBlock.Type != "" || singleBlock.Text != "") {
		blocks = []ClaudeContentBlock{singleBlock}
	} else if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return nil, err
	}

	var textParts []OpenAIContentBlock
	var toolCalls []OpenAIToolCall
	var toolResults []OpenAIMessage
	var reasoningContent string

	for _, block := range blocks {
		switch block.Type {
		case "text":
			tb := OpenAIContentBlock{
				Type: "text",
				Text: block.Text,
			}
			if preserveCacheControl && len(block.CacheControl) > 0 {
				tb.CacheControl = block.CacheControl
			}
			textParts = append(textParts, tb)
		case "thinking":
			if block.Thinking != "" {
				reasoningContent += block.Thinking
			}
		case "image":
			if block.Source != nil && block.Source.Type == "base64" {
				url := fmt.Sprintf("data:%s;base64,%s", block.Source.MediaType, block.Source.Data)
				textParts = append(textParts, OpenAIContentBlock{
					Type:     "image_url",
					ImageUrl: &OpenAIImageUrl{URL: url},
				})
			}
		case "document":
			if block.Source != nil && block.Source.Type == "base64" {
				url := fmt.Sprintf("data:%s;base64,%s", block.Source.MediaType, block.Source.Data)
				textParts = append(textParts, OpenAIContentBlock{
					Type: "file",
					File: &OpenAIFile{FileData: url},
				})
			}
		case "tool_use":
			toolCalls = append(toolCalls, OpenAIToolCall{
				ID:   block.ID,
				Type: "function",
				Function: OpenAIFunctionCall{
					Name:      block.Name,
					Arguments: string(block.Input),
				},
			})
		case "tool_result":
			var resultContent string
			var resultImages []OpenAIContentBlock
			var resultCacheControl jsontext.Value
			if err := json.Unmarshal(block.Content, &resultContent); err != nil {
				var contentArr []ClaudeContentBlock
				if err2 := json.Unmarshal(block.Content, &contentArr); err2 == nil {
					var parts []string
					for _, c := range contentArr {
						if c.Type == "text" {
							parts = append(parts, c.Text)
							if preserveCacheControl && len(c.CacheControl) > 0 {
								resultCacheControl = c.CacheControl
							}
						} else if c.Type == "image" && c.Source != nil && c.Source.Type == "base64" {
							mediaType := c.Source.MediaType
							if mediaType == "" {
								mediaType = "image/png"
							}
							resultImages = append(resultImages, OpenAIContentBlock{
								Type: "image_url",
								ImageUrl: &OpenAIImageUrl{
									URL: "data:" + mediaType + ";base64," + c.Source.Data,
								},
							})
						}
					}
					resultContent = strings.Join(parts, "\n")
				} else {
					resultContent = string(block.Content)
				}
			}
			toolResults = append(toolResults, OpenAIMessage{
				Role:       "tool",
				ToolCallID: block.ToolUseID,
				Content:    resultContent,
			})
			if len(resultImages) > 0 {
				imgText := OpenAIContentBlock{
					Type: "text",
					Text: fmt.Sprintf("[Image from tool result %s]", block.ToolUseID),
				}
				if resultCacheControl != nil {
					imgText.CacheControl = resultCacheControl
				}
				textParts = append(textParts, imgText)
				textParts = append(textParts, resultImages...)
			}
		}
	}

	var results []OpenAIMessage
	if len(toolResults) > 0 {
		results = append(results, toolResults...)
		if len(textParts) > 0 {
			results = append(results, OpenAIMessage{
				Role:    "user",
				Content: collapseTextParts(textParts),
			})
		}
		return results, nil
	}
	if len(toolCalls) > 0 {
		msg := OpenAIMessage{
			Role:             "assistant",
			ReasoningContent: reasoningContent,
			ToolCalls:        toolCalls,
		}
		if len(textParts) > 0 {
			msg.Content = collapseTextParts(textParts)
		}
		return []OpenAIMessage{msg}, nil
	}
	if len(textParts) > 0 {
		collapsed := collapseTextParts(textParts)
		if s, ok := collapsed.(string); ok && role == "user" && strings.TrimSpace(s) == "" {
			return nil, nil
		}
		return []OpenAIMessage{{
			Role:    role,
			Content: collapsed,
		}}, nil
	}
	if len(blocks) == 0 {
		if role == "user" {
			return nil, nil
		}
		return []OpenAIMessage{{Role: role, Content: ""}}, nil
	}
	return nil, nil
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

// PreservesClaudeCacheControl reports whether a Claude→OpenAI conversion must
// carry the Claude cache_control breakpoints through to the request body. This
// covers OpenRouter models served by Anthropic (provider "openrouter" with a
// wire model under the "anthropic/" prefix) and the DashScope providers that
// declare PreserveCacheControl (alicode, alicode-intl, alitp-intl, qwencloud,
// alims-intl). Stripping the markers on those lanes costs the prompt cache.
func PreservesClaudeCacheControl(provider, wireModel string) bool {
	if providers.PreservesCacheControl(provider) {
		return true
	}
	return provider == "openrouter" && strings.HasPrefix(strings.ToLower(wireModel), "anthropic/")
}

// PreservesOpenRouterAnthropicCacheControl reports whether a Claude→OpenAI
// conversion must carry the Claude cache_control breakpoints through to the
// request body. OpenRouter forwards the whole OpenAI body to the provider named
// in the model id; a model under the "anthropic/" prefix is served by
// Anthropic's own API, which honours the breakpoints a Claude Code caller
// sent. Stripping them there cost every Anthropic-backed OpenRouter model its
// prompt cache (upstream OmniRoute #19755 parity).
func PreservesOpenRouterAnthropicCacheControl(provider, wireModel string) bool {
	return provider == "openrouter" && strings.HasPrefix(strings.ToLower(wireModel), "anthropic/")
}

// capOpenAICacheControlBlocks enforces Anthropic's hard limit of four
// cache_control breakpoints on a translated request, keeping the last markers
// the client sent. The markers live on the OpenAI content blocks the filter
// preserves; a request that carried more than four would otherwise be answered
// with a 400.
func capOpenAICacheControlBlocks(req *OpenAIRequest) {
	// Gather every marker in document order so "last" means what it does to
	// the client: tools first, then the messages in order.
	markers := make([]jsontext.Value, 0, 4)
	for i := range req.Tools {
		if len(req.Tools[i].CacheControl) > 0 {
			markers = append(markers, req.Tools[i].CacheControl)
		}
	}
	for i := range req.Messages {
		for _, block := range openAIMessageContentBlocks(&req.Messages[i]) {
			if len(block.CacheControl) > 0 {
				markers = append(markers, block.CacheControl)
			}
		}
	}
	if len(markers) <= cacheControlMarkerBudget {
		return
	}
	// The tail of markers is what survives; drop the leading excess.
	drop := len(markers) - cacheControlMarkerBudget
	seen := 0
	for i := range req.Tools {
		if len(req.Tools[i].CacheControl) == 0 {
			continue
		}
		if seen < drop {
			req.Tools[i].CacheControl = nil
		}
		seen++
	}
	for i := range req.Messages {
		blocks := openAIMessageContentBlocks(&req.Messages[i])
		for j := range blocks {
			if len(blocks[j].CacheControl) == 0 {
				continue
			}
			if seen < drop {
				blocks[j].CacheControl = nil
			}
			seen++
		}
	}
}

// openAIMessageContentBlocks returns the message's content as a block slice so
// the caller can edit the blocks in place. A message whose content is a plain
// string has no blocks.
func openAIMessageContentBlocks(msg *OpenAIMessage) []OpenAIContentBlock {
	blocks, _ := msg.Content.([]OpenAIContentBlock)
	return blocks
}

// SanitizeClaudePassthrough drops foreign server_tool_use blocks that would poison Claude history.
// Port of decolua/9router PR #3686 (fix/claude: drop server_tool_use blocks carrying a foreign id).
// Anthropic validates server_tool_use.id against ^srvtoolu_[a-zA-Z0-9_]+$ and 400s if not matched.
// Providers like z.ai/glm emit OpenAI-style call_ ids for built-in tools (e.g. analyze_image).
// In a mixed combo those blocks stay in history and every later Claude turn fails.
// This sanitizes before forwarding to a Claude/Anthropic upstream:
//   - drops server_tool_use whose id doesn't match srvtoolu_ pattern
//   - drops paired tool_result/web_search_tool_result referencing dropped ids
//   - strips empty text blocks and drops messages that end up with no content
//     Anthropic accepts (upstream #4316: a container_upload-only turn is content)
//   - restores a trailing user turn when the cleanup left an assistant tail
//
// intentionalPrefill says the client itself ended on an assistant turn (see
// ClaudeIntentionalPrefill); in that case the assistant tail is a prefill the
// client asked for and must survive untouched.
var serverToolUseIDRegex = regexp.MustCompile(`^srvtoolu_[a-zA-Z0-9_]+$`)

// claudeToolIDPattern is the Messages API's accepted tool id alphabet. Anthropic
// answers 400 "tool_use.id: String should match pattern" for any id outside it.
var claudeToolIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// SanitizeClaudeToolID rewrites an id to the Messages API alphabet.
//
// A tool call that came from another upstream — Codex, DeepSeek, Gemini, a
// custom node — can carry '.', ':', '/' or spaces in its id. 9router used to
// forward that id verbatim when translating the answer to Claude, the client
// stored it in its transcript, and every later turn routed to Anthropic was
// rejected with 400 until the turn aged out. The rewrite is deterministic
// (sha256 of the original), so a tool_use and its tool_result still pair.
func SanitizeClaudeToolID(id string) string {
	if id == "" || claudeToolIDPattern.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "toolu_" + hex.EncodeToString(sum[:])[:24]
}

// sanitizeClaudeToolIDs rewrites foreign tool ids in a Claude message array and
// reports whether anything changed.
func sanitizeClaudeToolIDs(messages []any) bool {
	changed := false
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := block["type"].(string)
			field := ""
			switch bType {
			case "tool_use", "server_tool_use":
				field = "id"
			case "tool_result", "web_search_tool_result":
				field = "tool_use_id"
			}
			if field == "" {
				continue
			}
			id, _ := block[field].(string)
			if next := SanitizeClaudeToolID(id); next != id {
				block[field] = next
				changed = true
			}
		}
	}
	return changed
}

// dropForeignBlockKeys removes `caller` from content blocks Anthropic does not
// accept it on. `caller` is agent attribution and only the tool_use block
// defines it; on a text block (or a text nested in a tool_result) the API
// answers "messages.<n>.content.<m>.text.caller: Extra inputs are not
// permitted" and refuses the whole request, so the turn poisons every later
// one. tool_use keeps it — the field is valid there.
func dropForeignBlockKeys(messages []any) int {
	removed := 0
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		removed += scrubBlockCallers(msg["content"])
	}
	return removed
}

// scrubBlockCallers walks one message's content array, including the blocks
// nested in a tool_result, and reports how many callers were removed.
func scrubBlockCallers(content any) int {
	blocks, ok := content.([]any)
	if !ok {
		return 0
	}
	removed := 0
	for _, bRaw := range blocks {
		block, ok := bRaw.(map[string]any)
		if !ok {
			continue
		}
		if bType, _ := block["type"].(string); bType != "tool_use" {
			if _, has := block["caller"]; has {
				delete(block, "caller")
				removed++
			}
		}
		removed += scrubBlockCallers(block["content"])
	}
	return removed
}

// sanitizeDropSink, when non-nil, receives the drop line instead of log.Debug.
// Tests set it to see what one body lost.
var sanitizeDropSink func(string)

// sanitizeDrops collects what one sanitize pass removed, as key:<name> /
// block:<type> tokens, and reports them once. A nil collector discards.
type sanitizeDrops struct {
	seen  map[string]bool
	items []string
}

func (d *sanitizeDrops) add(item string) {
	if d == nil || d.seen[item] {
		return
	}
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	d.seen[item] = true
	d.items = append(d.items, item)
}

func (d *sanitizeDrops) report() {
	if d == nil || len(d.items) == 0 {
		return
	}
	line := strings.Join(d.items, ",")
	if sanitizeDropSink != nil {
		sanitizeDropSink(line)
		return
	}
	log.Debug("translator", "claude sanitize removed", "items", line)
}

// adaptiveThinkingUnsupportedHaiku matches the major version around "haiku",
// in either id shape the registries use: after it (haiku-4-5, haiku-4.5) or
// before it (claude-4.5-haiku, claude-3-5-haiku-20241022). Go's regexp has no
// lookbehind, so the leading boundary is a capture group instead of the
// upstream `(?<![\d.])`.
var adaptiveThinkingUnsupportedHaiku = regexp.MustCompile(`(?i)haiku[-._]?(\d+)|(?:^|[^0-9.])(\d+)(?:[-._]\d+)?[-._]?haiku`)

// isAdaptiveThinkingUnsupported reports whether model is a Haiku that rejects
// thinking.type "adaptive" and output_config.effort. Haiku 3.x/4.x reject both;
// Haiku 5+ accepts only adaptive, so it must not be downgraded (upstream
// decolua/9router@0ad0a722b, #5183). An unversioned "haiku" keeps the old safe
// downgrade, and a non-Haiku model is never touched.
func isAdaptiveThinkingUnsupported(model string) bool {
	if !strings.Contains(strings.ToLower(model), "haiku") {
		return false
	}
	m := adaptiveThinkingUnsupportedHaiku.FindStringSubmatch(model)
	if m == nil {
		return true
	}
	major := m[1]
	if major == "" {
		major = m[2]
	}
	n, err := strconv.Atoi(major)
	if err != nil {
		return true
	}
	return n < 5
}

// downgradeUnsupportedHaikuThinking rewrites the two fields a pre-5 Haiku
// refuses, and reports whether it changed anything. Other output_config keys
// survive; the object goes only when effort was its last key.
func downgradeUnsupportedHaikuThinking(req map[string]any) bool {
	model, _ := req["model"].(string)
	if !isAdaptiveThinkingUnsupported(model) {
		return false
	}
	changed := false
	if thinking, ok := req["thinking"].(map[string]any); ok && thinking["type"] == "adaptive" {
		req["thinking"] = map[string]any{"type": "enabled", "budget_tokens": 10000}
		changed = true
	}
	outCfg, ok := req["output_config"].(map[string]any)
	if !ok || outCfg["effort"] == nil {
		return changed
	}
	delete(outCfg, "effort")
	if len(outCfg) == 0 {
		delete(req, "output_config")
	}
	return true
}

func SanitizeClaudePassthrough(body []byte, intentionalPrefill bool) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	messagesRaw, ok := req["messages"].([]any)
	if !ok || len(messagesRaw) == 0 {
		return body
	}
	droppedIDs := make(map[string]bool)
	changed := false
	var drops sanitizeDrops

	// A pre-5 Haiku answers 400 to thinking.type "adaptive" and to
	// output_config.effort, so the pair the client sent is downgraded before
	// the body goes upstream (upstream #5183). Haiku 5+ accepts only adaptive
	// and is left alone.
	if downgradeUnsupportedHaikuThinking(req) {
		changed = true
	}

	// A system turn is only valid at the head, or as the directive form (empty
	// content plus output_config) which the API accepts anywhere. Clients and
	// harnesses do inject reminders mid-history, and Anthropic then refuses the
	// whole request — "role 'system' must precede an 'assistant' message" — so
	// fold that text into the top-level system field instead.
	if kept, moved := liftMidArraySystemTurns(req, messagesRaw); moved {
		messagesRaw = kept
		changed = true
	}

	// A tool call that carries no arguments is never answerable: the client
	// rejects it for missing required fields and resends the whole history, so
	// the model reads its own bare call and repeats it. Dropping it here — and
	// the tool_result paired with it, which the second pass removes through
	// droppedIDs — stops the pattern instead of feeding it back.
	dropArgumentlessToolUses(messagesRaw, droppedIDs, &changed, &drops)

	// First pass: drop foreign server_tool_use and collect their ids
	// Wrap bare content block objects into single-element array (parity with decolua/9router v0.5.75 #8a81085)
	for _, mRaw := range messagesRaw {
		if msgMap, ok := mRaw.(map[string]any); ok {
			normalizeMessageContent(msgMap)
			for k := range foreignMessageKeys {
				if _, ok := msgMap[k]; ok {
					drops.add("key:" + k)
				}
			}
			if dropForeignMessageKeys(msgMap) {
				changed = true
			}
		}
	}

	for _, mRaw := range messagesRaw {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		contentRaw, exists := msgMap["content"]
		if !exists {
			continue
		}
		blocks, ok := contentRaw.([]any)
		if !ok {
			continue
		}
		var kept []any
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			bType, _ := block["type"].(string)
			if bType == "server_tool_use" {
				id, _ := block["id"].(string)
				if !serverToolUseIDRegex.MatchString(id) {
					drops.add("block:server_tool_use")
					droppedIDs[id] = true
					changed = true
					continue
				}
			}
			// Strip empty text blocks and invalid thinking blocks. The same
			// contentful rule decides whether the whole message survives below,
			// so both read it from one place.
			if (bType == "text" || bType == "thinking") && !isContentfulBlock(block) {
				drops.add("block:" + bType)
				changed = true
				continue
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}

	// Second pass: drop tool_result referencing dropped server_tool_use ids
	if dropToolResultsForIDs(messagesRaw, droppedIDs, &drops) {
		changed = true
	}

	// Third pass: drop messages whose content carries nothing Anthropic accepts
	// and repair a tail the removal promoted to an assistant turn. The rule
	// lives in one place because the OpenAI→Claude conversion path needs it too
	// — see DropNonContentfulClaudeMessages for the emptiness rule and the
	// trailing-turn repair (upstream #4316, ensureTrailingUserTurn
	// open-sse/translator/formats/claude.js:345-349).
	if filtered, removed, dropped := dropNonContentfulClaudeMessages(messagesRaw, intentionalPrefill); dropped {
		for _, label := range removed {
			drops.add(label)
		}
		messagesRaw = filtered
		changed = true
	}

	// Drop Claude Code identity from the system field so it is not forwarded
	// to the raw Anthropic API. Only the exact Claude Code banner prefix
	// ("You are Claude Code...") is treated as identity; a user prompt such as
	// "expert on Anthropic Agent SDK" is preserved. If removal empties the
	// system field, the "system" key is deleted entirely rather than left as
	// "" or [].
	if systemVal, ok := req["system"]; ok {
		cleaned := dropClaudeIdentitySystemBlock(systemVal)
		before, _ := json.Marshal(systemVal)
		after, _ := json.Marshal(cleaned)
		if string(before) != string(after) {
			if isEmptySystem(cleaned) {
				delete(req, "system")
			} else {
				req["system"] = cleaned
			}
			changed = true
		}
	}

	if sanitizeClaudeToolIDs(messagesRaw) {
		changed = true
	}
	if dropForeignBlockKeys(messagesRaw) > 0 {
		drops.add("key:caller")
		changed = true
	}
	if !changed {
		return body
	}
	drops.report()
	req["messages"] = messagesRaw

	if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
		return out
	}
	return body
}

// claudeIdentityBanner is the exact Claude Code system-prompt banner
// prefix. Only a system block whose text starts with this banner is
// treated as Claude Code identity and dropped; arbitrary user text that
// merely mentions Claude Code or Agent SDK (e.g. "expert on Anthropic
// Agent SDK") is preserved.
const claudeIdentityBanner = "You are Claude Code"

// isClaudeIdentityBanner reports whether s is the Claude Code system
// banner (exact, case-insensitive prefix match).
func isClaudeIdentityBanner(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(strings.ToLower(s), strings.ToLower(claudeIdentityBanner))
}

// dropClaudeIdentitySystemBlock removes leading system blocks that carry
// Claude Code identity, which are not appropriate for the raw Anthropic
// API. system may be a string (legacy OpenAI shape) or an array of
// content blocks [{type,text,...}]. Only leading blocks are dropped so
// legitimate system text after them survives.
func dropClaudeIdentitySystemBlock(system any) any {
	switch s := system.(type) {
	case string:
		if isClaudeIdentityBanner(s) {
			// Cut the banner paragraph only. Returning "" here would also cut
			// whatever was appended after it — a system turn lifted out of the
			// middle of the history lands in this same string — and silently
			// losing that reminder is the failure this lane exists to prevent.
			if i := strings.Index(s, "\n"); i >= 0 {
				return strings.TrimSpace(s[i+1:])
			}
			return ""
		}
		return system
	case []any:
		return dropLeadingIdentityBlocks(s)
	default:
		return system
	}
}

// dropLeadingIdentityBlocks strips identity blocks from the front of a
// system block array. It stops at the first non-identity block so
// legitimate system text below survives.
func dropLeadingIdentityBlocks(blocks []any) []any {
	start := 0
	for start < len(blocks) {
		b, ok := blocks[start].(map[string]any)
		if !ok {
			break
		}
		if t, _ := b["type"].(string); t != "" && t != "text" {
			break
		}
		text, _ := b["text"].(string)
		if !isClaudeIdentityBanner(text) {
			break
		}
		start++
	}
	if start == 0 {
		return blocks
	}
	if start >= len(blocks) {
		return []any{}
	}
	out := make([]any, 0, len(blocks)-start)
	out = append(out, blocks[start:]...)
	return out
}

// isEmptySystem reports whether a cleaned system value is empty and the
// "system" key should be deleted entirely.
func isEmptySystem(system any) bool {
	switch s := system.(type) {
	case string:
		return strings.TrimSpace(s) == ""
	case []any:
		return len(s) == 0
	default:
		return system == nil
	}
}

// DefaultClaudeToolType ensures all tools in a Claude-format request have a type (defaulting to "custom" if missing).
// Strict Anthropic-compatible gateways (e.g. MiniMax) reject payloads omitting tool type with HTTP 400.
func DefaultClaudeToolType(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	toolsRaw, ok := req["tools"].([]any)
	if !ok || len(toolsRaw) == 0 {
		return body
	}
	changed := false
	for _, t := range toolsRaw {
		if toolMap, isMap := t.(map[string]any); isMap {
			if typeVal, hasType := toolMap["type"]; !hasType || typeVal == "" || typeVal == nil {
				toolMap["type"] = "custom"
				changed = true
			}
		}
	}
	if changed {
		if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
			return out
		}
	}
	return body
}

// LastCacheableToolIndex returns the index of the last tool that can carry cache_control.
// Anthropic rejects a tool carrying both defer_loading:true and cache_control (#3567).
// MCP clients put deferred tools at the tail, which is exactly where the cache anchor lands.
func LastCacheableToolIndex(tools []any) int {
	if tools == nil {
		return -1
	}
	for i := len(tools) - 1; i >= 0; i-- {
		if m, ok := tools[i].(map[string]any); ok {
			if v, exists := m["defer_loading"]; exists {
				if b, ok := v.(bool); ok && b {
					continue
				}
			}
		}
		return i
	}
	return -1
}

// foreignMessageKeys are the message keys known not to belong to a Messages API
// message object. Anthropic answers them with
// "messages.<n>.<key>: Extra inputs are not permitted" and refuses the whole
// request, so one that reaches history poisons every later turn.
//
// This is a denylist on purpose: a key it does not name is forwarded. A newer
// CLI adding a field must not have it deleted silently here.
var foreignMessageKeys = map[string]struct{}{
	"reasoning_content": {},
	"output_config":     {},
	"tool_calls":        {},
	"function_call":     {},
	"reasoning":         {},
}

// dropForeignMessageKeys removes the known-foreign keys from one message and
// reports whether anything was dropped. The usual offender is
// `reasoning_content`, which OpenAI-shaped clients echo back on assistant turns
// and which passes through untouched when a combo mixes lanes. `output_config`
// is another: it is a request-level field, and on a message the API answers
// "messages.<n>.output_config: Extra inputs are not permitted".
func dropForeignMessageKeys(msgMap map[string]any) bool {
	dropped := false
	for k := range foreignMessageKeys {
		if _, ok := msgMap[k]; !ok {
			continue
		}
		delete(msgMap, k)
		dropped = true
	}
	return dropped
}

func normalizeMessageContent(msgMap map[string]any) {
	if c, ok := msgMap["content"].(map[string]any); ok {
		delete(c, "cache_control")
		msgMap["content"] = []any{c}
	}
}

// cacheControlMarkerBudget is how many cache_control markers a Messages
// request may carry — the upstream API's hard limit.
const cacheControlMarkerBudget = 4

func countCacheControlBlocks(req map[string]any) int {
	n := 0
	if sys, ok := req["system"].([]any); ok {
		for _, b := range sys {
			if m, ok := b.(map[string]any); ok && m["cache_control"] != nil {
				n++
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, t := range tools {
			if m, ok := t.(map[string]any); ok && m["cache_control"] != nil {
				n++
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				if content, ok := mRaw["content"].([]any); ok {
					for _, b := range content {
						if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
							n++
						}
					}
				}
			}
		}
	}
	return n
}

func capCacheControlBlocks(req map[string]any) {
	var headMarkers []map[string]any
	var restMarkers []map[string]any

	// Head marker 1: last system block
	if sys, ok := req["system"].([]any); ok && len(sys) > 0 {
		if lastSys, ok := sys[len(sys)-1].(map[string]any); ok && lastSys["cache_control"] != nil {
			headMarkers = append(headMarkers, lastSys)
		}
	}
	// Head marker 2: last cacheable tool
	if tools, ok := req["tools"].([]any); ok {
		lastToolIdx := LastCacheableToolIndex(tools)
		if lastToolIdx >= 0 && lastToolIdx < len(tools) {
			if lastTool, ok := tools[lastToolIdx].(map[string]any); ok && lastTool["cache_control"] != nil {
				headMarkers = append(headMarkers, lastTool)
			}
		}
	}

	// Collect non-head markers from system, tools, and messages
	if sys, ok := req["system"].([]any); ok {
		for i := 0; i < len(sys)-1; i++ {
			if m, ok := sys[i].(map[string]any); ok && m["cache_control"] != nil {
				restMarkers = append(restMarkers, m)
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		lastToolIdx := LastCacheableToolIndex(tools)
		for i, t := range tools {
			if i != lastToolIdx {
				if m, ok := t.(map[string]any); ok && m["cache_control"] != nil {
					restMarkers = append(restMarkers, m)
				}
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				if content, ok := mRaw["content"].([]any); ok {
					for _, b := range content {
						if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
							restMarkers = append(restMarkers, bm)
						}
					}
				}
			}
		}
	}

	keep := cacheControlMarkerBudget - len(headMarkers)
	if keep < 0 {
		keep = 0
	}
	// Keep the tail-most `keep` markers from restMarkers, delete earlier ones
	excess := len(restMarkers) - keep
	if excess > 0 {
		for i := range excess {
			delete(restMarkers[i], "cache_control")
		}
	}
}

// Claude prompt-cache TTL choices for the head anchors.
const (
	ClaudeCacheTTL5m = "5m"
	ClaudeCacheTTL1h = "1h"
)

// claudeCacheAnchor builds the head-anchor marker for one TTL. An unknown or
// empty TTL keeps the default 5-minute window.
func claudeCacheAnchor(ttl string) map[string]any {
	if ttl == ClaudeCacheTTL1h {
		return map[string]any{"type": "ephemeral", "ttl": ClaudeCacheTTL1h}
	}
	return map[string]any{"type": "ephemeral"}
}

// AnchorClaudeCache ensures prompt-caching breakpoint lands on the last non-deferred tool.
// Port of open-sse/translator/formats/claude.js#lastCacheableToolIndex / anchorClaudeCache (#3567).
// It is AnchorClaudeCacheWithTTL at the default 5-minute window.
func AnchorClaudeCache(body []byte) []byte { return AnchorClaudeCacheWithTTL(body, "") }

// AnchorClaudeCacheWithTTL ensures prompt-caching breakpoints land on system/tool head anchors,
// the tool loop's final tool results, and at most 4 cache_control markers are dispatched
// (parity with #3567 / #8a81085a / upstream #49c761cd).
// ttl picks the head-anchor window: ClaudeCacheTTL1h costs 2x per written token but
// survives an idle gap up to an hour; the empty string and ClaudeCacheTTL5m both use
// the default 5-minute ephemeral marker.
func AnchorClaudeCacheWithTTL(body []byte, ttl string) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}

	// 1. Normalize bare content objects in messages
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				normalizeMessageContent(mRaw)
			}
		}
	}

	// 2. Strip cache_control from deferred tools, anchor last cacheable tool
	if toolsRaw, ok := req["tools"].([]any); ok && len(toolsRaw) > 0 {
		last := LastCacheableToolIndex(toolsRaw)
		for i, t := range toolsRaw {
			if m, ok := t.(map[string]any); ok {
				if v, exists := m["defer_loading"]; exists && v == true {
					delete(m, "cache_control")
				}
				if i == last {
					want := claudeCacheAnchor(ttl)
					if cur, ok := m["cache_control"].(map[string]any); !ok || cur["type"] != "ephemeral" || cur["ttl"] != want["ttl"] {
						m["cache_control"] = want
					}
				} else if _, had := m["cache_control"]; had {
					delete(m, "cache_control")
				}
			}
		}
	}

	// 3. Head anchor for system prompt
	if sys, ok := req["system"].([]any); ok && len(sys) > 0 {
		lastSys := len(sys) - 1
		for i, sb := range sys {
			if m, ok := sb.(map[string]any); ok {
				if i == lastSys {
					want := claudeCacheAnchor(ttl)
					if cur, ok := m["cache_control"].(map[string]any); !ok || cur["type"] != "ephemeral" || cur["ttl"] != want["ttl"] {
						m["cache_control"] = want
					}
				} else {
					delete(m, "cache_control")
				}
			}
		}
	}

	// 4. Budget guard: if already >= the marker budget, cap and return
	if countCacheControlBlocks(req) >= cacheControlMarkerBudget {
		capCacheControlBlocks(req)
		if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
			return out
		}
		return body
	}

	// 5. A tool loop's final tool results sit after the head anchors, so they
	//    get the remaining slot of the budget when one is free.
	markFinalToolResults(req, len(body))

	// 6. Ensure total cache_control blocks <= the marker budget.
	capCacheControlBlocks(req)

	out, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

// emptyToolInput reports whether a tool_use block carries no arguments. A call
// with none cannot be answered: Claude clients validate the call against the
// tool schema and reject a missing required field.
func emptyToolInput(input any) bool {
	switch v := input.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case string:
		switch strings.TrimSpace(v) {
		case "", "{}", "null":
			return true
		}
	}
	return false
}

// dropArgumentlessToolUses removes tool_use blocks that carry no arguments when
// another call to the same tool in this conversation does carry them, recording
// each removed id in droppedIDs so the paired tool_result goes with it.
//
// A tool that is only ever called bare — TodoWrite with an empty list, a
// list-everything helper — never matches, so its calls survive untouched.
func dropArgumentlessToolUses(messages []any, droppedIDs map[string]bool, changed *bool, drops *sanitizeDrops) {
	withArgs := make(map[string]bool)
	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			if bType, _ := block["type"].(string); bType != "tool_use" {
				continue
			}
			name, _ := block["name"].(string)
			if name != "" && !emptyToolInput(block["input"]) {
				withArgs[name] = true
			}
		}
	}
	if len(withArgs) == 0 {
		return
	}

	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			if bType, _ := block["type"].(string); bType == "tool_use" {
				name, _ := block["name"].(string)
				if withArgs[name] && emptyToolInput(block["input"]) {
					if id, _ := block["id"].(string); id != "" {
						droppedIDs[id] = true
					}
					drops.add("block:tool_use")
					*changed = true
					continue
				}
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}
}

// dropToolResultsForIDs removes tool_result blocks whose tool_use_id names a
// call that is no longer in the conversation. Returns whether anything changed.
func dropToolResultsForIDs(messages []any, droppedIDs map[string]bool, drops *sanitizeDrops) bool {
	if len(droppedIDs) == 0 {
		return false
	}
	changed := false
	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			if bType, _ := block["type"].(string); bType == "tool_result" || bType == "web_search_tool_result" {
				toolUseID, _ := block["tool_use_id"].(string)
				if droppedIDs[toolUseID] {
					drops.add("block:" + bType)
					changed = true
					continue
				}
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}
	return changed
}

// DropArgumentlessToolCalls applies the argumentless-call rule to a Claude body
// headed for a non-Claude lane, where SanitizeClaudePassthrough does not run.
func DropArgumentlessToolCalls(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	messagesRaw, ok := req["messages"].([]any)
	if !ok || len(messagesRaw) == 0 {
		return body
	}
	droppedIDs := make(map[string]bool)
	changed := false
	dropArgumentlessToolUses(messagesRaw, droppedIDs, &changed, nil)
	if dropToolResultsForIDs(messagesRaw, droppedIDs, nil) {
		changed = true
	}
	if !changed {
		return body
	}
	if filtered, dropped := DropNonContentfulClaudeMessages(messagesRaw, ClaudeIntentionalPrefill(body)); dropped {
		messagesRaw = filtered
		req["messages"] = messagesRaw
	}
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// liftMidArraySystemTurns moves system turns that sit anywhere past the head
// into the top-level system field, and reports whether it changed anything.
//
// Anthropic reads a system turn, wherever it appears, as a directive it must be
// able to place: "role 'system' must precede an 'assistant' message or end the
// array; the directive-only form (content: [] with output_config) is accepted
// at any position." A harness that injects a reminder mid-history therefore
// fails the whole request, and the turn stays in history so every later turn
// fails too. Folding the text into the system field keeps the words and the
// conversation.
//
// The directive form is left untouched — the API already places it. A turn with
// nothing to say is dropped rather than moved.
//
// The text is folded into the adjacent user turn (the previous one, else the
// next) rather than the system field: Anthropic caches tools → system →
// messages, so growing the system field with every reminder re-bills the whole
// history each turn. An adjacent user turn keeps the earlier prefix byte-stable.
// Only a turn with no neighbouring user turn falls back to the system field.
func liftMidArraySystemTurns(req map[string]any, messages []any) ([]any, bool) {
	var kept []any
	var moved, pending []string
	changed := false
	for i, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		role, _ := msg["role"].(string)
		if role != "system" || i == 0 {
			if len(pending) > 0 {
				if role == "user" {
					appendClaudeUserText(msg, pending)
				} else {
					moved = append(moved, pending...)
				}
				pending = nil
			}
			kept = append(kept, mRaw)
			continue
		}
		if _, directive := msg["output_config"]; directive {
			kept = append(kept, mRaw)
			continue
		}
		changed = true
		text := claudePlainText(msg["content"])
		if strings.TrimSpace(text) == "" {
			continue
		}
		if len(kept) > 0 {
			if prev, ok := kept[len(kept)-1].(map[string]any); ok && prev["role"] == "user" {
				appendClaudeUserText(prev, []string{text})
				continue
			}
		}
		pending = append(pending, text)
	}
	// Rare: no user turn after the reminder yet. Attaching it to an earlier
	// user turn would rewrite cached history, so fall back to the system field.
	moved = append(moved, pending...)
	if !changed || len(kept) == 0 {
		return messages, false
	}
	if len(moved) > 0 {
		appendClaudeSystemText(req, strings.Join(moved, "\n\n"))
	}
	return kept, true
}

// appendClaudeUserText appends system-reminder text blocks to a user turn. They
// go after existing blocks so any tool_result blocks stay first, as the API
// requires.
func appendClaudeUserText(msg map[string]any, texts []string) {
	var blocks []any
	switch c := msg["content"].(type) {
	case string:
		if c != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": c})
		}
	case []any:
		blocks = c
	case map[string]any:
		// A bare block object: normalizeMessageContent wraps it into an array
		// further down, so wrap it here too rather than dropping its text.
		blocks = []any{c}
	}
	for _, t := range texts {
		blocks = append(blocks, map[string]any{"type": "text", "text": "<system-reminder>\n" + t + "\n</system-reminder>"})
	}
	msg["content"] = blocks
}

// claudePlainText joins the text carried by a message's content, which is a
// string or an array of blocks.
func claudePlainText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, bRaw := range c {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "text" {
				continue
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

// appendClaudeSystemText adds text to the top-level system field whatever shape
// the client sent it in: absent, a string, or a block array.
func appendClaudeSystemText(req map[string]any, text string) {
	switch system := req["system"].(type) {
	case nil:
		req["system"] = text
	case string:
		if strings.TrimSpace(system) == "" {
			req["system"] = text
			return
		}
		req["system"] = system + "\n\n" + text
	case []any:
		req["system"] = append(system, map[string]any{"type": "text", "text": text})
	default:
		req["system"] = text
	}
}

// applyInlineToolEdits replays a client's mid-conversation tool changes
// (inline-tools: tool_addition / tool_removal blocks) into the outgoing tool
// list, then removes those blocks from the history.
//
// A Chat-format upstream reads tools only from the `tools` field. Without this
// replay a tool the client loaded later reaches the model as a bare name: it
// answers with an empty call — {"command"} missing — and the client rejects the
// turn ("The required parameter command is missing") and retries the same
// request, so the loop costs a full prompt each round.
func applyInlineToolEdits(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	msgs, ok := req["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return body
	}
	tools, _ := req["tools"].([]any)
	added := make(map[string]map[string]any)
	var addedOrder []string
	removed := make(map[string]bool)
	changed := false
	kept := make([]any, 0, len(msgs))
	for _, mRaw := range msgs {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		keptBlocks := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				keptBlocks = append(keptBlocks, bRaw)
				continue
			}
			switch bType, _ := block["type"].(string); bType {
			case "tool_addition":
				changed = true
				def, _ := block["tool"].(map[string]any)
				name, _ := def["name"].(string)
				if name == "" {
					continue
				}
				// Claude shape: the typed conversion that follows wraps these
				// into the Chat `{type:"function",function:{…}}` form.
				claudeTool := map[string]any{"name": name}
				if desc, _ := def["description"].(string); desc != "" {
					claudeTool["description"] = desc
				}
				params := def["input_schema"]
				if params == nil {
					params = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				claudeTool["input_schema"] = params
				if _, seen := added[name]; !seen {
					addedOrder = append(addedOrder, name)
				}
				added[name] = claudeTool
			case "tool_removal":
				changed = true
				if name, _ := block["name"].(string); name != "" {
					removed[name] = true
				}
			default:
				keptBlocks = append(keptBlocks, bRaw)
			}
		}
		if len(keptBlocks) == 0 {
			continue
		}
		msg["content"] = keptBlocks
		kept = append(kept, msg)
	}
	if !changed {
		return body
	}
	out := make([]any, 0, len(tools)+len(added))
	for _, tRaw := range tools {
		tool, ok := tRaw.(map[string]any)
		if !ok {
			out = append(out, tRaw)
			continue
		}
		name, _ := tool["name"].(string)
		if removed[name] {
			continue
		}
		if repl, ok := added[name]; ok {
			out = append(out, repl)
			delete(added, name)
			continue
		}
		out = append(out, tRaw)
	}
	for _, name := range addedOrder {
		if repl, ok := added[name]; ok {
			out = append(out, repl)
		}
	}
	req["messages"] = kept
	if len(out) > 0 {
		req["tools"] = out
	} else {
		delete(req, "tools")
	}
	updated, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return updated
}
