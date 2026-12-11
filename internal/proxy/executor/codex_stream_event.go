package executor

// The Codex Responses API event converter: one upstream event in, the Chat
// Completions chunks it maps to out. The per-stream bookkeeping it needs
// lives beside it.

import (
	json "encoding/json/v2"
	"fmt"
	"strings"

	"9router/proxy/internal/translator"
)

type CodexStreamState struct {
	CurrentEvent      string
	OutputLength      int
	ToolCallCount     int
	Completed         bool   // response.completed or response.incomplete seen — finish chunk already emitted
	UpstreamErr       []byte // raw upstream {"type":"error",...} event, if any
	CurrentToolCallID string
	ToolCallIdx       map[string]int
	ToolCallNames     map[string]string
	ToolCallArgs      map[int]string
	ItemIDToIdx       map[string]int
	OutputIndexToIdx  map[int]int
	AnnouncedToolIDs  map[int]string
	ArgsEmitted       map[int]bool
	Usage             *translator.OpenAIUsage
}

// Responses output indexes include non-tool items (e.g. reasoning), so they
// must be mapped to chat tool indexes rather than used directly.
func (state *CodexStreamState) toolIndexForOutput(event map[string]any) (int, bool) {
	outputIndex, ok := jsonNumber(event["output_index"])
	if !ok {
		return 0, false
	}
	idx, ok := state.OutputIndexToIdx[int(outputIndex)]
	return idx, ok
}

