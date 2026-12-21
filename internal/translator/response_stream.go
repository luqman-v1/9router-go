package translator

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/log"
)

// The streaming lane: one OpenAI SSE chunk in, Claude SSE events out, with
// the per-session state that lets a message open, stream and close across
// several chunks.

// TranslateOpenAIToClaudeStream converts a single OpenAI SSE chunk JSON payload to Claude SSE format.
// It keys the per-stream translation state by chunk.ID; callers with concurrent
// streams should prefer TranslateOpenAIToClaudeStreamSession to scope state per request.
//
// Without a session key the deferred terminal cannot be flushed at [DONE] (a
// [DONE] payload carries no chunk ID to look the state up by), so a stream
// whose finish deferred the terminal closes only via EnsureStreamClosed —
// which also needs the key. Production callers must use the Session variant.
func TranslateOpenAIToClaudeStream(openaiChunk []byte) ([]byte, error) {
	return TranslateOpenAIToClaudeStreamSession("", openaiChunk)
}

// TranslateOpenAIToClaudeStreamSession is like TranslateOpenAIToClaudeStream but
// scopes the translation state to sessionKey instead of chunk.ID. A stream that
// spans multiple calls MUST pass the same sessionKey every time, and SHOULD
// defer ClearStreamState(sessionKey) after the stream ends so state cannot
// collide with another request or leak.
func TranslateOpenAIToClaudeStreamSession(sessionKey string, openaiChunk []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(openaiChunk)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if string(trimmed) == "[DONE]" {
		if tail := flushDeferredTerminal(sessionKey); len(tail) > 0 {
			return append(tail, []byte("data: [DONE]\n\n")...), nil
		}
		return []byte("data: [DONE]\n\n"), nil
	}

	var isDone bool
	var dataPart []byte
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		if rest := bytes.TrimSpace(trimmed[5:]); string(rest) == "[DONE]" {
			isDone = true
		} else {
			dataPart = rest
		}
	} else {
		dataPart = trimmed
	}

	if isDone {
		if tail := flushDeferredTerminal(sessionKey); len(tail) > 0 {
			return append(tail, []byte("data: [DONE]\n\n")...), nil
		}
		return []byte("data: [DONE]\n\n"), nil
	}

	// Some upstreams (opencode free-tier) split one JSON object across multiple
	// SSE events. Rejoin any buffered tail of a previously-truncated payload
	// before parsing. Only possible with a stable sessionKey.
	if sessionKey != "" {
		statesMu.Lock()
		if prev, ok := pendingJSON[sessionKey]; ok {
			dataPart = append(prev.data, dataPart...)
			delete(pendingJSON, sessionKey)
		}
		statesMu.Unlock()
	}

	var chunk OpenAIChunk
	if err := json.Unmarshal(dataPart, &chunk); err != nil {
		if sessionKey != "" && isTruncatedJSON(err) && len(dataPart) < maxPendingJSON {
			// The retained fragment must own its bytes: dataPart aliases the
			// caller's scan buffer (bufio.Scanner reuses it across lines), and
			// the fragment outlives this call. Copy exactly here — the rare
			// truncated-fragment path — instead of copying every chunk on the
			// way in, which is what the pre-#1629 code did.
			statesMu.Lock()
			pendingJSON[sessionKey] = pendingFragment{data: append([]byte(nil), dataPart...), createdAt: time.Now()}
			statesMu.Unlock()
			return nil, nil // hold the fragment until the continuation arrives
		}
		return nil, fmt.Errorf("unmarshal stream chunk: %w", err)
	}

	stateKey := sessionKey
	if stateKey == "" {
		stateKey = chunk.ID
	}
	if stateKey == "" {
		stateKey = "default-session"
	}

	statesMu.Lock()
	pruneStaleStatesLockedThrottled()
	state, exists := states[stateKey]
	if !exists {
		// Zero-choice sidecars (OpenCode inference-cost, usage-only after finish)
		// must not bootstrap a fake Claude message.
		if len(chunk.Choices) == 0 {
			statesMu.Unlock()
			return nil, nil
		}
		cleanID := strings.Replace(chunk.ID, "chatcmpl-", "", 1)
		if cleanID == "" || cleanID == "chat" {
			cleanID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
		}
		modelName := chunk.Model
		if modelName == "" {
			modelName = "claude-3-5-sonnet"
		}
		state = &StreamState{
			CreatedAt:      time.Now(),
			MessageId:      cleanID,
			Model:          modelName,
			ToolCalls:      make(map[int]ToolCallState),
			ToolArgBuffers: make(map[int]*strings.Builder),
		}
		states[stateKey] = state
	}
	statesMu.Unlock()

	var results []map[string]any

	if chunk.Usage != nil {
		if state.Usage == nil {
			state.Usage = &OpenAIUsage{}
		}
		if chunk.Usage.PromptTokens > 0 {
			state.Usage.PromptTokens = chunk.Usage.PromptTokens
		}
		if chunk.Usage.CompletionTokens > 0 {
			state.Usage.CompletionTokens = chunk.Usage.CompletionTokens
		}
		if cached := chunk.Usage.GetCachedTokens(); cached > 0 {
			state.Usage.CachedTokens = cached
		}
		if chunk.Usage.CacheCreationInputTokens > 0 {
			state.Usage.CacheCreationInputTokens = chunk.Usage.CacheCreationInputTokens
		}
		if chunk.Usage.CompletionTokensDetails != nil {
			state.Usage.CompletionTokensDetails = chunk.Usage.CompletionTokensDetails
		}
		// Deferred terminal: the finish chunk already went by without usage,
		// and this trailing chunk is where stream_options.include_usage
		// delivers it. Close the message now with the real numbers.
		if state.FinishReason != "" && !state.TerminalSent {
			state.TerminalSent = true
			results = append(results, claudeTerminalEvents(state)...)
		}
	}

	// 1. Message Start
	if !state.MessageStartSent {
		state.MessageStartSent = true
		state.PromptEstimate = promptEstimateFor(sessionKey)
		results = append(results, map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            state.MessageId,
				"type":          "message",
				"role":          "assistant",
				"model":         state.Model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage": map[string]any{
					"input_tokens":  0,
					"output_tokens": 0,
				},
			},
		})
	}

	if len(chunk.Choices) == 0 {
		if len(results) > 0 {
			var buf bytes.Buffer
			for _, res := range results {
				buf.WriteString(formatSSE(res))
			}
			return buf.Bytes(), nil
		}
		return nil, nil
	}

	choice := chunk.Choices[0]
	delta := choice.Delta

	// 2. Reasoning
	reasoningContent := extractReasoningText(delta)
	if reasoningContent != "" {
		stopTextBlock(state, &results)
		if !state.ThinkingBlockStarted {
			state.ThinkingBlockIndex = state.NextBlockIndex
			state.NextBlockIndex++
			state.ThinkingBlockStarted = true
			results = append(results, map[string]any{
				"type":  "content_block_start",
				"index": state.ThinkingBlockIndex,
				"content_block": map[string]any{
					"type":     "thinking",
					"thinking": "",
				},
			})
		}
		results = append(results, map[string]any{
			"type":  "content_block_delta",
			"index": state.ThinkingBlockIndex,
			"delta": map[string]any{
				"type":     "thinking_delta",
				"thinking": reasoningContent,
			},
		})
	}

	// 3. Content — buffer once a DeepSeek DSML marker appears so raw markup is
	// never streamed to the client; cleaned text and DSML tool calls are emitted
	// at finish instead.
	//
	// To avoid O(N^2) buffer scans on non-DSML streams, text is streamed as it
	// arrives. Only a trailing '<' that might begin a DSML tag (split across
	// chunk boundaries) is held back until the next chunk decides. Once a DSML
	// open tag is confirmed, the remainder is buffered and cleaned at finish.
	// Text already streamed is never re-emitted, so there is no duplicated
	// prose.
	contentText := deltaContentString(delta.Content)
	if contentText != "" {
		if state.DSMLBuffered {
			// Already in DSML mode: hold everything for finish-time cleanup.
			state.DSMLBuffer += contentText
		} else {
			combined := state.DSMLBuffer + contentText
			if loc := dsmlAnyOpen.FindStringIndex(combined); loc != nil {
				// A DSML open tag starts at loc[0]. Stream the prose before it,
				// then hold the tag and everything after for finish-time cleanup.
				if loc[0] > 0 {
					streamText(state, &results, combined[:loc[0]])
				}
				state.DSMLBuffer = combined[loc[0]:]
				state.DSMLBuffered = true
			} else {
				// No DSML tag yet. Stream everything except a trailing '<' that
				// could begin a DSML tag in the next chunk (split boundary).
				stream, hold := dsmlStreamSplit(combined)
				if stream != "" {
					streamText(state, &results, stream)
				}
				state.DSMLBuffer = hold
			}
		}
	}

	// 4. Tool calls
	for _, tc := range delta.ToolCalls {
		idx := 0
		if tc.Index != nil {
			idx = *tc.Index
		}
		if tc.ID == "" {
			// Id-less upstreams (older llama.cpp/new-api) stream only
			// {index, function:{name}}. Register the block on the first named
			// delta with a minted id, or the buffered arguments are silently
			// dropped at finish. Arguments-only deltas for an idx with neither
			// registration nor name stay dropped.
			if _, exists := state.ToolCalls[idx]; !exists && tc.Function != nil {
				if toolName := UncloakToolName(tc.Function.Name, nil); toolName != "" {
					tc.ID = fmt.Sprintf("call_%s_%d_%d", toolName, time.Now().UnixNano(), idx)
				}
			}
		}
		if tc.ID != "" {
			// If we already have this tool idx, don't create a new block — it's a delta for the same tool (e.g. Codex streaming where first chunk has name, second has arguments with same id)
			if _, exists := state.ToolCalls[idx]; exists {
				// Already have this tool, skip block creation, just buffer arguments below
			} else {
				// New tool — don't fallback to ID when Function.Name is empty (decolua/9router#2077)
				if tc.Function == nil || tc.Function.Name == "" {
					continue
				}
				toolName := UncloakToolName(tc.Function.Name, nil)
				if toolName == "" {
					continue
				}
				stopThinkingBlock(state, &results)
				stopTextBlock(state, &results)
				toolBlockIndex := state.NextBlockIndex
				state.NextBlockIndex++
				state.ToolCalls[idx] = ToolCallState{
					ID:         SanitizeClaudeToolID(tc.ID),
					Name:       toolName,
					BlockIndex: toolBlockIndex,
				}
				results = append(results, map[string]any{
					"type":  "content_block_start",
					"index": toolBlockIndex,
					"content_block": map[string]any{
						"type":  "tool_use",
						"id":    SanitizeClaudeToolID(tc.ID),
						"name":  toolName,
						"input": map[string]any{},
					},
				})
			}
		}
		if tc.Function != nil && tc.Function.Arguments != "" {
			state.ToolArgBuffers[idx] = toolArgBufferAppend(state.ToolArgBuffers, idx, tc.Function.Arguments)
		}
	}

	// 5. Finish reason
	if choice.FinishReason != nil {
		stopThinkingBlock(state, &results)
		stopTextBlock(state, &results)
		flushDSML(state, &results)
		for idx, toolInfo := range state.ToolCalls {
			buffered := toolArgBufferString(state.ToolArgBuffers, idx)
			if buffered == "" {
				log.Debug("translator", "tool call carries no arguments", "tool", toolInfo.Name, "id", toolInfo.ID)
			}
			sanitized := sanitizeToolArgs(toolInfo.Name, buffered)
			results = append(results, map[string]any{
				"type":  "content_block_delta",
				"index": toolInfo.BlockIndex,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": sanitized,
				},
			})
			results = append(results, map[string]any{
				"type":  "content_block_stop",
				"index": toolInfo.BlockIndex,
			})
		}
		state.FinishReason = *choice.FinishReason
		state.ToolsFlushed = true
		if state.Usage != nil {
			// Usage arrived on the finish chunk itself: close the message now.
			state.TerminalSent = true
			results = append(results, claudeTerminalEvents(state)...)
		}
		// Usage not known yet: the terminal is deferred. With
		// stream_options.include_usage an OpenAI stream carries usage on a
		// trailing zero-choice chunk AFTER the finish chunk, so emitting the
		// message_delta here would report zeros and the client's context
		// meter would never move. The usage chunk closes it (see the usage
		// block above); a stream that ends without one is closed by the
		// [DONE] flush or EnsureStreamClosed.
		// NOTE: the state is intentionally left in the map here so callers can
		// still read accumulated usage via GetStreamUsage(sessionKey) after the
		// finish chunk. Cleanup is the caller's job via ClearStreamState (defer).
	}

	var buf bytes.Buffer
	for _, res := range results {
		buf.WriteString(formatSSE(res))
	}
	return buf.Bytes(), nil
}

