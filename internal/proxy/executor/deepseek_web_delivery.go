package executor

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
)

func deepSeekStreamToClient(w http.ResponseWriter, req *Request, upstream io.Reader, model string, accumulator *deepSeekStreamAccumulator) error {
	hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
	defer func() { _ = hw.Close() }()
	flusher := proxy.WriteSSEHeaders(hw)

	responseID := deepSeekResponseID()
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

	// Reasoning and visible text are separate channels on the wire. The role
	// delta rides whichever channel opens first, and each channel is emitted as
	// a delta from what the client has already been sent.
	//
	// DeepSeek's web models reach for their native DSML tool syntax even when
	// the request declared no tools, and that markup is not an answer. The
	// scrubber drops it as it arrives, so the client sees the prose around it
	// and never the tags.
	var scrubber deepSeekDSMLScrubber
	thinkingSent, contentSent, roleAnnounced := 0, 0, false
	// The stream is not over when the upstream says FINISHED: search results
	// can still follow it. The scan is bounded past that point instead of
	// waiting for the body to close, matching upstream's done-terminator —
	// 750ms after FINISHED the reader is closed and the turn is answered,
	// so a client never hangs on a body the site left open.
	scanErr := proxy.ScanStreamWithDeadline(req.Ctx, upstream, deepSeekFinishedDrain, func() bool {
		return accumulator.sawFinished
	}, func(payload []byte) {
		if emitErr != nil {
			return
		}
		accumulator.consume(payload)
		if accumulator.enforcement != nil {
			// A refusal ends the turn: emitting the text that arrived beside it
			// would present a partial answer as the model's conclusion.
			return
		}

		if thinking, sent := deepSeekDeltaFrom(accumulator.thinkingText(), thinkingSent); thinking != "" {
			thinkingSent = sent
			delta := map[string]any{"reasoning_content": thinking}
			if !roleAnnounced {
				roleAnnounced = true
				delta["role"] = "assistant"
			}
			_ = emit(delta, nil)
		}
		// Only slice the monotonically append-only prose buffer here; trailing
		// search citations can grow, renumber, or shrink across frames and are
		// emitted once after scanning completes.
		rawContent := accumulator.content.String()
		if contentSent < len(rawContent) {
			contentTail := rawContent[contentSent:]
			clean, consumed := scrubber.scrub(contentTail)
			contentSent += consumed
			if clean != "" {
				delta := map[string]any{"content": clean}
				if !roleAnnounced {
					roleAnnounced = true
					delta["role"] = "assistant"
				}
				_ = emit(delta, nil)
			}
		}
	})
	if scanErr != nil {
		return deepSeekReportStreamAbort(hw, flusher, scanErr)
	}
	if emitErr != nil {
		return emitErr
	}

	if enforcement := accumulator.enforcement; enforcement != nil {
		_, _ = hw.Write(proxy.BuildStreamErrorBytes(enforcement.status(), enforcement.Message, proxy.SSEFormatOpenAI))
		if flusher != nil {
			flusher.Flush()
		}
		return enforcement.error()
	}
	if !accumulator.sawFinished {
		return deepSeekReportStreamAbort(hw, flusher,
			fmt.Errorf("deepseek-web stream ended before completion — the upstream session was cut off"))
	}

	if scrubber.depth == 0 && contentSent < accumulator.content.Len() {
		if tail := accumulator.content.String()[contentSent:]; tail != "" {
			delta := map[string]any{"content": tail}
			if !roleAnnounced {
				roleAnnounced = true
				delta["role"] = "assistant"
			}
			_ = emit(delta, nil)
		}
	}
	if cites := accumulator.citations(); cites != "" {
		delta := map[string]any{"content": cites}
		if !roleAnnounced {
			roleAnnounced = true
			delta["role"] = "assistant"
		}
		_ = emit(delta, nil)
	}
	if emitErr != nil {
		return emitErr
	}

	if err := emit(map[string]any{}, "stop"); err != nil {
		return err
	}
	_, err := hw.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
	return err
}

// deepSeekReportStreamAbort reports an aborted upstream stream in-band. HTTP 200
// is already on the wire by this point, so the failure has to travel as a chunk
// carrying an error rather than as a status the client never sees.
//
// A nil writer means nothing has been written yet, which is the case for the
// tool path: it buffers, so it is still able to answer with a status. Writing
// through a nil writer panicked and took the server down with it, turning an
// upstream cut-off into a request that never got a response at all.
func deepSeekReportStreamAbort(hw *proxy.HeartbeatWriter, flusher http.Flusher, cause error) error {
	if hw == nil {
		return cause
	}
	code, message := proxy.ClassifyStreamAbort(cause)
	_, _ = hw.Write(proxy.BuildStreamErrorBytes(code, message, proxy.SSEFormatOpenAI))
	_, _ = hw.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
	return cause
}

