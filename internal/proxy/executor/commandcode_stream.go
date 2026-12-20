package executor

import (
	"bufio"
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

// ---- CommandCode NDJSON → OpenAI SSE ----

type CommandcodeStreamState struct {
	ResponseID    string
	Created       int64
	Model         string
	ChunkIndex    int
	ToolIndex     int
	ToolIndexByID map[string]int
	OutputLength  int
	FinishReason  string
	Finished      bool
	// ErrorEvent is the raw mid-stream {"type":"error"} event; nil otherwise.
	ErrorEvent map[string]any
	// Usage is the upstream token usage (finish totalUsage, or the last
	// finish-step usage); nil until one arrives.
	Usage map[string]any
}

func BuildCommandcodeChunk(state *CommandcodeStreamState, delta map[string]any, finishReason string) string {
	chunk := map[string]any{
		"id":      state.ResponseID,
		"object":  "chat.completion.chunk",
		"created": state.Created,
		"model":   state.Model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": delta,
		}},
	}
	if finishReason != "" {
		chunk["choices"].([]map[string]any)[0]["finish_reason"] = finishReason
	}
	b, err := json.Marshal(chunk)
	if err != nil {
		return ""
	}
	return string(b)
}

// ParseCommandCodeError extracts HTTP status code and message from a CommandCode error event.
func ParseCommandCodeError(event map[string]any) (int, string) {
	if event == nil {
		return 503, "CommandCode upstream error"
	}
	message := "CommandCode upstream error"
	statusCode := 503

	if errVal, ok := event["error"]; ok {
		if errMap, ok := errVal.(map[string]any); ok {
			if msg, ok := errMap["message"].(string); ok && msg != "" {
				message = msg
			}
			if sc, ok := jsonNumber(errMap["statusCode"]); ok && sc >= 400 && sc <= 599 {
				statusCode = int(sc)
			} else if sc, ok := jsonNumber(errMap["status"]); ok && sc >= 400 && sc <= 599 {
				statusCode = int(sc)
			}
		} else if msg, ok := errVal.(string); ok && msg != "" {
			message = msg
		}
	} else if msg, ok := event["message"].(string); ok && msg != "" {
		message = msg
	}

	if sc, ok := jsonNumber(event["statusCode"]); ok && sc >= 400 && sc <= 599 {
		statusCode = int(sc)
	}

	if statusCode == 503 {
		lower := strings.ToLower(message)
		if strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests") {
			statusCode = 429
		} else if strings.Contains(lower, "unauthorized") || strings.Contains(lower, "invalid api key") || strings.Contains(lower, "authentication") {
			statusCode = 401
		} else if strings.Contains(lower, "payment required") || strings.Contains(lower, "billing") {
			statusCode = 402
		} else if strings.Contains(lower, "quota") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "permission") {
			statusCode = 403
		} else if strings.Contains(lower, "not found") {
			statusCode = 404
		}
	}

	return statusCode, message
}

// handleCommandcodeNonStream answers a `stream:false` request. CommandCode's
// /alpha/generate always returns NDJSON (the client's `stream` is ignored — the
// build hardcode mimics upstream, whose executor forces body.stream = 1), so
// the frames are produced exactly as they are for a streaming client and then
// folded into one chat.completion. Without this a non-streaming client received
// `Content-Type: text/event-stream` and a body its JSON.parse could not read,
// and the dashboard's Test button reported "Provider returned no completion
// choices for this model" (upstream forced-SSE → JSON semantics, executor
// commandcode.js comment).
func handleCommandcodeNonStream(w http.ResponseWriter, req *Request, upstream io.Reader, model string) error {
	collect := &sseCollectWriter{}
	if err := handleCommandcodeStream(collect, req, upstream, model); err != nil {
		return err
	}
	folded, ok := sseToOpenAIJSON(collect.buf.Bytes())
	if !ok {
		return proxy.UpstreamFailure(http.StatusBadGateway, proxy.NoCompletionInStream)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(folded), req.TranslateResp, req.ResponseBuf)
}