// EnsureStreamClosed generates closing events (message_delta, message_stop) if a stream
// was interrupted or ended without an explicit terminal from upstream. That
// covers both a finish_reason that never arrived and the deferred terminal of
// a finish whose usage chunk never came.
func EnsureStreamClosed(sessionKey string) []byte {
	if sessionKey == "" {
		return nil
	}
	statesMu.Lock()
	state, exists := states[sessionKey]
	statesMu.Unlock()
	if !exists || state == nil {
		return nil
	}
	if state.TerminalSent {
		return nil // Already cleanly closed
	}

	if state.FinishReason == "" {
		state.FinishReason = "stop"
	}
	state.TerminalSent = true
	var results []map[string]any

	if !state.MessageStartSent {
		state.MessageStartSent = true
		state.PromptEstimate = promptEstimateFor(sessionKey)
		results = append(results, map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            state.MessageId,
				"type":          "message",
				"role":          "assistant",
				"model":         state.Model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage": map[string]any{
					"input_tokens":  0,
					"output_tokens": 0,
				},
			},
		})
	}

	stopThinkingBlock(state, &results)
	flushDSML(state, &results)
	stopTextBlock(state, &results)

	// The finish chunk already emitted these blocks when it carried a
	// finish_reason; re-emitting them here would send content_block_delta after
	// content_block_stop, which Claude Code rejects as a malformed stream.
	if !state.ToolsFlushed {
		state.ToolsFlushed = true
		for idx, toolInfo := range state.ToolCalls {
			buffered := toolArgBufferString(state.ToolArgBuffers, idx)
			if buffered == "" {
				log.Debug("translator", "tool call carries no arguments", "tool", toolInfo.Name, "id", toolInfo.ID)
			}
			sanitized := sanitizeToolArgs(toolInfo.Name, buffered)
			results = append(results, map[string]any{
				"type":  "content_block_delta",
				"index": toolInfo.BlockIndex,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": sanitized,
				},
			})
			results = append(results, map[string]any{
				"type":  "content_block_stop",
				"index": toolInfo.BlockIndex,
			})
		}
	}

	results = append(results, claudeTerminalEvents(state)...)

	var buf bytes.Buffer
	for _, res := range results {
		buf.WriteString(formatSSE(res))
	}
	return buf.Bytes()
}
