package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/jsonfence"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/translator"
)

func execSSEStream(w http.ResponseWriter, upstream io.Reader, req *Request, patchers ...func([]byte) []byte) error {
	startTime := req.StartTime
	if startTime.IsZero() {
		startTime = time.Now()
	}
	return sseStream(sseStreamOpts{
		W: w, Upstream: upstream, Translate: req.TranslateResp, StartTime: startTime,
		TTFT: req.TTFT, Buf: req.ResponseBuf, Ctx: req.Ctx, ToolNameMap: req.ToolNameMap,
		LiftReasoningAliases: req.LiftReasoningAliases,
		MistralVibe:          isMistralVibeRequest(req),
		ExtraPatchers:        patchers,
	})
}

// isEventStreamResponse reports whether an upstream response is an event
// stream. A missing Content-Type is not one: the body decides.
func isEventStreamResponse(h http.Header) bool {
	return strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream")
}

type sseStreamOpts struct {
	W           http.ResponseWriter
	Upstream    io.Reader
	Translate   bool
	StartTime   time.Time
	TTFT        *int64
	Buf         io.Writer
	Ctx         context.Context
	ToolNameMap map[string]string
	// LiftReasoningAliases patches passthrough deltas to expose alias-shaped
	// thinking as reasoning_content (opencode quirk).
	LiftReasoningAliases bool
	// MistralVibe enables GLM content-part normalization and tool-call finish
	// repair on the /v1/chat/completions wire.
	MistralVibe bool
	// ExtraPatchers are provider-scoped payload rewriters appended to the
	// passthrough relay's patchers (e.g. CodeBuddy's empty finish_reason).
	ExtraPatchers []func([]byte) []byte
}