func handleCommandcodeStream(w http.ResponseWriter, req *Request, upstream io.Reader, model string) error {
	state := &CommandcodeStreamState{
		ResponseID: fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		Created:    time.Now().Unix(),
		Model:      model,
	}

	// The shared SSE policy (proxy.scanEvents) accepts lines up to 10 MiB, so a
	// frame the gateway relays on every other provider must not be cut here: the
	// 256 KiB cap aborted the stream with bufio.ErrTooLong mid-answer.
	scanner := bufio.NewScanner(upstream)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)

	var headersWritten bool
	// semanticToken reports whether a chunk carries a real content or
	// reasoning delta, rather than an empty role-only or finish frame.
	semanticToken := func(chunk string) bool {
		return strings.Contains(chunk, `"content"`) || strings.Contains(chunk, `"reasoning_content"`)
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		data := line
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(line[5:])
		}
		if data == "[DONE]" {
			continue
		}

		var event map[string]any
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			continue
		}
		eventType, _ := event["type"].(string)

		if eventType == "error" && !headersWritten {
			code, msg := ParseCommandCodeError(event)
			return &proxy.UpstreamError{
				StatusCode: code,
				Body:       jsonErrorBody(msg, "upstream_error", code),
			}
		}

		chunks := ProcessCommandcodeEvent(event, eventType, state)
		if state.ErrorEvent != nil {
			code, msg := ParseCommandCodeError(state.ErrorEvent)
			frame, _ := json.Marshal(map[string]any{
				"error": map[string]any{"message": msg, "type": "upstream_error", "code": code},
			})
			if !headersWritten {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Connection", "keep-alive")
				w.WriteHeader(http.StatusOK)
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
				return err
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			log.Warn("executor", "commandcode mid-stream error", "code", code, "message", msg)
			return nil
		}
		if len(chunks) == 0 {
			continue
		}

		if !headersWritten {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.WriteHeader(http.StatusOK)
			headersWritten = true
		}

		flusher, _ := w.(http.Flusher)
		for _, chunk := range chunks {
			if semanticToken(chunk) {
				markTTFT(req.TTFT, req.StartTime)
			}
			if req.ResponseBuf != nil {
				_, _ = fmt.Fprintf(req.ResponseBuf, "data: %s\n\n", chunk)
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}

	if !headersWritten {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
	}

	flusher, _ := w.(http.Flusher)
	if !state.Finished {
		finishChunk := BuildCommandcodeChunk(state, map[string]any{}, "stop")
		if _, err := fmt.Fprintf(w, "data: %s\n\n", finishChunk); err != nil {
			return err
		}
	}
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}

	translator.SetUsage(req.Ctx, commandcodeUsage(state))

	return scanner.Err()
}

// commandcodeUsage builds the gateway's usage record: real upstream counts
// (input, output, cache reads, reasoning) when Command Code reported them,
// the output-length estimate otherwise.
func commandcodeUsage(state *CommandcodeStreamState) *translator.OpenAIUsage {
	if len(state.Usage) == 0 {
		return &translator.OpenAIUsage{CompletionTokens: state.OutputLength / 4}
	}
	u := &translator.OpenAIUsage{}
	if in, ok := commandcodeTokenField(state.Usage, "inputTokens", "promptTokens"); ok {
		u.PromptTokens = int(in)
	}
	if out, ok := commandcodeTokenField(state.Usage, "outputTokens", "completionTokens"); ok {
		u.CompletionTokens = int(out)
	}
	// Cache reads and writes are billed at their own rate; dropping them
	// reports every turn as fully uncached. Read in both the flat
	// (pre-1.88.5) and the inputTokenDetails (CLI v1.88.5) spellings.
	cached, cacheWrite := commandcodeCacheTokens(state.Usage)
	if cached > 0 {
		u.CachedTokens = cached
		u.PromptTokensDetails = &translator.PromptTokensDetails{CachedTokens: cached}
	}
	if cacheWrite > 0 {
		u.CacheCreationInputTokens = cacheWrite
	}
	if r, ok := commandcodeTokenField(state.Usage, "reasoningTokens"); ok && r > 0 {
		u.CompletionTokensDetails = &translator.CompletionTokensDetails{ReasoningTokens: int(r)}
	}
	return u
}

