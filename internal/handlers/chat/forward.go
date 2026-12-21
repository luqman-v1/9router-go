package chat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/constants"
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/translator"
)

// forwardUpstream sends one request to the upstream provider, on the Claude
// Code wire when this request rides it and on the shared transport otherwise.
// Both answer with the same response and error shapes, so every caller below
// reads them identically.
func forwardUpstream(ctx context.Context, httpClient *http.Client, cfg *providers.ProviderConfig, provider, apiKey string, body []byte, isStream bool) (*http.Response, error) {
	if claudeCodeWireEngaged(ctx, provider, cfg) {
		return executor.ClaudeCodeWireForward(ctx, httpClient, cfg, apiKey, body, isStream)
	}
	return internalproxy.ForwardOpenAI(ctx, httpClient, cfg, apiKey, body, isStream)
}

// wireModelFromBody reads the resolved model the wire body carries — the id
// the usageHistory row will name. An unparseable body prices nothing.
func wireModelFromBody(body []byte) string {
	var m struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	return m.Model
}

// forwardRequest sends the request to the upstream provider and streams/pipes the response.
// upstreamClaude marks an upstream that answers in Claude Messages format (an
// anthropic-compatible node, minimax-code); clientClaude marks a client whose
// own wire is Claude Messages. Three combinations matter:
//   - upstream Claude + client not Claude: the reply is translated to the
//     client's Chat Completions shape (the executor's UpstreamClaude, for the
//     providers without a custom executor).
//   - upstream Claude + client Claude: frames are already the client's format
//     and are relayed untouched.
//   - neither: the historical OpenAI lanes, translateResponse as passed.
func (h *ChatHandler) forwardRequest(
	ctx context.Context,
	w http.ResponseWriter,
	cfg *providers.ProviderConfig,
	apiKey string,
	body []byte,
	isStream bool,
	translateResponse bool,
	metrics *streamMetrics,
	// httpClient is the connection's client, proxy pool included. It is a
	// parameter because falling back to h.Client here would dial the provider
	// directly for every provider without a custom executor — the assigned
	// pool would look bound in the dashboard and never be used.
	httpClient *http.Client,
	provider string,
	upstreamClaude bool,
	clientClaude bool,
) error {
	// A nil client means the caller had no connection context; the shared one
	// is the only sensible default.
	if httpClient == nil {
		httpClient = h.Client
	}
	// OpenAI-compat Gemini endpoints validate tool schemas as strictly as the
	// native one — sanitize tools so no unsupported JSON-Schema keyword reaches
	// them ("Invalid tool parameters" fix).
	if cfg.IsGeminiOpenAICompat() {
		if sanitized, serr := translator.SanitizeOpenAITools(body); serr == nil && sanitized != nil {
			body = sanitized
		}
	}
	// The response write-back prices the turn with the same pair the ledger
	// will: the body's model is the resolved id the usageHistory row names.
	// The bytes.Contains gate keeps the decode off content chunks that cannot
	// carry a model field.
	if bytes.Contains(body, []byte(`"model"`)) {
		if wireModel := wireModelFromBody(body); wireModel != "" {
			ctx = translator.WithPricingSeed(ctx, provider, wireModel)
		}
	}
	// Strict pattern validation: strip regex lookarounds and malformed patterns
	// that OpenAI, DeepSeek, and strict JSON Schema validators reject with HTTP 400.
	var bodyMap map[string]any
	if err := json.Unmarshal(body, &bodyMap); err == nil {
		if tools, ok := bodyMap["tools"].([]any); ok && len(tools) > 0 {
			if normalized, removed := translator.NormalizeToolSchemasForProvider(provider, tools); removed > 0 {
				bodyMap["tools"] = normalized
				log.Debug("tool_schema", "stripped invalid patterns", "provider", provider, "removed", removed)
				if newBody, err := json.Marshal(bodyMap); err == nil {
					body = newBody
				}
			}
		}
	}
	// Nous Portal thinking dialect and attribution tags (upstream NOUS_ATTRIBUTION / PR #4770 / thinkingUnified)
	body = providers.ApplyNousThinking(body, provider)
	if apiKey != "" && providers.ShouldApplyNousAttribution(cfg.BaseURL) {
		body = providers.ApplyNousAttribution(body)
	}
	if provider == "deepseek" {
		body = executor.DowngradeJsonSchemaToJSONObject(body)
	}
	// Provider-level admission control. The breaker answers "is this provider
	// healthy at all?" and the semaphore "may THIS account take another
	// concurrent request?" — one dead provider must stop every account's
	// traffic to it, and one busy account must not throttle the others. Both
	// are consulted here, at the single point every OpenAI-compatible lane
	// goes through, so no lane can quietly bypass them.
	release, allowed := h.resilienceAdmit(ctx, provider, cfg)
	if !allowed {
		return &upstreamError{
			StatusCode: http.StatusServiceUnavailable,
			Body:       []byte(`{"error":{"message":"provider temporarily unavailable","type":"server_error"}}`),
		}
	}
	resp, err := forwardUpstream(ctx, httpClient, cfg, provider, apiKey, body, isStream) //nolint:bodyclose
	if err != nil {
		var upstreamErr *upstreamError
		if errors.As(err, &upstreamErr) {
			if rewritten, ok := executor.DowngradeRejectedToolChoice(body, upstreamErr.StatusCode, upstreamErr.Body); ok {
				resp, err = forwardUpstream(ctx, httpClient, cfg, provider, apiKey, rewritten, isStream) //nolint:bodyclose
			}
		}
	}
	if err != nil {
		// A transport failure never produced a status, which counts for the
		// breaker exactly as a 503 does: the provider did not answer.
		release()
		h.resilienceReport(provider, cfg, 0)
		return fmt.Errorf("forward to upstream: %w", err)
	}
	// The status is the provider's verdict, so report it before the error is
	// translated — only provider-level failures may charge the breaker, and a
	// 401 or 429 says something about the account rather than the provider.
	// The Retry-After travels with the 429 so the account's gate can be held
	// for the window the upstream itself asked for.
	h.resilienceReportWithRetryAfter(provider, cfg, resp.StatusCode, resp.Header.Get("Retry-After"))
	// #2927: Reserve's contract holds the account slot for the duration of the
	// request. For a stream that is when the relay ends, not when headers
	// arrive — the generation runs on — so the slot releases when
	// forwardRequest returns; a long stream holds its account slot, which is
	// the documented tradeoff the concurrency cap exists to enforce.
	// Registered before the body closer below, it runs after it: the response
	// is fully consumed before the slot frees.
	var slotMu sync.Mutex
	activeRelease := release
	releaseActiveSlot := func() {
		slotMu.Lock()
		fn := activeRelease
		activeRelease = nil
		slotMu.Unlock()
		if fn != nil {
			fn()
		}
	}
	setActiveSlot := func(fn func()) {
		slotMu.Lock()
		activeRelease = fn
		slotMu.Unlock()
	}
	if isStream {
		defer releaseActiveSlot()
	} else {
		releaseActiveSlot()
	}

	var bodyCloser io.Closer = resp.Body
	defer func() {
		if bodyCloser != nil {
			bodyCloser.Close()
		}
	}()

	if resp.StatusCode != http.StatusOK {
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, constants.UpstreamErrLimit))
		if err != nil {
			return fmt.Errorf("read upstream error body: %w", err)
		}
		return &upstreamError{StatusCode: resp.StatusCode, Body: respBody, Header: resp.Header}
	}

	start := time.Now()
	if metrics == nil {
		metrics = &streamMetrics{}
	}
	if isStream {
		contentType := resp.Header.Get("Content-Type")
		if !strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
			// Upstream returned non-streaming response (e.g. JSON error with 200 OK)
			log.Warn("stream", "non-stream response", "contentType", contentType)
			if upstreamClaude && !clientClaude {
				return h.handleClaudeUpstreamJSON(ctx, w, resp.Body, metrics)
			}
			return h.handleJSONResponse(ctx, w, resp.Body, translateResponse, metrics)
		}
		// Wrap with SSE stall detection
		stallReader := internalproxy.NewStallReaderWithContext(ctx, resp.Body, cfg.ResolveStallTimeout(internalproxy.ResolveDefaultStallTimeout()), "upstream")
		// The explicit interface type carries the recovery/continuation
		// wrappers reassigned below.
		var relay io.ReadCloser
		relay = stallReader
		bodyCloser = relay
		// #2713: transparent recovery of a truncation that happens before
		// any byte reaches the client (opt-in). The retry re-opens the same
		// request on the same connection; once the holdback commits, every
		// failure propagates exactly as before.
		if resilience.StreamRecoveryEnabled() {
			wireBody := body
			relay = internalproxy.NewRecoverableStream(ctx, relay, func() (io.ReadCloser, error) {
				// #2936: a reopen is a fresh upstream dial, so it passes the
				// same admission control as the original request; the slot
				// rides the returned body's Close. A refusal (breaker open or
				// semaphore full) gives the recovery up, exactly as any other
				// reopen failure does.
				// Release the truncated attempt's slot before re-admitting so
				// MaxConcurrency == 1 streams do not self-deadlock on reopen.
				releaseActiveSlot()
				reopenRelease, allowed := h.resilienceAdmit(ctx, provider, cfg)
				if !allowed {
					return nil, fmt.Errorf("stream recovery reopen not admitted")
				}
				start := time.Now()
				retry, err := forwardUpstream(ctx, httpClient, cfg, provider, apiKey, wireBody, true)
				recordReopenAttempt(ctx, provider, wireBody, retry, err, time.Since(start))
				if err != nil {
					reopenRelease()
					return nil, err
				}
				if retry.StatusCode != http.StatusOK {
					_ = retry.Body.Close()
					reopenRelease()
					return nil, fmt.Errorf("stream recovery reopen status %d", retry.StatusCode)
				}
				setActiveSlot(reopenRelease)
				return releaseOnCloseBody{ReadCloser: retry.Body, release: reopenRelease}, nil
			})
			bodyCloser = relay
		}
		if upstreamClaude && clientClaude {
			// Claude client on a Claude upstream: the frames are already the
			// client's format, so the passthrough lane relays them untouched.
			return h.handleStreamResponse(ctx, w, relay, false, start, metrics)
		}
		if upstreamClaude {
			// OpenAI client on a Messages upstream: translate every Claude
			// event to an OpenAI chunk instead of relaying SSE the client
			// cannot read.
			return h.handleClaudeUpstreamStream(ctx, w, relay, start, metrics)
		}
		// #2713: a genuine finish_reason "length" on the chat passthrough is
		// extended with ONE bounded continuation on the same connection
		// (opt-in); translated and Claude-wire lanes keep their own shape.
		if !clientClaude && !translateResponse && resilience.LengthContinuationEnabled() {
			if limit, eligible := internalproxy.LengthContinuationEligible(body); eligible {
				relay = internalproxy.NewLengthContinuationStream(ctx, relay, func(rctx context.Context, contBody []byte) (io.ReadCloser, error) {
					cont, err := forwardUpstream(rctx, httpClient, cfg, provider, apiKey, contBody, true)
					if err != nil {
						return nil, err
					}
					if cont.StatusCode != http.StatusOK {
						_ = cont.Body.Close()
						return nil, fmt.Errorf("length continuation status %d", cont.StatusCode)
					}
					return cont.Body, nil
				}, body, limit)
				bodyCloser = relay
			}
		}
		return h.handleStreamResponse(ctx, w, relay, translateResponse, start, metrics)
	}
	if upstreamClaude && !clientClaude {
		return h.handleClaudeUpstreamJSON(ctx, w, bufferedNonStreamBody(ctx, cfg, resp, &bodyCloser), metrics)
	}
	return h.handleJSONResponse(ctx, w, bufferedNonStreamBody(ctx, cfg, resp, &bodyCloser), translateResponse, metrics)
}