func sseStream(o sseStreamOpts) error {
	w, upstream := o.W, o.Upstream
	translate, startTime := o.Translate, o.StartTime
	ttft, buf := o.TTFT, o.Buf
	ctx, toolNameMap := o.Ctx, o.ToolNameMap
	liftAliases := o.LiftReasoningAliases

	// A /v1/responses client on a Chat Completions upstream needs the answer
	// replayed as Responses events. The branch sits ahead of the header write
	// because the bridge owns its own writer, and ahead of the Claude branch
	// because translateResponse describes a Claude client, which a Responses
	// client never sets.
	if translator.NeedsResponsesBridge(ctx) {
		if o.MistralVibe {
			o.Upstream = &ssePayloadPatchReader{
				src:   o.Upstream,
				patch: (&mistralVibeStreamPatcher{}).Process,
			}
		}
		return streamChatToResponses(o)
	}

	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	if translator.IsResponsesClient(ctx) {
		// A Responses client on a Responses upstream: the body is relayed
		// untouched, but its keep-alive still has to be a Responses event.
		hw = proxy.NewHeartbeatWriterResponsesFor(hw)
	}
	defer func() { _ = hw.Close() }()
	flusher := proxy.WriteSSEHeaders(hw)

	if !translate {
		if toolNameMap != nil {
			decloaker := NewClaudeStreamDecloaker(toolNameMap)
			var writeErr error
			doneSent := false
			sawTerminal := false
			claudeStopped := false
			var streamUsage *translator.OpenAIUsage
			err := proxy.ScanStream(upstream, func(chunk []byte) {
				if writeErr != nil || doneSent || claudeStopped {
					return
				}
				events := decloaker.Events(chunk)
				for _, ev := range events {
					if len(ev.Payload) == 0 {
						continue
					}
					if liftAliases {
						ev.Payload = liftReasoningAliasesPayload(ev.Payload)
					}
					if bytes.Equal(bytes.TrimSpace(ev.Payload), []byte("[DONE]")) {
						line := fmt.Appendf(nil, "data: [DONE]\n\n")
						if _, werr := hw.Write(line); werr != nil {
							writeErr = werr
						}
						if flusher != nil {
							flusher.Flush()
						}
						doneSent = true
						return
					}
					streamUsage = captureUsageFromSSEPayload(ctx, streamUsage, ev.Payload)
					markTTFT(ttft, startTime)
					if buf != nil {
						_, _ = buf.Write(ev.Payload)
					}
					var line []byte
					if ev.Type != "" {
						line = fmt.Appendf(nil, "event: %s\ndata: %s\n\n", ev.Type, string(ev.Payload))
					} else {
						line = fmt.Appendf(nil, "data: %s\n\n", string(ev.Payload))
					}
					if _, werr := hw.Write(line); werr != nil {
						// Client went away mid-stream: stop feeding it and report
						// the abort instead of recording a 200.
						writeErr = werr
						return
					}
					if flusher != nil {
						flusher.Flush()
					}
					switch ev.Type {
					case "message_stop":
						claudeStopped = true
						return
					case "response.completed", "response.incomplete", "response.done":
						sawTerminal = true
					}
				}
			})
			if claudeStopped {
				return nil
			}
			if writeErr != nil {
				return fmt.Errorf("write to client: %w", writeErr)
			}
			// Truncated or mid-stream aborted upstream. HTTP 200 is already
			// on the wire, so report the failure in-band: openai-python
			// raises on a `data:` payload carrying `error` rather than
			// keeping the truncated text (upstream 93001213).
			if err != nil || !sawTerminal {
				code, message := proxy.ClassifyStreamAbort(err)
				errFormat := proxy.SSEFormatClaude
				if translator.IsResponsesClient(ctx) {
					errFormat = proxy.SSEFormatOpenAI
				}
				_, _ = hw.Write(proxy.BuildStreamErrorBytes(code, message, errFormat))
				if flusher != nil {
					flusher.Flush()
				}
			}
			return err
		}
		var patchers []func([]byte) []byte
		// DeepSeek/MiniMax flat cache-hit aliases reach OpenAI-SDK clients as
		// the nested prompt_tokens_details.cached_tokens shape (prior art:
		// OmniRoute cacheHitTokens.ts). Chat clients only: a native Responses
		// relay (passthroughResponses, Translate=false) must not be
		// re-encoded. Outbound-only: accounting parses the original read in
		// onChunk below. Qoder frames are rebuilt upstream in
		// qoderCanonicalUsage and never reach this relay.
		if translator.ClientFormatFrom(ctx) == translator.ClientFormatChat {
			patchers = append(patchers, normalizeFlatCacheHitPayload)
		}
		if liftAliases {
			patchers = append(patchers, liftReasoningAliasesPayload)
		}
		// One stateful decoder per stream: visible Composer text can span chunks and
		// the  closing tag can be split across chunk boundaries.
		composerDecoder := &composerThinkingDecoder{}
		patchers = append(patchers, composerDecoder.Process)
		if o.MistralVibe {
			patchers = append(patchers, (&mistralVibeStreamPatcher{}).Process)
		}
		patchers = append(patchers, o.ExtraPatchers...)
		var usageAcc sseUsageAccumulator
		err := proxy.SSECopy(hw, upstream, flusher, func(chunk []byte) {
			markTTFT(ttft, startTime)
			if buf != nil {
				_, _ = buf.Write(chunk)
			}
			usageAcc.Feed(ctx, chunk)
		}, patchers...)
		usageAcc.Flush(ctx)
		return err
	}

	sessionKey := translator.NewSessionKey("stream")
	defer translator.ClearStreamState(sessionKey)
	// Body-size input estimate seeded before the first chunk: the terminal
	// usage block falls back to it when the upstream never reports usage, so
	// the client's context meter still moves and auto-compact can fire.
	if est := translator.PromptEstimateFromContext(ctx); est > 0 {
		translator.SeedStreamPromptEstimate(sessionKey, est)
	}
	finished := false
	sawTerminal := false
	var writeErr error
	err := proxy.ScanStream(upstream, func(chunk []byte) {
		if writeErr != nil {
			return
		}
		translated, err := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, chunk)
		if err != nil {
			log.Error("executor", "translate error", "error", err)
			return
		}
		if translated == nil {
			return
		}
		if bytes.Contains(translated, []byte("[DONE]")) {
			finished = true
		}
		markTTFT(ttft, startTime)
		if buf != nil {
			_, _ = buf.Write(translated)
		}
		if _, werr := hw.Write(translated); werr != nil {
			if !sawTerminal {
				writeErr = werr
			}
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		if bytes.Contains(translated, []byte("event: message_stop\n")) {
			sawTerminal = true
		}
	})
	if writeErr != nil {
		return fmt.Errorf("write to client: %w", writeErr)
	}
	// Once message_stop reached the client the answer is complete; a client
	// hanging up before upstream EOF is not a failed turn.
	if sawTerminal {
		if usage := translator.GetStreamUsage(sessionKey); usage != nil {
			translator.SetUsage(ctx, usage)
		}
		return nil
	}
	// A stream that ends without [DONE] still owes the client its terminal:
	// the finish chunk may have deferred it waiting for a usage chunk that
	// never came, or the upstream died mid-turn. Both close here, before the
	// shutdown [DONE] so the client sees delta+stop then [DONE].
	if endChunk := translator.EnsureStreamClosed(sessionKey); len(endChunk) > 0 {
		_, _ = hw.Write(endChunk)
		if flusher != nil {
			flusher.Flush()
		}
	}
	// Same shutdown terminator as the chat path: end with [DONE] on abort.
	if shutdown.Fired() && !finished {
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
	// Pull actual accumulated usage (incl. cached tokens) out of the session so
	// the log sees real numbers instead of the fallback estimate.
	if usage := translator.GetStreamUsage(sessionKey); usage != nil {
		translator.SetUsage(ctx, usage)
	}
	return err
}

const maxUsageFrame = 1 << 20
const maxUsageTail = 4096

type sseUsageAccumulator struct {
	acc     *translator.OpenAIUsage
	pending []byte
	tail    []byte
	skip    bool
}

func (a *sseUsageAccumulator) appendTail(b []byte) {
	if len(b) == 0 {
		return
	}
	if len(b) >= maxUsageTail {
		a.tail = append(a.tail[:0], b[len(b)-maxUsageTail:]...)
		return
	}
	a.tail = append(a.tail, b...)
	if len(a.tail) > maxUsageTail {
		copy(a.tail, a.tail[len(a.tail)-maxUsageTail:])
		a.tail = a.tail[:maxUsageTail]
	}
}

func (a *sseUsageAccumulator) processOversizedTail(ctx context.Context) {
	if len(a.tail) == 0 {
		return
	}
	marker := []byte(`"usage":`)
	idx := bytes.LastIndex(a.tail, marker)
	if idx < 0 {
		return
	}
	rest := bytes.TrimSpace(a.tail[idx+len(marker):])
	if len(rest) == 0 || rest[0] != '{' {
		return
	}
	depth := 0
	end := -1
	inStr := false
	escaped := false
	for i, c := range rest {
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
		} else if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				end = i + 1
				break
			}
		}
	}
	if end < 0 {
		return
	}
	wrapped := make([]byte, 0, len(rest[:end])+10)
	wrapped = append(wrapped, `{"usage":`...)
	wrapped = append(wrapped, rest[:end]...)
	wrapped = append(wrapped, '}')
	a.acc = captureUsageFromSSEPayload(ctx, a.acc, wrapped)
}