func ProcessCommandcodeEvent(event map[string]any, eventType string, state *CommandcodeStreamState) []string {
	if state.ToolIndexByID == nil {
		state.ToolIndexByID = make(map[string]int)
	}

	var out []string

	switch eventType {
	case "text-delta":
		text, _ := event["text"].(string)
		if text == "" {
			if d, ok := event["delta"].(string); ok {
				text = d
			}
		}
		if text == "" {
			return nil
		}
		state.OutputLength += len(text)

		delta := map[string]any{"content": text}
		if state.ChunkIndex == 0 {
			delta["role"] = "assistant"
		}
		state.ChunkIndex++
		out = append(out, BuildCommandcodeChunk(state, delta, ""))

	case "reasoning-delta":
		text, _ := event["text"].(string)
		if text == "" {
			return nil
		}
		delta := map[string]any{"reasoning_content": text}
		if state.ChunkIndex == 0 {
			delta["role"] = "assistant"
		}
		state.ChunkIndex++
		out = append(out, BuildCommandcodeChunk(state, delta, ""))

	case "tool-input-start":
		id, _ := event["id"].(string)
		if id == "" {
			if v, ok := event["toolCallId"].(string); ok {
				id = v
			} else {
				id = fmt.Sprintf("call_%d", state.ToolIndex)
			}
		}
		if _, exists := state.ToolIndexByID[id]; !exists {
			state.ToolIndexByID[id] = state.ToolIndex
			state.ToolIndex++
		}
		idx := state.ToolIndexByID[id]
		toolName, _ := event["toolName"].(string)

		delta := map[string]any{
			"tool_calls": []map[string]any{{
				"index":    idx,
				"id":       id,
				"type":     "function",
				"function": map[string]any{"name": toolName, "arguments": ""},
			}},
		}
		out = append(out, BuildCommandcodeChunk(state, delta, ""))

	case "tool-input-delta":
		id, _ := event["id"].(string)
		if id == "" {
			if v, ok := event["toolCallId"].(string); ok {
				id = v
			}
		}
		idx, exists := state.ToolIndexByID[id]
		if !exists {
			return nil
		}
		args, _ := event["delta"].(string)
		delta := map[string]any{
			"tool_calls": []map[string]any{{
				"index":    idx,
				"id":       id,
				"function": map[string]any{"arguments": args},
			}},
		}
		out = append(out, BuildCommandcodeChunk(state, delta, ""))

	case "tool-call":
		id, _ := event["toolCallId"].(string)
		if id == "" {
			return nil
		}
		if _, exists := state.ToolIndexByID[id]; exists {
			return nil
		}
		idx := state.ToolIndex
		state.ToolIndexByID[id] = idx
		state.ToolIndex++

		toolName, _ := event["toolName"].(string)
		var argsStr string
		if input, ok := event["input"].(string); ok {
			argsStr = input
		} else if input, ok := event["input"]; ok {
			b, marshalErr := json.Marshal(input)
			if marshalErr != nil {
				argsStr = "{}"
			} else {
				argsStr = string(b)
			}
		}
		if argsStr == "" {
			argsStr = "{}"
		}

		delta := map[string]any{
			"tool_calls": []map[string]any{{
				"id":       id,
				"type":     "function",
				"function": map[string]any{"name": toolName, "arguments": argsStr},
			}},
		}
		if state.ChunkIndex == 0 {
			delta["role"] = "assistant"
		}
		state.ChunkIndex++
		out = append(out, BuildCommandcodeChunk(state, delta, ""))

	case "finish-step":
		if reason, ok := event["finishReason"].(string); ok {
			state.FinishReason = mapCommandcodeFinishReason(reason)
		}
		if u, ok := event["usage"].(map[string]any); ok {
			state.Usage = u
		}

	case "finish":
		reason := state.FinishReason
		if reason == "" {
			if r, ok := event["finishReason"].(string); ok {
				reason = mapCommandcodeFinishReason(r)
			}
			if reason == "" {
				reason = "stop"
			}
		}
		state.Finished = true

		chunk := BuildCommandcodeChunk(state, map[string]any{}, reason)

		totalUsage, ok := event["totalUsage"].(map[string]any)
		if ok {
			state.Usage = totalUsage
		}
		if totalUsage = state.Usage; len(totalUsage) > 0 {
			usage := map[string]any{}
			if pt, ok := commandcodeTokenField(totalUsage, "inputTokens", "promptTokens"); ok {
				usage["prompt_tokens"] = int(pt)
			}
			if ct, ok := commandcodeTokenField(totalUsage, "outputTokens", "completionTokens"); ok {
				usage["completion_tokens"] = int(ct)
			}
			// Cache reads and reasoning tokens are billed at their own
			// rate; dropping them reports every turn as fully uncached.
			// Read in both the flat (pre-1.88.5) and the inputTokenDetails
			// (CLI v1.88.5) spellings, and carry the cache-write count the
			// 1.88.5 wire reports.
			cached, cacheWrite := commandcodeCacheTokens(totalUsage)
			if cached > 0 {
				usage["prompt_tokens_details"] = map[string]any{"cached_tokens": cached}
			}
			if cacheWrite > 0 {
				usage["cache_creation_input_tokens"] = cacheWrite
			}
			if rt, ok := commandcodeTokenField(totalUsage, "reasoningTokens"); ok && rt > 0 {
				usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": int(rt)}
			}
			if len(usage) > 0 {
				total, hasTotal := jsonNumber(totalUsage["totalTokens"])
				if !hasTotal {
					pt, _ := usage["prompt_tokens"].(int)
					ct, _ := usage["completion_tokens"].(int)
					total = float64(pt + ct)
				}
				usage["total_tokens"] = int(total)
				var parsed map[string]any
				if err := json.Unmarshal([]byte(chunk), &parsed); err != nil {
					log.Warn("executor", "commandcode unmarshal chunk", "error", err)
				} else {
					parsed["usage"] = usage
					b, marshalErr := json.Marshal(parsed)
					if marshalErr != nil {
						log.Warn("executor", "commandcode marshal chunk", "error", marshalErr)
					} else {
						chunk = string(b)
					}
				}
			}
		}
		out = append(out, chunk)

	case "error":
		// Fail loudly instead of streaming the error text as fake content
		// with finish_reason "stop" (upstream 092c84ea): the stream handler
		// emits an in-band OpenAI error frame and ends the stream without a
		// completion, so it reads as an error everywhere downstream.
		state.ErrorEvent = event
		state.Finished = true
	}

	return out
}