// deepSeekCollectToClient drives the same stream to completion and returns one
// chat.completion document.
func deepSeekCollectToClient(w http.ResponseWriter, req *Request, upstream io.Reader, model string, accumulator *deepSeekStreamAccumulator) error {
	if err := deepSeekDrain(upstream, accumulator); err != nil {
		return deepSeekFailure(http.StatusBadGateway, "deepseek-web: "+err.Error())
	}
	if enforcement := accumulator.enforcement; enforcement != nil {
		return enforcement.error()
	}
	if !accumulator.sawFinished {
		return deepSeekFailure(http.StatusBadGateway,
			"deepseek-web: stream ended before completion — the upstream session was cut off")
	}

	text := accumulator.contentText()
	if deepSeekHasDSML(text) {
		text = deepSeekStripDSML(text)
	}
	message := map[string]any{"role": "assistant", "content": text}
	if thinking := accumulator.thinkingText(); thinking != "" {
		message["reasoning_content"] = thinking
	}
	body := map[string]any{
		"id":      deepSeekResponseID(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
	}

	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("deepseek-web: marshal response: %w", err)
	}

	// The answer goes through the shared response path so a /v1/responses or
	// Claude client receives the shape it asked for, outbound guardrails still
	// apply, and the log buffer records the same text every other provider does.
	return jsonResponse(req.Ctx, w, bytes.NewReader(encoded), req.TranslateResp, req.ResponseBuf)
}

// deepSeekDrain folds the upstream body into the caller's accumulator.
//
// The accumulator belongs to the caller because what the stream said about the
// answer has to outlive the read: it decides whether the conversation can be
// continued and whether the account has to be cooled down.
func deepSeekDrain(upstream io.Reader, accumulator *deepSeekStreamAccumulator) error {
	return proxy.ScanStream(upstream, func(payload []byte) {
		accumulator.consume(payload)
	})
}

// deepSeekEnforcementFromResponse reads a refusal out of a completion answer
// that is a JSON document rather than an event stream.
//
// The mute enforcement arrives this way — a plain HTTP 200 carrying
// `{"data":{"biz_code":5,…}}` — and so does the site's general application
// error. Neither can be found by scanning an event stream that was never sent,
// and both have to become a status the router acts on. The body is put back for
// the caller, so a response that turns out to be ordinary content is still
// readable.
func deepSeekEnforcementFromResponse(response *http.Response) *deepSeekEnforcement {
	if response == nil {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, deepSeekMaxBodyBytes))
	if err != nil || len(body) == 0 {
		return nil
	}
	response.Body = io.NopCloser(bytes.NewReader(body))

	return deepSeekEnforcementFromBody(body)
}

// deepSeekResponseID mints a completion id in the shape OpenAI clients expect.
func deepSeekResponseID() string {
	return "chatcmpl-deepseek-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// deepSeekFailure builds the error the router sees for a failure that is not an
// upstream transport error.
func deepSeekFailure(status int, message string) error {
	return proxy.UpstreamFailure(status, message)
}

// deepSeekAuthFailure maps a failure onto the HTTP status it should surface as,
// and drops the cached access token when it is an auth failure so the next
// attempt re-exchanges the credential instead of replaying a refused one.
func deepSeekAuthFailure(err error, userToken string) error {
	var apiErr *deepSeekAPIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case deepSeekCodeAuthFailed, deepSeekCodeMissingToken:
			// The credential is refused or absent. Drop the cached access
			// token so the next attempt re-exchanges the credential instead
			// of replaying a refused one.
			deepSeekTokens.drop(userToken)
			return deepSeekFailure(http.StatusUnauthorized, apiErr.Error())
		case deepSeekCodeUserBanned:
			// The account itself is refused. Cooling it down would only send
			// the next turn to the same refusal, so this is reported as
			// forbidden instead.
			return deepSeekFailure(http.StatusForbidden, apiErr.Error())
		case deepSeekCodeIPRestricted:
			// The account is fine; this egress is not.
			return deepSeekFailure(http.StatusForbidden, apiErr.Error())
		case deepSeekCodeMuted:
			return deepSeekFailure(http.StatusTooManyRequests, apiErr.Error())
		default:
			return deepSeekFailure(http.StatusBadGateway, apiErr.Error())
		}
	}
	if isDeepSeekAuthError(err) {
		deepSeekTokens.drop(userToken)
		return deepSeekFailure(http.StatusUnauthorized, "deepseek-web: "+err.Error())
	}
	return deepSeekFailure(http.StatusBadGateway, "deepseek-web: "+err.Error())
}
