package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// handleClaudeMessagesStream pipes a Claude Messages SSE stream from upstream,
// translating chunks to OpenAI SSE format when the downstream client is an OpenAI client.
func handleClaudeMessagesStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	// Tee the upstream stream so signed thinking can be remembered/stored once
	// the stream ends, without touching the client-facing branch (upstream
	// captureSignedThinking, decolua/9router f62c8c04).
	var captureBuf bytes.Buffer
	upstream = io.TeeReader(upstream, &captureBuf)
	defer func() {
		captureClaudeThinking(captureBuf.Bytes(), true, req, !req.ClaudeClient)
	}()
	// Built before either branch returns: a /v1/messages client on a Claude
	// upstream still needs fitted tool names restored, and the TranslateResp
	// passthrough below used to skip the decloaker entirely, forwarding the
	// fitted name so the client could not dispatch the call.
	decloaker := NewClaudeStreamDecloaker(req.ToolNameMap)

	// ClaudeClient, not TranslateResp: TranslateResp is false for a Chat
	// Completions caller on a Claude-native provider (chat.go sets it false
	// for claudeNative), so the old guard never translated for them — the
	// OpenAI client got raw Claude events with no finish_reason and retried.
	if req.ClaudeClient {
		startTime := req.StartTime
		if startTime.IsZero() {
			startTime = time.Now()
		}
		hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
		defer hw.Close()
		flusher := proxy.WriteSSEHeaders(hw)
		var streamUsage *translator.OpenAIUsage
		writeFrame := func(evType string, payload []byte) {
			markTTFT(req.TTFT, startTime)
			var frame []byte
			if evType != "" {
				frame = append([]byte("event: "+evType+"\ndata: "), payload...)
			} else {
				frame = append([]byte("data: "), payload...)
			}
			frame = append(frame, '\n', '\n')
			if req.ResponseBuf != nil {
				_, _ = req.ResponseBuf.Write(frame)
			}
			_, _ = hw.Write(frame)
			if flusher != nil {
				flusher.Flush()
			}
			if acc := translator.AccumulateClaudeStreamUsage(streamUsage, payload); acc != nil {
				streamUsage = acc
				translator.SetUsage(req.Ctx, streamUsage)
			}
		}
		// sawTerminal: the client is owed message_stop. An upstream that ends
		// without one (truncated or aborted) still answered 200, so the failure
		// has to be reported in-band or the client reports a malformed stream.
		sawTerminal := false
		forward := func(evType string, payload []byte) {
			// [DONE] is an OpenAI sentinel some Messages-compatible upstreams
			// append; it is not an Anthropic event and a strict client cannot
			// parse it.
			if bytes.Equal(bytes.TrimSpace(payload), []byte("[DONE]")) {
				return
			}
			if bytes.Contains(payload, []byte(`"message_stop"`)) {
				sawTerminal = true
			}
			writeFrame(evType, payload)
		}
		err := proxy.ScanStreamEvents(upstream, func(upstreamEv proxy.SSEEvent) bool {
			if len(upstreamEv.Data) == 0 {
				return true
			}
			if decloaker != nil {
				for _, ev := range decloaker.Events(upstreamEv.Data) {
					evType := ev.Type
					if evType == "" {
						evType = upstreamEv.Event
					}
					forward(evType, ev.Payload)
				}
				return true
			}
			forward(upstreamEv.Event, upstreamEv.Data)
			return true
		})
		// Once message_stop reached the client the answer is complete; a
		// client hanging up before upstream EOF is not a failed turn.
		if sawTerminal {
			return nil
		}
		code, message := proxy.ClassifyStreamAbort(err)
		_, _ = hw.Write(proxy.BuildStreamErrorBytes(code, message, proxy.SSEFormatClaude))
		if flusher != nil {
			flusher.Flush()
		}
		return err
	}

	// Client requested OpenAI format (/v1/chat/completions) but upstream is Claude Messages SSE.
	// Translate each Claude SSE event into standard OpenAI chunk SSE (choices[0].delta).
	hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
	defer hw.Close()
	flusher := proxy.WriteSSEHeaders(hw)

	// A /v1/responses client is one hop further out: the Claude events become
	// OpenAI chunks here and those chunks become Responses events, so the
	// bridge consumes this branch's output instead of the raw writer.
	var bridge *ResponsesBridge
	if translator.NeedsResponsesBridge(req.Ctx) {
		startTime := req.StartTime
		if startTime.IsZero() {
			startTime = time.Now()
		}
		bridge = NewResponsesBridge(
			translator.RequestedModelFromContext(req.Ctx),
			translator.CustomToolNamesFrom(req.Ctx),
			responsesWriter(sseStreamOpts{TTFT: req.TTFT, Buf: req.ResponseBuf}, hw, flusher, startTime),
		)
	}

	// A Messages stream that omits `model` still has to echo one back, and
	// the model the client asked for is the value that is actually true. The
	// translator's own fallback is a placeholder, not a substitute for this.
	state := &translator.ClaudeToOpenAIStreamState{
		Model: translator.RequestedModelFromContext(req.Ctx),
	}
	doneSeen := false
	sawTerminal := false // saw message_delta (with stop_reason) or message_stop
	sawInbandError := false
	var inbandCode int
	var inbandMsg string
	var writeErr error
	emit := func(payload []byte) {
		if doneSeen || writeErr != nil {
			return
		}
		if bytes.Contains(payload, []byte(`"message_delta"`)) || bytes.Contains(payload, []byte(`"message_stop"`)) {
			sawTerminal = true
		}
		// A provider-injected error event is a failure, not content: the
		// translator has no frame for it and used to drop the turn's only
		// explanation, leaving the client a truncated stream with a
		// fabricated network_error. Swallow it here and report it below,
		// exactly like the passthrough path's inband handling (#1505).
		if !sawTerminal {
			if code, msg, ok := proxy.DetectInbandSSEError(payload); ok {
				if !sawInbandError {
					sawInbandError = true
					inbandCode, inbandMsg = code, msg
				}
				return
			}
		}
		trimmed := bytes.TrimSpace(payload)
		if string(trimmed) == "[DONE]" {
			doneSeen = true
			_, _ = hw.Write([]byte("data: [DONE]\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			return
		}

		out, terr := translator.TranslateClaudeChunkToOpenAI(payload, state)
		if terr != nil {
			log.Error("executor", "translate claude chunk to openai", "error", terr)
			return
		}

		if bridge != nil {
			bridge.FeedFrames(out)
			if bridge.err != nil {
				writeErr = bridge.err
			}
			return
		}
		if len(out) == 0 {
			return
		}

		markTTFT(req.TTFT, req.StartTime)
		if req.ResponseBuf != nil {
			_, _ = req.ResponseBuf.Write(out)
		}
		if _, werr := hw.Write(out); werr != nil {
			// Client went away mid-stream: stop feeding it and report the
			// abort instead of recording a 200.
			writeErr = werr
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		if bytes.Contains(out, []byte("[DONE]")) {
			doneSeen = true
		}
	}
	err := proxy.ScanStream(upstream, func(payload []byte) {
		if doneSeen || writeErr != nil {
			return
		}
		if decloaker != nil {
			for _, ev := range decloaker.Events(payload) {
				emit(ev.Payload)
			}
			return
		}
		emit(payload)
	})
	if state.Usage != nil {
		translator.SetUsage(req.Ctx, state.Usage)
	}
	if writeErr != nil {
		return fmt.Errorf("write to client: %w", writeErr)
	}

	// The upstream is fully drained here, so the completion watchdog has nothing
	// left to give up on. Cancelling it before Close keeps the timer from
	// firing into a writer this function is about to tear down.
	if bridge != nil {
		bridge.StopCompletionWatchdog()
	}

	// A Responses client waits for response.completed, not [DONE], so the bridge
	// closes before the fallback below can call the stream unfinished.
	if bridge != nil {
		bridge.Close()
		doneSeen = true
	}

	// The turn was killed by a provider error event swallowed above. HTTP 200
	// is already on the wire, so the failure is reported in-band — an error
	// frame carrying the provider's own reason, never a fabricated
	// network_error finish_reason — and as the upstream error the fallback
	// layer classifies (#1505). A Responses client speaks its own event
	// vocabulary, so it keeps the close the bridge already wrote; the failure
	// return is what tells the router the turn did not serve. A stream that
	// recovered past the error and still delivered a terminal frame is not a
	// failure: the answer stands (sseCopier.inbandFailure's !hasTerminal
	// rule), and failing it would both retry a served answer and append an
	// error frame after the [DONE] a strict client already stopped at.
	if sawInbandError && !sawTerminal {
		if bridge == nil {
			if _, werr := hw.Write(proxy.BuildStreamErrorBytes(inbandCode, inbandMsg, proxy.SSEFormatOpenAI)); werr == nil && flusher != nil {
				flusher.Flush()
			}
		}
		return proxy.UpstreamFailure(inbandCode, inbandMsg)
	}

	if !doneSeen {
		// Truncated or mid-stream aborted upstream: mirror SSECopy's terminal
		// synthesis (PR #4079) so clients like Oh My Pi get an explicit
		// finish_reason instead of "stream closed before finish_reason".
		if err != nil || !sawTerminal {
			term := []byte(`data: {"id":` + mustJSONString(state.MessageID) + `,"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"network_error"}]}` + "\n\n")
			if _, werr := hw.Write(term); werr == nil && flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
	return err
}

// handleClaudeMessagesNonStream handles non-streaming Claude Messages responses,
// translating Claude JSON to OpenAI JSON when the downstream client is an OpenAI client.
func handleClaudeMessagesNonStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return fmt.Errorf("read claude response body: %w", err)
	}
	captureClaudeThinking(body, false, req, !req.ClaudeClient)

	// A 200 body can still be a refusal: MiniMax's mavis gateway answers a
	// rejected tool call with a Claude-shaped error envelope under HTTP 200.
	// Translating that first would turn the provider's reason into an empty
	// completion, so the envelope is read before any conversion and reported
	// as the upstream failure it is (#1505).
	if err := proxy.InbandErrorFailure(body); err != nil {
		return err
	}

	// Decloak before either return. The passthrough is not exempt: a
	// /v1/messages client still needs the caller's original tool name back, and
	// restoring after the translate branch would miss every Claude-native body.
	if req.ToolNameMap != nil {
		// Claude OAuth tool cloaking: restore original tool names before
		// translating / forwarding the response to the client.
		body = DecloakClaudeResponseBody(body, req.ToolNameMap)
	}

	// ClaudeClient is the client-format key, not TranslateResp: TranslateResp
	// is false for a Chat Completions caller on a Claude-native provider
	// (chat.go sets it false for claudeNative), so the old guard swallowed
	// the translation and handed the OpenAI client a raw Claude body with
	// no choices/finish_reason.
	if req.ClaudeClient {
		// Client requested Claude format, upstream is Claude format: pass through
		return jsonResponse(req.Ctx, w, bytes.NewReader(body), false, req.ResponseBuf)
	}

	// Client requested OpenAI format, upstream is Claude format: translate!
	converted, err := translator.TranslateClaudeResponseToOpenAI(body)
	if err != nil {
		return fmt.Errorf("translate claude response to openai: %w", err)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(converted), false, req.ResponseBuf)
}

// captureClaudeThinking remembers every thinking signature Anthropic issued
// through this gateway and, for clients that cannot replay signed blocks
// (OpenAI / Responses / Gemini), stores them bound to provider + model +
// connection. Best-effort: the client response is never affected (upstream
// captureSignedThinking, decolua/9router f62c8c04).
func captureClaudeThinking(raw []byte, isStream bool, req *Request, storeBlocks bool) {
	if len(raw) == 0 || req == nil {
		return
	}
	model := req.ModelName
	var content []any
	if isStream {
		model, content = translator.AssembleClaudeStreamContent(raw)
	} else {
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return
		}
		if m, _ := body["model"].(string); m != "" {
			model = m
		}
		content, _ = body["content"].([]any)
	}
	if len(content) == 0 {
		return
	}
	translator.RememberClaudeSignatures(content, req.Provider, model)
	if storeBlocks {
		translator.StoreClaudeThinking(content, req.Provider, model, req.ConnectionID)
	}
}
