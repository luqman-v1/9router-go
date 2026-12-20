package executor

import (
	"bufio"
	"bytes"
	"context"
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

// ——— NDJSON event stream ———

// grokEventResponse is one `result.response` object on the NDJSON stream.
type grokEventResponse struct {
	Token         any `json:"token"`
	ModelResponse *struct {
		Message  string `json:"message"`
		Metadata *struct {
			LLMInfo *struct {
				ModelHash string `json:"modelHash"`
			} `json:"llm_info"`
		} `json:"metadata"`
	} `json:"modelResponse"`
	ToolUsageCard   map[string]any `json:"toolUsageCard"`
	ToolUsageCardID string         `json:"toolUsageCardId"`
	LLMInfo         *struct {
		ModelHash string `json:"modelHash"`
	} `json:"llmInfo"`
	ResponseID     string `json:"responseId"`
	CardAttachment *struct {
		JSONData string `json:"jsonData"`
	} `json:"cardAttachment"`
}

// grokChunk is one decoded NDJSON line, pre-classified into the emits the
// bridge above needs.
//
// The thinking channel: upstream's extractor declares a thinkOpened flag for
// the thinking modes but never opens it — every modelResponse.message yields
// as a fullMessage, and the thinking emit is dead code. This port keeps the
// same wire behaviour: modelResponse.message is always the visible message.
type grokChunk struct {
	err        string
	delta      string
	fullMsg    string
	toolCard   map[string]any
	toolCardID string
}

// grokScanNDJSON walks the NDJSON body and hands each decoded chunk to emit.
// Partial or unparsable lines are skipped the way upstream's reader does.
func grokScanNDJSON(body io.Reader, emit func(grokChunk)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event struct {
			Error *struct {
				Message string `json:"message"`
				Code    any    `json:"code"`
			} `json:"error"`
			Result *struct {
				Response *grokEventResponse `json:"response"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Result == nil || event.Result.Response == nil {
			continue
		}
		resp := event.Result.Response
		if event.Error != nil {
			message := event.Error.Message
			if message == "" {
				message = fmt.Sprintf("Grok error: %v", event.Error.Code)
			}
			emit(grokChunk{err: message})
			return nil
		}
		chunk := grokChunk{}
		if resp.ModelResponse != nil {
			// A modelResponse while the thinking channel is open closes it as
			// thinking and then delivers the visible message — the thinking
			// text arrives as modelResponse before the answer tokens.
			if resp.ModelResponse.Message != "" {
				chunk.fullMsg = resp.ModelResponse.Message
			}
		}
		if token, ok := resp.Token.(string); ok {
			chunk.delta = token
		}
		if resp.ToolUsageCard != nil {
			chunk.toolCard = resp.ToolUsageCard
			chunk.toolCardID = resp.ToolUsageCardID
		}
		emit(chunk)
	}
	return scanner.Err()
}

// ForwardGrokWeb routes a chat completion through grok.com's web client.
func ForwardGrokWeb(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
		return proxy.UpstreamFailure(http.StatusBadRequest, "grok-web: request body is not a JSON object")
	}
	messages, _ := body["messages"].([]any)
	if len(messages) == 0 {
		return proxy.UpstreamFailure(http.StatusBadRequest, "grok-web: missing or empty messages array")
	}

	modelName, _ := body["model"].(string)
	route := grokResolveModel(modelName)

	// Client tools (OpenAI `tools`) → manifest injection + native-card/markup
	// bridge. A turn without tools takes the plain flattening path and none of
	// the bridge state exists.
	registry := grokBuildToolRegistry(body)
	var message string
	if registry.enabled {
		message = grokBuildMessage(messages, registry, body["tool_choice"])
	} else {
		message = grokParseMessages(messages)
	}
	if strings.TrimSpace(message) == "" {
		return proxy.UpstreamFailure(http.StatusBadRequest, "grok-web: empty query after processing")
	}

	cookieHeader := grokBuildCookieHeader(req.APIKey)
	if cookieHeader == "" {
		return proxy.UpstreamFailure(http.StatusBadRequest,
			"grok-web needs the grok.com Cookie header — paste the full Cookie value (sso=...) from a logged-in grok.com browser into the connection")
	}

	doer, err := grokTransportFactory(req.Client, grokWebOrigin)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusServiceUnavailable, err.Error())
	}

	requestID := grokUUID()
	headers := grokChatHeaders(cookieHeader, requestID, requestID)
	headers = append(headers, [2]string{"Cookie", cookieHeader})

	encoded, err := json.Marshal(grokChatPayload(route, message))
	if err != nil {
		return proxy.UpstreamFailure(http.StatusInternalServerError, "grok-web: marshal payload: "+err.Error())
	}

	log.Info("grok-web", "query", "model", modelName, "mode", route.modelMode, "chars", len(message))

	callCtx, cancel := context.WithTimeout(ctx, grokRequestTimeout("chat"))
	defer cancel()
	response, err := doer.do(callCtx, http.MethodPost, grokWebChatURL, headers, encoded)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusBadGateway, "grok-web: connection failed: "+err.Error())
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return grokStatusFailure(response.StatusCode, string(snippet))
	}

	responseID := "chatcmpl-grok-" + grokUUID()[:12]
	if req.IsStream {
		return grokStreamToClient(w, req, response.Body, modelName, route.isThinking, responseID, registry)
	}
	return grokCollectToClient(w, req, response.Body, modelName, route.isThinking, responseID, registry)
}

// grokStatusFailure maps a refused turn onto the failure the router acts on,
// with the message the operator can do something about.
func grokStatusFailure(status int, body string) error {
	switch {
	case grokIsCloudflareChallenge(body):
		return proxy.UpstreamFailure(status,
			"grok-web returned a Cloudflare challenge — the cf_clearance in the pasted Cookie header no longer matches this machine. Re-copy the full Cookie header from a logged-in grok.com browser on this machine.")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return proxy.UpstreamFailure(status, "grok-web auth failed — the SSO cookie may be expired. Re-paste your sso cookie value from grok.com.")
	case status == http.StatusTooManyRequests:
		return proxy.UpstreamFailure(status, "grok-web rate limited. Wait a moment and retry, or rotate cookies.")
	}
	first := strings.TrimSpace(body)
	if len(first) > 200 {
		first = first[:200]
	}
	return proxy.UpstreamFailure(status, fmt.Sprintf("grok-web returned HTTP %d %s", status, first))
}

// grokStreamToClient relays the NDJSON reply as OpenAI chunks.
//
// With client tools declared, content is held back while a <tool_call> block
// may be opening across chunk boundaries, and the buffered tail is resolved
// into tool_calls at the end — markup first, native cards as the fallback.
func grokStreamToClient(w http.ResponseWriter, req *Request, upstream io.Reader, model string, isThinking bool, responseID string, registry grokToolRegistry) error {
	hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
	defer func() { _ = hw.Close() }()
	flusher := proxy.WriteSSEHeaders(hw)

	created := time.Now().Unix()
	startTime := req.StartTime
	if startTime.IsZero() {
		startTime = time.Now()
	}

	var emitErr error
	emit := func(delta map[string]any, finish any) error {
		if emitErr != nil {
			return emitErr
		}
		markTTFT(req.TTFT, startTime)
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		encoded, err := json.Marshal(chunk)
		if err != nil {
			emitErr = err
			return err
		}
		if _, err := hw.Write(fmt.Appendf(nil, "data: %s\n\n", encoded)); err != nil {
			emitErr = err
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	_ = emit(map[string]any{"role": "assistant"}, nil)

	pending := ""
	holding := false
	var nativeCalls []grokOpenAIToolCall

	scanErr := grokScanNDJSON(upstream, func(chunk grokChunk) {
		if emitErr != nil {
			return
		}
		switch {
		case chunk.err != "":
			_ = emit(map[string]any{"content": "[Error: " + chunk.err + "]"}, nil)
		case chunk.toolCard != nil && registry.enabled:
			if call := grokMapNativeToolCard(chunk.toolCard, chunk.toolCardID, registry); call != nil {
				nativeCalls = append(nativeCalls, *call)
			}
		default:
			if chunk.fullMsg != "" && registry.enabled {
				// A snapshot replaces the buffered tail.
				pending = chunk.fullMsg
				return
			}
			if chunk.fullMsg != "" {
				_ = emit(map[string]any{"content": chunk.fullMsg}, nil)
				return
			}
			if chunk.delta == "" {
				return
			}
			if !registry.enabled {
				_ = emit(map[string]any{"content": chunk.delta}, nil)
				return
			}
			pending += chunk.delta
			if grokHasOpenToolCallMarkup(pending) {
				holding = true
				return
			}
			if holding {
				return
			}
			// Flush the safe prefix, keep a small tail in case a <tool_call>
			// opens across chunks.
			keep := min(12, len(pending))
			flush := pending[:len(pending)-keep]
			if flush != "" {
				_ = emit(map[string]any{"content": flush}, nil)
			}
			pending = pending[len(pending)-keep:]
		}
	})
	if scanErr != nil {
		_, _ = hw.Write(proxy.BuildStreamErrorBytes(http.StatusBadGateway, "grok-web: "+scanErr.Error(), proxy.SSEFormatOpenAI))
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		return scanErr
	}
	if emitErr != nil {
		return emitErr
	}

	calls := grokParseClientToolCallMarkup(pending, registry)
	if calls == nil {
		calls = nativeCalls
	}
	if len(calls) > 0 {
		for i, call := range calls {
			_ = emit(map[string]any{"tool_calls": []map[string]any{{
				"index":    i,
				"id":       call.ID,
				"type":     call.Type,
				"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
			}}}, nil)
		}
		_ = emit(map[string]any{}, "tool_calls")
	} else {
		if pending != "" {
			_ = emit(map[string]any{"content": pending}, nil)
		}
		_ = emit(map[string]any{}, "stop")
	}
	_, err := hw.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
	return err
}

// grokCollectToClient drains the NDJSON reply into one chat.completion.
func grokCollectToClient(w http.ResponseWriter, req *Request, upstream io.Reader, model string, isThinking bool, responseID string, registry grokToolRegistry) error {
	fullContent := ""
	var nativeCalls []grokOpenAIToolCall

	err := grokScanNDJSON(upstream, func(chunk grokChunk) {
		switch {
		case chunk.err != "":
			// surfaced as the in-band error emit on the stream path; the
			// collect path has no chunk-level error handling upstream either
		case chunk.toolCard != nil && registry.enabled:
			if call := grokMapNativeToolCard(chunk.toolCard, chunk.toolCardID, registry); call != nil {
				nativeCalls = append(nativeCalls, *call)
			}
		default:
			if chunk.fullMsg != "" {
				fullContent = chunk.fullMsg
			}
			if chunk.delta != "" {
				fullContent += chunk.delta
			}
		}
	})
	if err != nil {
		return proxy.UpstreamFailure(http.StatusBadGateway, "grok-web: "+err.Error())
	}

	message := map[string]any{"role": "assistant", "content": fullContent}

	calls := grokParseClientToolCallMarkup(fullContent, registry)
	if calls == nil {
		calls = nativeCalls
	}
	finishReason := "stop"
	if len(calls) > 0 {
		message["content"] = grokStripToolCallMarkup(fullContent)
		encodedCalls := make([]map[string]any, 0, len(calls))
		for _, call := range calls {
			encodedCalls = append(encodedCalls, map[string]any{
				"id":       call.ID,
				"type":     call.Type,
				"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
			})
		}
		message["tool_calls"] = encodedCalls
		finishReason = "tool_calls"
	}

	promptTokens := translator.PromptEstimateFromContext(req.Ctx)
	if promptTokens <= 0 {
		// The chat lane seeds no context estimate: the request body is the
		// prompt the client paid for, so estimate from it instead of from
		// the answer (issue #2819).
		promptTokens = (len(req.Body) + 3) / 4
	}
	completionTokens := (len(fullContent) + 3) / 4
	body := map[string]any{
		"id":      responseID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finishReason}},
		"usage": map[string]any{
			"prompt_tokens":     promptTokens,
			"completion_tokens": completionTokens,
			"total_tokens":      promptTokens + completionTokens,
		},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusInternalServerError, "grok-web: marshal response: "+err.Error())
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(encoded), req.TranslateResp, req.ResponseBuf)
}