// mapCommandcodeFinishReason converts the AI SDK finish reasons Command Code
// emits ("tool-calls", "content-filter", …) to OpenAI finish_reason values;
// passing them through raw makes OpenAI-shaped clients abort with
// "unexpected finish reason 'tool-calls'" (upstream commandcode-to-openai.js).
func mapCommandcodeFinishReason(reason string) string {
	switch reason {
	case "tool-calls", "tool_use":
		return "tool_calls"
	case "content-filter":
		return "content_filter"
	case "error", "":
		return "stop"
	default:
		return reason
	}
}

// commandcodeTokenField reads the first present numeric key; Command Code
// emits AI SDK v5 names (inputTokens/outputTokens), older shapes used
// promptTokens/completionTokens.
func commandcodeTokenField(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return v, true
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		}
	}
	return 0, false
}

// commandcodeCacheTokens reads the cache-read and cache-write counts in the
// two spellings Command Code reports: the flat cachedInputTokens of the
// pre-1.88.5 bridge and the nested inputTokenDetails.cacheReadTokens /
// inputTokenDetails.cacheWriteTokens of CLI v1.88.5 (upstream
// decolua/9router@b114fa9f, usage.js commandcode extractor). The nested
// spelling wins when both are present — it is the 1.88.5 wire's own count.
func commandcodeCacheTokens(usage map[string]any) (cached, cacheWrite int) {
	if c, ok := commandcodeTokenField(usage, "cachedInputTokens"); ok && c > 0 {
		cached = int(c)
	}
	if details, ok := usage["inputTokenDetails"].(map[string]any); ok {
		if c, ok := commandcodeTokenField(details, "cacheReadTokens"); ok && c > 0 {
			cached = int(c)
		}
		if c, ok := commandcodeTokenField(details, "cacheWriteTokens"); ok && c > 0 {
			cacheWrite = int(c)
		}
	}
	return cached, cacheWrite
}