func ProcessCodexEvent(data string, state *CodexStreamState, responseID string, created int64) []string {
	var event map[string]any
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		return nil
	}

	eventType, _ := event["type"].(string)

	// Upstream failure events ({"type":"error",...} and the Responses API's
	// terminal {"type":"response.failed",...}) must surface, never vanish:
	// without this the converter below emits a 200 with empty content for a
	// failed turn (silent success). Record on state; handleCodexStream
	// converts it to an UpstreamError after the scan.
	if eventType == "error" {
		if raw, err := json.Marshal(event); err == nil {
			state.UpstreamErr = raw
		} else {
			state.UpstreamErr = []byte(`{"type":"error"}`)
		}
		return nil
	}
	// response.failed carries the upstream's own reason under response.error;
	// normalize it to the {"error":{...}} shape codexUpstreamError reads so a
	// schema rejection is reported with its real message instead of a
	// generic 502 "upstream error".
	if eventType == "response.failed" {
		if raw, err := json.Marshal(normalizeCodexFailureEvent(event)); err == nil {
			state.UpstreamErr = raw
		} else {
			state.UpstreamErr = []byte(`{"type":"error"}`)
		}
		return nil
	}

	switch eventType {
	case "response.output_text.delta", "response.text.delta":
		delta, _ := event["delta"].(string)
		if delta == "" {
			return nil
		}
		state.OutputLength += len(delta)
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"content": delta},
			}},
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return nil
		}
		return []string{fmt.Sprintf("data: %s\n\n", string(b))}

	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.thought.delta":
		delta, _ := event["delta"].(string)
		if delta == "" {
			return nil
		}
		state.OutputLength += len(delta)
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"reasoning_content": delta},
			}},
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return nil
		}
		return []string{fmt.Sprintf("data: %s\n\n", string(b))}
	case "response.output_item.added":
		item, _ := event["item"].(map[string]any)
		if item == nil {
			return nil
		}
		itemType, _ := item["type"].(string)
		if itemType == "function_call" || itemType == "custom_tool_call" {
			name, _ := item["name"].(string)
			callID, _ := item["call_id"].(string)
			if callID == "" {
				callID, _ = item["id"].(string)
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", state.ToolCallCount)
			}
			itemID, _ := event["item_id"].(string)
			if itemID == "" {
				itemID, _ = item["id"].(string)
			}
			if state.ToolCallIdx == nil {
				state.ToolCallIdx = make(map[string]int)
			}
			if state.ItemIDToIdx == nil {
				state.ItemIDToIdx = make(map[string]int)
			}
			if state.ToolCallNames == nil {
				state.ToolCallNames = make(map[string]string)
			}
			idx, ok := state.ToolCallIdx[callID]
			if !ok && itemID != "" {
				idx, ok = state.ItemIDToIdx[itemID]
			}
			if !ok {
				idx = state.ToolCallCount
				state.ToolCallIdx[callID] = idx
				state.ToolCallCount++
			}
			if itemID != "" {
				state.ItemIDToIdx[itemID] = idx
			}
			if outputIndex, ok := jsonNumber(event["output_index"]); ok {
				if state.OutputIndexToIdx == nil {
					state.OutputIndexToIdx = make(map[int]int)
				}
				state.OutputIndexToIdx[int(outputIndex)] = idx
			}
			state.ToolCallNames[callID] = name
			state.CurrentToolCallID = callID
			if state.AnnouncedToolIDs == nil {
				state.AnnouncedToolIDs = make(map[int]string)
			}
			state.AnnouncedToolIDs[idx] = callID

			chunk := map[string]any{
				"id":      responseID,
				"object":  "chat.completion.chunk",
				"created": created,
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": idx,
							"id":    callID,
							"type":  "function",
							"function": map[string]any{
								"name":      name,
								"arguments": "",
							},
						}},
					},
				}},
			}
			b, err := json.Marshal(chunk)
			if err != nil {
				return nil
			}
			return []string{fmt.Sprintf("data: %s\n\n", string(b))}
		}

	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		delta, _ := event["delta"].(string)
		if delta == "" {
			return nil
		}
		itemID, _ := event["item_id"].(string)
		callID, _ := event["call_id"].(string)
		name, _ := event["name"].(string)
		var idx int
		var ok bool
		if itemID != "" && state.ItemIDToIdx != nil {
			idx, ok = state.ItemIDToIdx[itemID]
		}
		if !ok && callID != "" && state.ToolCallIdx != nil {
			idx, ok = state.ToolCallIdx[callID]
		}
		if !ok {
			idx, ok = state.toolIndexForOutput(event)
		}
		if !ok {
			if callID == "" {
				callID = state.CurrentToolCallID
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", state.ToolCallCount)
			}
			if state.ToolCallIdx == nil {
				state.ToolCallIdx = make(map[string]int)
			}
			idx, ok = state.ToolCallIdx[callID]
			if !ok {
				idx = state.ToolCallCount
				state.ToolCallIdx[callID] = idx
				state.ToolCallCount++
			}
		}
		if announcedID := state.AnnouncedToolIDs[idx]; announcedID != "" {
			callID = announcedID
		}

		if state.ToolCallArgs == nil {
			state.ToolCallArgs = make(map[int]string)
		}
		state.ToolCallArgs[idx] += delta
		if state.ArgsEmitted == nil {
			state.ArgsEmitted = make(map[int]bool)
		}
		state.ArgsEmitted[idx] = true
		fnMap := map[string]any{
			"arguments": delta,
		}
		// Only include name if not already sent (avoid triplication across added/delta/done)
		if name != "" {
			if existing, ok := state.ToolCallNames[callID]; !ok || existing == "" {
				fnMap["name"] = name
			} else if existing != name {
				// For split names, only append remainder
				if !strings.Contains(existing, name) {
					fnMap["name"] = name
				}
			}
		}
		tcMap := map[string]any{
			"index":    idx,
			"type":     "function",
			"function": fnMap,
		}
		if callID != "" && state.AnnouncedToolIDs[idx] == "" {
			tcMap["id"] = callID
		}

		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []map[string]any{tcMap},
				},
			}},
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return nil
		}
		return []string{fmt.Sprintf("data: %s\n\n", string(b))}

	case "response.function_call_arguments.done":
		name, _ := event["name"].(string)
		args, _ := event["arguments"].(string)
		itemID, _ := event["item_id"].(string)
		callID, _ := event["call_id"].(string)
		var idx int
		var ok bool
		if itemID != "" && state.ItemIDToIdx != nil {
			idx, ok = state.ItemIDToIdx[itemID]
		}
		if !ok && callID != "" && state.ToolCallIdx != nil {
			idx, ok = state.ToolCallIdx[callID]
		}
		if !ok {
			idx, ok = state.toolIndexForOutput(event)
		}
		if !ok {
			if callID == "" {
				callID = state.CurrentToolCallID
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", state.ToolCallCount)
			}
			if state.ToolCallIdx == nil {
				state.ToolCallIdx = make(map[string]int)
			}
			idx, ok = state.ToolCallIdx[callID]
			if !ok {
				idx = state.ToolCallCount
				state.ToolCallIdx[callID] = idx
				state.ToolCallCount++
			}
		}
		if announcedID := state.AnnouncedToolIDs[idx]; announcedID != "" {
			callID = announcedID
		}
		// If name wasn't captured before, use it now
		if name == "" && state.ToolCallNames != nil {
			name = state.ToolCallNames[callID]
		}
		if name != "" && state.ToolCallNames != nil {
			if _, ok := state.ToolCallNames[callID]; !ok || state.ToolCallNames[callID] == "" {
				state.ToolCallNames[callID] = name
			}
		}
		// Snapshots are not deltas. Correlate by the same tool index used for
		// emission: Responses events commonly omit call_id and carry item_id.
		if state.ToolCallArgs == nil {
			state.ToolCallArgs = make(map[int]string)
		}
		if existing := state.ToolCallArgs[idx]; existing != "" {
			if !strings.HasPrefix(args, existing) {
				// Bytes already sent cannot be replaced. Never concatenate an
				// incompatible snapshot to them and produce corrupt JSON.
				return nil
			}
			args = strings.TrimPrefix(args, existing)
			if args == "" {
				return nil
			}
		}
		if args != "" {
			state.ToolCallArgs[idx] += args
		}
		// Only include name if not already sent
		fnMapDone := map[string]any{
			"arguments": args,
		}
		if name != "" {
			if _, ok := state.ToolCallNames[callID]; !ok {
				fnMapDone["name"] = name
			} else if state.ToolCallNames[callID] != name && !strings.Contains(state.ToolCallNames[callID], name) {
				fnMapDone["name"] = name
			}
		}
		// If both name and args would be empty, skip
		if len(fnMapDone) == 1 && fnMapDone["arguments"] == "" {
			return nil
		}
		toolCall := map[string]any{
			"index": idx, "type": "function", "function": fnMapDone,
		}
		if callID != "" && state.AnnouncedToolIDs[idx] == "" {
			toolCall["id"] = callID
		}
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []map[string]any{toolCall},
				},
			}},
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return nil
		}
		return []string{fmt.Sprintf("data: %s\n\n", string(b))}

	case "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		if item != nil {
			itemType, _ := item["type"].(string)
			if itemType == "function_call" || itemType == "custom_tool_call" {
				state.CurrentToolCallID = ""
				itemID, _ := event["item_id"].(string)
				if itemID == "" {
					itemID, _ = item["id"].(string)
				}
				callID, _ := item["call_id"].(string)
				if callID == "" {
					callID = itemID
				}
				var idx int
				var ok bool
				if itemID != "" && state.ItemIDToIdx != nil {
					idx, ok = state.ItemIDToIdx[itemID]
				}
				if !ok && callID != "" && state.ToolCallIdx != nil {
					idx, ok = state.ToolCallIdx[callID]
				}
				if !ok {
					idx, _ = state.toolIndexForOutput(event)
				}
				fullArgs, _ := item["arguments"].(string)
				if fullArgs != "" {
					if state.ArgsEmitted != nil && state.ArgsEmitted[idx] {
						return nil
					}
					if existing, ok := state.ToolCallArgs[idx]; ok && existing != "" {
						return nil
					}
					if state.ToolCallArgs == nil {
						state.ToolCallArgs = make(map[int]string)
					}
					state.ToolCallArgs[idx] = fullArgs
					if state.ArgsEmitted == nil {
						state.ArgsEmitted = make(map[int]bool)
					}
					state.ArgsEmitted[idx] = true
					chunk := map[string]any{
						"id":      responseID,
						"object":  "chat.completion.chunk",
						"created": created,
						"choices": []map[string]any{{
							"index": 0,
							"delta": map[string]any{
								"tool_calls": []map[string]any{{
									"index": idx,
									"function": map[string]any{
										"arguments": fullArgs,
									},
								}},
							},
						}},
					}
					b, err := json.Marshal(chunk)
					if err == nil {
						return []string{fmt.Sprintf("data: %s\n\n", string(b))}
					}
				}
			}
		}
		return nil
	case "response.completed", "response.incomplete", "response.done":
		state.Completed = true
		finishReason := "stop"
		if state.ToolCallCount > 0 {
			finishReason = "tool_calls"
		}
		// response.incomplete is a terminal the upstream truncated on purpose:
		// the answer stopped at the output limit or behind the content filter.
		// Reporting it as a plain "stop" told the client a cut turn was whole,
		// so it never continued. The Chat spelling of both is a finish_reason.
		resp, _ := event["response"].(map[string]any)
		status, _ := resp["status"].(string)
		if eventType == "response.incomplete" || status == "incomplete" {
			reason := ""
			if details, ok := resp["incomplete_details"].(map[string]any); ok {
				reason, _ = details["reason"].(string)
			}
			switch reason {
			case "max_output_tokens":
				finishReason = "length"
			case "content_filter":
				finishReason = "content_filter"
			default:
				// No upstream reason, or one with no Chat spelling (a cut
				// tool call): still never report a truncated turn as "stop".
				if finishReason == "stop" {
					finishReason = "length"
				}
			}
		}
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{},
				"finish_reason": finishReason,
			}},
		}
		if resp, ok := event["response"].(map[string]any); ok {
			if chunkUsage := codexUsageMap(resp); len(chunkUsage) > 0 {
				chunk["usage"] = chunkUsage
			}
		}
		if u := translator.ParseResponsesUsage([]byte(data)); u != nil {
			state.Usage = u
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return nil
		}
		return []string{fmt.Sprintf("data: %s\n\n", string(b))}
	}

	return nil
}

