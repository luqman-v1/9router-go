package executor

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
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

func handleCodexStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	// Hold the Responses handshake before any header is written, so a startup
	// overload inside the HTTP 200 stream can fail over to another account
	// instead of committing a stream that dies on its first error frame.
	if req.IsStream {
		replay, refusal := peekCodexBootstrap(upstream, time.Now())
		if refusal != nil {
			return refusal
		}
		upstream = replay
	}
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
					markTTFT(req.TTFT, req.StartTime)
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
				markTTFT(req.TTFT, req.StartTime)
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
	scanErr := proxy.ScanStream(upstream, func(payload []byte) {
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
	// The watchdog aborted a stalled upstream mid-stream (#2322): the buffer
	// is a fragment, and folding it would serve a truncated answer with a
	// fabricated finish_reason. Report 502 so combo fallback rotates.
	if errors.Is(scanErr, proxy.ErrStreamStall) {
		return proxy.UpstreamFailure(http.StatusBadGateway, stalledWhileBuffering)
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
