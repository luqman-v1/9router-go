package executor

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// ---- Codex Responses API SSE → Chat SSE ----

type CodexStreamState struct {
	CurrentEvent      string
	OutputLength      int
	ToolCallCount     int
	Completed         bool   // response.completed seen — finish chunk already emitted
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
	outputIndex, ok := event["output_index"].(float64)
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
			if outputIndex, ok := event["output_index"].(float64); ok {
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
	case "response.completed":
		state.Completed = true
		finishReason := "stop"
		if state.ToolCallCount > 0 {
			finishReason = "tool_calls"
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
		if v, ok := usage[f.from].(float64); ok {
			chunkUsage[f.to] = int(v)
		}
	}
	if inDetails, ok := usage["input_tokens_details"].(map[string]any); ok {
		if cTok, ok := inDetails["cached_tokens"].(float64); ok {
			chunkUsage["prompt_tokens_details"] = map[string]any{"cached_tokens": int(cTok)}
		}
	}
	if outDetails, ok := usage["output_tokens_details"].(map[string]any); ok {
		if rTok, ok := outDetails["reasoning_tokens"].(float64); ok {
			chunkUsage["completion_tokens_details"] = map[string]any{"reasoning_tokens": int(rTok)}
		}
	}
	return chunkUsage
}

// toolCallIndex returns the OpenAI tool-call id + index for a Codex event.
// It uses the upstream call_id (falling back to a stable fabricated id) and
// assigns an index on first sight, so all fragments of one call share them.
func toolCallIndex(state *CodexStreamState, event map[string]any) (string, int) {
	if state.ToolCallIdx == nil {
		state.ToolCallIdx = make(map[string]int)
	}
	id, _ := event["call_id"].(string)
	if id == "" {
		id = state.CurrentToolCallID
	}
	if id == "" {
		id = fmt.Sprintf("call_%d", state.ToolCallCount)
	}
	if idx, ok := state.ToolCallIdx[id]; ok {
		return id, idx
	}
	idx := state.ToolCallCount
	state.ToolCallIdx[id] = idx
	state.ToolCallCount++
	return id, idx
}

func handleCodexStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	responseID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	state := &CodexStreamState{}

	// A Responses client and a Responses endpoint already agree: relaying the
	// body untouched keeps the fields the native API owns (previous_response_id,
	// item ids, store) instead of round-tripping them through Chat Completions.
	if translator.IsResponsesClient(req.Ctx) {
		return passthroughResponses(w, req, upstream)
	}

	if req.IsStream {
		hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
		defer hw.Close()

		if !req.TranslateResp {
			// Streaming to OpenAI-compatible client
			flusher := proxy.WriteSSEHeaders(hw)
			doneSeen := false

			err := proxy.ScanStream(upstream, func(payload []byte) {
				if doneSeen {
					return
				}
				data := string(payload)
				if data == "[DONE]" {
					doneSeen = true
					// A failed, empty turn must not be closed with a
					// fabricated success terminal: a client reads
					// finish_reason "stop" as a served answer, which is the
					// empty response #334 reports. The post-scan branch below
					// ends it with the error frame instead.
					if !codexFailedEmptyTurn(state) {
						_ = writeSSEFinish(hw, flusher, req, state, responseID, created)
					}
					return
				}

				out := ProcessCodexEvent(data, state, responseID, created)
				for _, chunk := range out {
					markTTFT(req, req.StartTime)
					if req.ResponseBuf != nil {
						_, _ = req.ResponseBuf.Write([]byte(chunk))
					}
					if _, werr := hw.Write([]byte(chunk)); werr != nil {
						return
					}
				}
				if flusher != nil {
					flusher.Flush()
				}
			})

			// HTTP 200 is already committed and the codex turn failed with no
			// content, so the only place left to report it is in-band. Before
			// this, a schema rejection was closed with a fabricated
			// finish_reason "stop" on an empty answer, which reads to the client
			// as a served turn and lets combo fallback settle on a model that
			// said nothing (#334).
			if codexFailedEmptyTurn(state) {
				errStatus, errMsg := codexEventErrorInfo(state.UpstreamErr)
				if _, werr := hw.Write(proxy.BuildStreamErrorBytes(errStatus, errMsg, proxy.SSEFormatOpenAI)); werr != nil {
					return werr
				}
				if flusher != nil {
					flusher.Flush()
				}
				return codexUpstreamError(state.UpstreamErr)
			}

			if !doneSeen {
				return writeSSEFinish(hw, flusher, req, state, responseID, created)
			}
			return err
		}

		// Streaming with Claude translation (/v1/messages)
		flusher := proxy.WriteSSEHeaders(hw)
		sessionKey := translator.NewSessionKey("stream")
		defer translator.ClearStreamState(sessionKey)
		// Body-size input estimate seeded before the first chunk: the
		// terminal usage block falls back to it when the upstream never
		// reports usage, so the client's context meter still moves and
		// auto-compact can fire.
		if est := translator.PromptEstimateFromContext(req.Ctx); est > 0 {
			translator.SeedStreamPromptEstimate(sessionKey, est)
		}

		doneSeen := false
		err := proxy.ScanStream(upstream, func(payload []byte) {
			if doneSeen {
				return
			}
			data := string(payload)
			if data == "[DONE]" {
				doneSeen = true
				return
			}

			out := ProcessCodexEvent(data, state, responseID, created)
			for _, chunk := range out {
				chunkBytes := []byte(chunk)
				translated, terr := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, chunkBytes)
				if terr != nil {
					log.Error("executor", "translate codex stream error", "error", terr)
					continue
				}
				if translated == nil {
					continue
				}
				markTTFT(req, req.StartTime)
				if req.ResponseBuf != nil {
					_, _ = req.ResponseBuf.Write(translated)
				}
				if _, werr := hw.Write(translated); werr != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
		})

		// A failed turn and a finished one are not the same thing. The
		// translator below emits a message_delta with stop_reason "end_turn"
		// for an empty answer, which Claude Code reads as a served turn with
		// no text — the empty response reported in #334. When the upstream
		// recorded a failure and produced nothing, end the turn with the
		// gateway's error frame instead (the same in-band shape openai.go and
		// bedrock.go emit after HTTP 200 is committed).
		if codexFailedEmptyTurn(state) {
			errStatus, errMsg := codexEventErrorInfo(state.UpstreamErr)
			if _, werr := hw.Write(proxy.BuildStreamErrorBytes(errStatus, errMsg, proxy.SSEFormatClaude)); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
			translator.SetUsage(req.Ctx, &translator.OpenAIUsage{})
			return codexUpstreamError(state.UpstreamErr)
		}

		// Finish stream
		if !state.Completed {
			finishChunk := []byte(fmt.Sprintf("data: %s\n\n", fmt.Sprintf(`{"id":"%s","object":"chat.completion.chunk","created":%d,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, responseID, created)))
			if translated, terr := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, finishChunk); terr == nil && translated != nil {
				hw.Write(translated)
			}
		}
		doneChunk := []byte("data: [DONE]\n\n")
		if translated, terr := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, doneChunk); terr == nil && translated != nil {
			hw.Write(translated)
		}
		if flusher != nil {
			flusher.Flush()
		}

		if usage := translator.GetStreamUsage(sessionKey); usage != nil {
			translator.SetUsage(req.Ctx, usage)
		} else if state.Usage != nil {
			translator.SetUsage(req.Ctx, state.Usage)
		} else {
			translator.SetUsage(req.Ctx, &translator.OpenAIUsage{
				CompletionTokens: state.OutputLength / 4,
			})
		}
		return err
	}

	// Non-streaming (req.IsStream == false). sseBuf is capped: a slow,
	// huge, or endless upstream stream must not expand the heap without
	// bound (same 10MB discipline as proxy.openai non-stream reads).
	const maxCodexSSEBytes = 10 << 20
	var sseBuf bytes.Buffer
	var sseTruncated bool
	_ = proxy.ScanStream(upstream, func(payload []byte) {
		if sseTruncated {
			return
		}
		data := string(payload)
		if data == "[DONE]" {
			return
		}
		out := ProcessCodexEvent(data, state, responseID, created)
		for _, chunk := range out {
			if sseBuf.Len()+len(chunk) > maxCodexSSEBytes {
				sseTruncated = true
				return
			}
			sseBuf.WriteString(chunk)
		}
	})

	// Upstream error events must fail loudly, never masquerade as an empty
	// 200. Parse status/message from the recorded event (default 502).
	if len(state.UpstreamErr) > 0 && state.OutputLength == 0 && state.ToolCallCount == 0 {
		return codexUpstreamError(state.UpstreamErr)
	}
	converted, ok := sseToOpenAIJSON(sseBuf.Bytes())
	if !ok {
		if len(state.UpstreamErr) > 0 {
			return codexUpstreamError(state.UpstreamErr)
		}
		// Upstream answered 200 with an event stream that never carried a
		// completion. Fabricating `content: ""` here read to the client as a
		// served empty turn and ended combo fallback on this model, so report
		// the 502 and let the router move on.
		return proxy.UpstreamFailure(http.StatusBadGateway, proxy.NoCompletionInStream)
	}
	if state.Usage != nil {
		translator.SetUsage(req.Ctx, state.Usage)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(converted), req.TranslateResp, req.ResponseBuf)
}

// codexUpstreamError converts a recorded upstream {"type":"error",...} event
// into an UpstreamError (default 502). FreeTierError / access gates map to
// 403 so fallback treats them as credential problems, not capacity.
func codexUpstreamError(raw []byte) error {
	status, msg := codexEventErrorInfo(raw)
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": msg, "type": "upstream_error", "code": status},
	})
	return &proxy.UpstreamError{StatusCode: status, Body: body}
}

// codexEventErrorInfo reads the status and message out of a recorded upstream
// error event (default 502 / "upstream error"). Both the returned error and
// the in-band frame come through here so the two cannot disagree about what
// went wrong: the client's error line and the failure row show one message.
func codexEventErrorInfo(raw []byte) (int, string) {
	var event struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	status := http.StatusBadGateway
	msg := "upstream error"
	if err := json.Unmarshal(raw, &event); err == nil {
		if event.Error.Message != "" {
			msg = event.Error.Message
		}
		t := strings.ToLower(event.Error.Type)
		if strings.Contains(t, "freetier") || strings.Contains(t, "forbidden") || strings.Contains(t, "auth") {
			status = http.StatusForbidden
		}
	}
	return status, msg
}

// normalizeCodexFailureEvent rewrites a terminal response.failed event into
// the {"type":"error","error":{...}} shape codexUpstreamError parses. The
// upstream puts its reason under response.error, so without this the schema
// rejection that failed the turn is reported as a generic 502.
func normalizeCodexFailureEvent(event map[string]any) map[string]any {
	resp, ok := event["response"].(map[string]any)
	if !ok {
		return event
	}
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		return event
	}
	return map[string]any{"type": "error", "error": errObj}
}

// codexFailedEmptyTurn reports a turn the upstream failed that produced no
// content: an error event was recorded and not a single delta or tool call
// followed. There is no answer to serve, so the turn must be closed with the
// gateway's error frame rather than a fabricated successful terminal. An
// error after content is a different case — the client keeps the partial
// reply — which is why this is not simply "an error was recorded".
func codexFailedEmptyTurn(state *CodexStreamState) bool {
	return len(state.UpstreamErr) > 0 && state.OutputLength == 0 && state.ToolCallCount == 0
}

// writeSSEFinish writes the closing [DONE] frame and records usage. If the
// upstream never sent response.completed, it emits the finish chunk first so
// clients always see a terminal frame exactly once.
func writeSSEFinish(w http.ResponseWriter, flusher http.Flusher, req *Request, state *CodexStreamState, responseID string, created int64) error {
	if !state.Completed {
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{},
				"finish_reason": "stop",
			}},
		}
		if b, err := json.Marshal(chunk); err == nil {
			if _, werr := w.Write([]byte(fmt.Sprintf("data: %s\n\n", string(b)))); werr != nil {
				return werr
			}
		}
	}
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}

	if state.Usage != nil {
		translator.SetUsage(req.Ctx, state.Usage)
	} else {
		translator.SetUsage(req.Ctx, &translator.OpenAIUsage{
			CompletionTokens: state.OutputLength / 4,
		})
	}
	return nil
}