// bufferedNonStreamBody wraps a non-streaming upstream body in the same stall
// watchdog the streaming branch arms when the upstream forced an event stream
// onto the request: buffering that stream into a JSON reply must abort and
// surface 502 when it stalls (#2322), not hang the client. A body that is not
// an event stream is one document and needs no watchdog.
func bufferedNonStreamBody(ctx context.Context, cfg *providers.ProviderConfig, resp *http.Response, bodyCloser *io.Closer) io.Reader {
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return resp.Body
	}
	stall := internalproxy.NewStallReaderWithContext(ctx, resp.Body, cfg.ResolveStallTimeout(internalproxy.ResolveDefaultStallTimeout()), "upstream-nonstream")
	*bodyCloser = stall
	return stall
}

// handleClaudeUpstreamJSON serves a non-streaming Claude Messages response to a
// Chat Completions client. Translation only runs on a body that really is a
// Claude Message; anything else (a gateway's error envelope, an OpenAI-shaped
// reply) is relayed raw so the client — and the probe verdict — reads the
// failure the upstream actually sent rather than an empty completion.
func (h *ChatHandler) handleClaudeUpstreamJSON(ctx context.Context, w http.ResponseWriter, upstream io.Reader, metrics *streamMetrics) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		// The watchdog aborted a stalled upstream mid-body (#2322): report
		// 502 so combo fallback rotates instead of surfacing an opaque
		// transport error.
		if errors.Is(err, internalproxy.ErrStreamStall) {
			return internalproxy.UpstreamFailure(http.StatusBadGateway, internalproxy.StalledWhileBuffering)
		}
		return fmt.Errorf("read upstream response body: %w", err)
	}
	if internalproxy.LooksLikeSSE(body) {
		// A Messages upstream answered stream:false with an event stream. Fold
		// it into one chat.completion: translate each event to an OpenAI chunk,
		// then aggregate the chunks the same way a forced-SSE OpenAI reply is.
		var folded bytes.Buffer
		state := &translator.ClaudeToOpenAIStreamState{Model: translator.RequestedModelFromContext(ctx)}
		_ = internalproxy.ScanStream(bytes.NewReader(body), func(payload []byte) {
			if out, terr := translator.TranslateClaudeChunkToOpenAI(payload, state); terr == nil {
				folded.Write(out)
			}
		})
		if aggregated, ok := sseToClaudeJSON(folded.Bytes()); ok {
			body = aggregated
		}
	}
	converted := body
	if translator.IsClaudeMessageBody(body) {
		if next, terr := translator.TranslateClaudeResponseToOpenAI(body); terr == nil {
			converted = next
		} else {
			log.Warn("json", "claude response relayed untranslated", "error", terr)
		}
	}
	return h.handleJSONResponse(ctx, w, bytes.NewReader(converted), false, metrics)
}