func (a *sseUsageAccumulator) Feed(ctx context.Context, chunk []byte) {
	data := chunk
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			if a.skip {
				a.appendTail(data)
			} else if len(a.pending)+len(data) > maxUsageFrame {
				a.appendTail(a.pending)
				a.appendTail(data)
				a.pending = a.pending[:0]
				a.skip = true
			} else {
				a.pending = append(a.pending, data...)
			}
			return
		}
		seg := data[:nl]
		data = data[nl+1:]
		if a.skip {
			a.appendTail(seg)
			a.processOversizedTail(ctx)
			a.tail = a.tail[:0]
			a.skip = false
			continue
		}
		var line []byte
		if len(a.pending) > 0 {
			if len(a.pending)+len(seg) <= maxUsageFrame {
				a.pending = append(a.pending, seg...)
				line = a.pending
			} else {
				a.appendTail(a.pending)
				a.appendTail(seg)
				a.processOversizedTail(ctx)
				a.tail = a.tail[:0]
			}
		} else {
			line = seg
		}
		if len(line) > 0 {
			a.processLine(ctx, line)
		}
		a.pending = a.pending[:0]
	}
}

func (a *sseUsageAccumulator) Flush(ctx context.Context) {
	if a.skip {
		a.processOversizedTail(ctx)
	} else if len(a.pending) > 0 {
		a.processLine(ctx, a.pending)
	}
	a.pending = a.pending[:0]
	a.tail = a.tail[:0]
	a.skip = false
}