// codexUsageMap converts the Responses-shaped usage carried by a
// response.completed event into the Chat Completions usage block that the
// downstream translators and usage accounting read. Cache reads and reasoning
// tokens are carried over verbatim: both are billed at their own rate, so
// losing either under-counts the turn.
func codexUsageMap(resp map[string]any) map[string]any {
	usage, ok := resp["usage"].(map[string]any)
	if !ok {
		return nil
	}

	chunkUsage := map[string]any{}
	for _, f := range []struct{ from, to string }{
		{"input_tokens", "prompt_tokens"},
		{"output_tokens", "completion_tokens"},
		{"total_tokens", "total_tokens"},
	} {
		if v, ok := jsonNumber(usage[f.from]); ok {
			chunkUsage[f.to] = int(v)
		}
	}
	if inDetails, ok := usage["input_tokens_details"].(map[string]any); ok {
		if cTok, ok := jsonNumber(inDetails["cached_tokens"]); ok {
			chunkUsage["prompt_tokens_details"] = map[string]any{"cached_tokens": int(cTok)}
		}
	}
	if outDetails, ok := usage["output_tokens_details"].(map[string]any); ok {
		if rTok, ok := jsonNumber(outDetails["reasoning_tokens"]); ok {
			chunkUsage["completion_tokens_details"] = map[string]any{"reasoning_tokens": int(rTok)}
		}
	}
	return chunkUsage
}