// handleClaudeUpstreamStream pipes a Claude Messages SSE stream to a Chat
// Completions client, translating each event into an OpenAI chunk.
func (h *ChatHandler) handleClaudeUpstreamStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader, startTime time.Time, metrics *streamMetrics) error {
	// The frames on this lane are Chat Completions chunks, so the keep-alive
	// stays the comment frame a Chat client parses. A Responses client is
	// served by the executor's bridge, not here (see claude_messages.go).
	hw := internalproxy.NewHeartbeatWriter(ctx, w, 0)
	defer func() { _ = hw.Close() }()
	flusher := internalproxy.WriteSSEHeaders(hw)
	// A Messages stream that omits `model` still has to echo one back, and the
	// model the client asked for is the value that is actually true.
	state := &translator.ClaudeToOpenAIStreamState{Model: translator.RequestedModelFromContext(ctx)}
	done := false
	err := internalproxy.ScanStream(upstream, func(payload []byte) {
		if done {
			return
		}
		if string(bytes.TrimSpace(payload)) == "[DONE]" {
			done = true
			return
		}
		out, terr := translator.TranslateClaudeChunkToOpenAI(payload, state)
		if terr != nil {
			log.Error("stream", "claude chunk translate error", "error", terr)
			return
		}
		if len(out) == 0 {
			return
		}
		if metrics.TTFT == 0 {
			metrics.TTFT = time.Since(startTime).Milliseconds()
		}
		_, _ = metrics.ResponseBuf.Write(out)
		metrics.NoteOutput(time.Now())
		if _, werr := hw.Write(out); werr != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		if bytes.Contains(out, []byte("[DONE]")) {
			done = true
		}
	})
	if state.Usage != nil {
		translator.SetUsage(ctx, state.Usage)
	}
	if err != nil {
		if !done {
			// A mid-stream read failure (stall watchdog, RST, deadline) must
			// end in-band: the 200 is already on the wire, so an OpenAI client
			// left with a bare truncated chunk stream reads cut-off text as a
			// complete answer. The error frame carries the closing [DONE]
			// (issue #2920, mirroring sseCopier.abort).
			code, message := internalproxy.ClassifyStreamAbort(err)
			frame := internalproxy.BuildStreamErrorBytes(code, message, internalproxy.SSEFormatOpenAI)
			_, _ = metrics.ResponseBuf.Write(frame)
			_, _ = hw.Write(frame)
			if flusher != nil {
				flusher.Flush()
			}
		}
		return err
	}
	if !done {
		// The upstream drained without a terminal event: close the stream the
		// way a natural finish would, so the client does not hang on the read.
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
	return nil
}
