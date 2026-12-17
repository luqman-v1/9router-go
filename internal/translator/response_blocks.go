package translator

import (
	"bytes"
	"fmt"
	"strings"
)

// The Claude content-block primitives: opening and closing thinking, text and
// tool blocks, the terminal pair, and the DSML buffer split. Every translator
// that emits Claude events composes these, so they sit together instead of
// inside one of the callers.

func stopThinkingBlock(state *StreamState, results *[]map[string]any) {
	if !state.ThinkingBlockStarted {
		return
	}
	*results = append(*results, map[string]any{
		"type":  "content_block_stop",
		"index": state.ThinkingBlockIndex,
	})
	state.ThinkingBlockStarted = false
}

func stopTextBlock(state *StreamState, results *[]map[string]any) {
	if !state.TextBlockStarted || state.TextBlockClosed {
		return
	}
	state.TextBlockClosed = true
	*results = append(*results, map[string]any{
		"type":  "content_block_stop",
		"index": state.TextBlockIndex,
	})
	state.TextBlockStarted = false
}

// claudeStopReason maps an OpenAI finish_reason to its Anthropic stop_reason.
func claudeStopReason(finish string) string {
	switch finish {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

// claudeFinalUsage renders the client-facing usage block for the terminal
// message_delta. Anthropic and OpenAI disagree on the prompt count: OpenAI's
// prompt_tokens is cache-INCLUSIVE while Anthropic's input_tokens counts only
// uncached input, with cache reads reported separately. Emitting the inclusive
// count AND cache_read_input_tokens made Claude Code (which sums them) read
// the context meter high, so the inclusive count is split here. When the
// upstream never reported prompt tokens at all (a chat upstream that ignores
// stream_options.include_usage), the seeded body-size estimate stands in so
// the client's meter still moves and auto-compact can fire.
func claudeFinalUsage(state *StreamState) map[string]any {
	input, output, cached, cacheCreation := 0, 0, 0, 0
	if state.Usage != nil {
		output = state.Usage.CompletionTokens
		cached = state.Usage.GetCachedTokens()
		cacheCreation = state.Usage.CacheCreationInputTokens
		input = state.Usage.PromptTokens - cached
		if input < 0 {
			input = 0
		}
		// Stamp the cost the ledger will record, then carry it on the wire
		// beside the counts it was computed from (issue #2688).
		state.Usage.StampCost(state.PricingProvider, state.PricingModel)
	}
	if input == 0 && state.PromptEstimate > 0 {
		input = state.PromptEstimate
	}
	finalUsage := map[string]any{
		"input_tokens":  input,
		"output_tokens": output,
	}
	if cached > 0 {
		finalUsage["cache_read_input_tokens"] = cached
	}
	if cacheCreation > 0 {
		finalUsage["cache_creation_input_tokens"] = cacheCreation
	}
	if state.Usage != nil && state.Usage.CostDetails != nil {
		finalUsage["cost"] = state.Usage.Cost
		finalUsage["cost_details"] = state.Usage.CostDetails
	}
	return finalUsage
}

// claudeTerminalEvents builds the terminal message_delta + message_stop pair.
func claudeTerminalEvents(state *StreamState) []map[string]any {
	return []map[string]any{
		{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason":   claudeStopReason(state.FinishReason),
				"stop_sequence": nil,
			},
			"usage": claudeFinalUsage(state),
		},
		{"type": "message_stop"},
	}
}

// flushDeferredTerminal emits the terminal pair for a session that saw its
// finish_reason but whose usage chunk never arrived before the stream ended.
// It returns nil when there is nothing deferred.
func flushDeferredTerminal(sessionKey string) []byte {
	if sessionKey == "" {
		return nil
	}
	statesMu.Lock()
	defer statesMu.Unlock()
	state, ok := states[sessionKey]
	if !ok || state == nil || state.TerminalSent || state.FinishReason == "" {
		return nil
	}
	state.TerminalSent = true
	var buf bytes.Buffer
	for _, res := range claudeTerminalEvents(state) {
		buf.WriteString(formatSSE(res))
	}
	return buf.Bytes()
}

// flushDSML appends any DeepSeek DSML tool calls accumulated in the stream's
// content buffer as Claude tool_use blocks, and streams the cleaned prose as a
// text block. Called once per stream: at the finish chunk and, if the finish
// never arrived, from EnsureStreamClosed. Idempotent via DSMLBuffered.
func flushDSML(state *StreamState, results *[]map[string]any) {
	if !state.DSMLBuffered {
		// Stream ended while DSMLBuffer held a deferred split-tag probe
		// (trailing "<", "<|", "<|DSML", ...) that never completed into a
		// DSML tag: emit the held-back bytes as plain text instead of
		// dropping them at stream termination.
		if state.DSMLBuffer != "" {
			streamText(state, results, state.DSMLBuffer)
			state.DSMLBuffer = ""
		}
		return
	}
	cleaned, calls := ExtractDSMLToolCalls(state.DSMLBuffer, nil)

	if cleaned != "" {
		if !state.TextBlockStarted {
			state.TextBlockIndex = state.NextBlockIndex
			state.NextBlockIndex++
			state.TextBlockStarted = true
			state.TextBlockClosed = false
			*results = append(*results, map[string]any{
				"type":          "content_block_start",
				"index":         state.TextBlockIndex,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
		}
		*results = append(*results, map[string]any{
			"type":  "content_block_delta",
			"index": state.TextBlockIndex,
			"delta": map[string]any{"type": "text_delta", "text": cleaned},
		})
		state.TextBlockClosed = true
		*results = append(*results, map[string]any{
			"type":  "content_block_stop",
			"index": state.TextBlockIndex,
		})
		state.TextBlockStarted = false
	}

	for _, call := range calls {
		toolBlockIndex := state.NextBlockIndex
		state.NextBlockIndex++
		id := call.ID
		if id == "" {
			id = fmt.Sprintf("dsml-%d", toolBlockIndex)
		}
		stopThinkingBlock(state, results)
		stopTextBlock(state, results)
		*results = append(*results, map[string]any{
			"type":  "content_block_start",
			"index": toolBlockIndex,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  call.Name,
				"input": map[string]any{},
			},
		})
		if call.Arguments != "" {
			*results = append(*results, map[string]any{
				"type":  "content_block_delta",
				"index": toolBlockIndex,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": call.Arguments,
				},
			})
		}
		*results = append(*results, map[string]any{
			"type":  "content_block_stop",
			"index": toolBlockIndex,
		})
	}
	state.DSMLBuffered = false
}

// streamText appends text_delta events for text, creating a text content block
// on first use and stopping any in-progress thinking block first.
func streamText(state *StreamState, results *[]map[string]any, text string) {
	if text == "" {
		return
	}
	stopThinkingBlock(state, results)
	if !state.TextBlockStarted {
		state.TextBlockIndex = state.NextBlockIndex
		state.NextBlockIndex++
		state.TextBlockStarted = true
		state.TextBlockClosed = false
		*results = append(*results, map[string]any{
			"type":          "content_block_start",
			"index":         state.TextBlockIndex,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
	}
	*results = append(*results, map[string]any{
		"type":  "content_block_delta",
		"index": state.TextBlockIndex,
		"delta": map[string]any{"type": "text_delta", "text": text},
	})
}

// dsmlStreamSplit splits buf into (safe-to-stream text, tail to hold back).
// It holds back a trailing '<' that could begin a DSML tag in the next chunk
// (split-tag boundary), since the tag is not decidable until the following
// bytes arrive. Everything before the held-back tail cannot be the start of a
// DSML tag and is safe to stream immediately.
func dsmlStreamSplit(buf string) (stream, hold string) {
	lt := strings.LastIndexByte(buf, '<')
	if lt < 0 {
		return buf, ""
	}
	tail := buf[lt:]
	if dsmlTagPrefix(tail) {
		return buf[:lt], tail
	}
	return buf, ""
}