func (a *sseUsageAccumulator) processLine(ctx context.Context, line []byte) {
	line = bytes.TrimSpace(line)
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	payload := bytes.TrimSpace(line[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	a.acc = captureUsageFromSSEPayload(ctx, a.acc, payload)
}

func captureUsageFromSSEPayload(ctx context.Context, acc *translator.OpenAIUsage, payload []byte) *translator.OpenAIUsage {
	// Every parser below requires the JSON `"usage"` key, so a payload without
	// it cannot yield usage and skips JSON decoding entirely.
	if !bytes.Contains(payload, []byte(`"usage"`)) {
		return acc
	}
	if next := translator.AccumulateClaudeStreamUsage(acc, payload); next != nil && next != acc {
		translator.SetUsage(ctx, next)
		return next
	}
	var usage *translator.OpenAIUsage
	if bytes.Contains(payload, []byte(`"input_tokens"`)) {
		usage = translator.ParseResponsesUsage(payload)
	}
	if usage == nil {
		usage = translator.ParseResponseUsage(payload)
	}
	if usage == nil {
		usage = translator.ParseResponsesUsage(payload)
	}
	if usage != nil {
		translator.SetUsage(ctx, usage)
		return usage
	}
	return acc
}

func captureUsageFromSSEChunk(ctx context.Context, acc *translator.OpenAIUsage, chunk []byte) *translator.OpenAIUsage {
	u := sseUsageAccumulator{acc: acc}
	u.Feed(ctx, chunk)
	u.Flush(ctx)
	return u.acc
}

const stalledWhileBuffering = proxy.StalledWhileBuffering

// jsonResponse writes the upstream JSON response with optional translation.
func jsonResponse(ctx context.Context, w http.ResponseWriter, upstream io.Reader, translate bool, buf io.Writer) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		// The watchdog aborted a stalled upstream mid-body (#2322): what is
		// in hand is a fragment, so report 502 and let combo fallback rotate
		// instead of surfacing an opaque transport error.
		if errors.Is(err, proxy.ErrStreamStall) {
			return proxy.UpstreamFailure(http.StatusBadGateway, stalledWhileBuffering)
		}
		return fmt.Errorf("read upstream response: %w", err)
	}

	body = translator.UnwrapClineEnvelope(body)

	// An SSE-only upstream ignores `stream:false` and answers with an event
	// stream anyway. Writing that under an `application/json` header hands the
	// client text its JSON.parse cannot read, so fold the stream into one
	// chat.completion first. A body whose first line is not `data:`/`event:`
	// is not SSE and is left exactly as it was.
	if proxy.LooksLikeSSE(body) {
		folded, ok := sseToOpenAIJSON(body)
		if !ok {
			// SSE-shaped but carrying no completion chunk. Relabelling it as
			// JSON would repeat the bug, and a 502 lets combo fallback move
			// on to the next account.
			return proxy.UpstreamFailure(http.StatusBadGateway, proxy.NoCompletionInStream)
		}
		body = folded
	}

	if armed, canFallback := proxy.ZeroContentProbe(ctx); armed && proxy.IsFlakyResponse(body) {
		if canFallback {
			return proxy.FlakyResponseError(body)
		}
		// The last member of a combo serves its flaky response normally (FR3).
	} else if err := proxy.EmptyUpstreamError(body); err != nil && !proxy.EmptyCompletionAllowed(ctx) {
		return err
	}

	// Outbound guardrails. The body is whole in hand and nothing has been
	// written yet, so a block can still become a real status code rather than
	// a cut stream, and a mask can rewrite the answer before any of it is
	// relayed. The policy travels on the context, which every executor already
	// carries, so this covers every provider without threading an engine
	// through every call site that ends up here.
	filtered, gerr := guardrails.ApplyBuffered(ctx, body)
	if gerr != nil {
		return guardrailBlockFailure(gerr)
	}
	body = filtered
	// Operator post-call hooks (issue #2715): the same stage the request side
	// installed before dispatch, run here where the buffered answer is whole
	// and nothing has been written. A blocking hook failure withholds the
	// answer; the rejection is terminal in the fallback loops.
	if hookStage := guardrails.HookStageFromContext(ctx); hookStage != nil {
		var hooked []byte
		var herr error
		hooked, herr = hookStage.RunPost(ctx, body)
		if herr != nil {
			return herr
		}
		body = hooked
	}
	// A model asked for machine-readable JSON may still answer with a ```json
	// fence. Unwrap it here — after the guardrail has seen the model's own
	// words, before either write path hands bytes to the client — so the
	// unwrapped body is what the log buffer and both the OpenAI and Claude
	// write paths send. Only a body whose contents parse as JSON is unwrapped,
	// and only for a request that asked for JSON.
	body = jsonfence.ApplyContents(ctx, body)

	if buf != nil {
		_, _ = buf.Write(body)
	}

	// A /v1/responses client on a Chat Completions upstream needs the answer in
	// the Responses shape; translate marks a Claude client, which it is not.
	// The raw Chat body still went to the log buffer and to usage parsing,
	// exactly as it does for the Claude path.
	if translator.NeedsResponsesBridge(ctx) {
		return jsonResponseAsResponses(ctx, w, body)
	}

	if translate {
		translated, usage, err := translator.TranslateOpenAIToClaude(body, translator.PricingSeedFromContext(ctx))
		if err == nil && usage != nil {
			if ctx != nil {
				translator.SetUsage(ctx, usage)
			} else {
				translator.SetLastUsage(usage)
			}
		}
		if err != nil || translated == nil {
			log.Error("executor", "json translate error", "error", err)
			// A Claude client cannot read a Chat Completions body. Serving it
			// under a 200 hands the client JSON that is not a Message — the
			// "HTTP 200 … body is JSON but not a Message" report. Fail as an
			// upstream error so the router can fall back, same as the retired
			// chat path (handlers/chat/forward.go).
			return proxy.UpstreamFailure(http.StatusBadGateway,
				"upstream response could not be translated to Claude format")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(translated)
		return nil
	}

	if usage := translator.ParseResponseUsage(body); usage != nil {
		if ctx != nil {
			translator.SetUsage(ctx, usage)
		} else {
			translator.SetLastUsage(usage)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	return nil
}

func sseDataFrames(body []byte) [][]byte {
	var frames [][]byte
	for _, line := range strings.Split(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(trimmed[5:])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			continue
		}
		frames = append(frames, []byte(payload))
	}
	return frames
}
