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
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/translator"
	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// sseSniffBytes bounds the head read that decides a mislabelled stream: SSE
// always opens with a `data:`/`event:` field line, so the first kilobyte is
// verdict enough and the rest of the stream stays live.
const sseSniffBytes = 1024

// sniffStreamHead reads the head of a live body: it stops as soon as one
// field line has arrived (an SSE body announces itself in its first field
// line) or the cap is reached, without waiting for more bytes than the peer
// has sent. A plain io.ReadAll(LimitReader(...)) would block here until the
// cap fills or the stream ends — exactly the buffering this sniff exists to
// avoid.
//
// Leading blank lines are skipped rather than ending the sniff. A provider
// that flushes an empty keepalive line before its first frame is still a
// stream, and a verdict taken on that blank line folds the whole turn into a
// single document — a client that asked for a stream then reads one.
func sniffStreamHead(r io.Reader) []byte {
	buf := make([]byte, sseSniffBytes)
	head := make([]byte, 0, sseSniffBytes)
	for len(head) < sseSniffBytes {
		n, rerr := r.Read(buf[len(head):])
		head = append(head, buf[len(head):len(head)+n]...)
		if rerr != nil || n == 0 {
			break
		}
		if bytes.IndexByte(head[firstLineStart(head):], '\n') >= 0 {
			break
		}
	}
	return head
}

// firstLineStart returns the offset of the first line in head that carries
// something, so the sniff reads past leading blank lines instead of deciding
// on one. SSE frame separators are blank lines, and a chunked provider may
// flush one before its first field.
func firstLineStart(head []byte) int {
	for i := range head {
		switch head[i] {
		case '\n':
			continue
		case '\r':
			// A trailing CR is undecided until the next byte arrives: the
			// sniff reads on rather than judging the line.
			if i+1 == len(head) || head[i+1] == '\n' {
				continue
			}
			return i
		default:
			return i
		}
	}
	return len(head)
}

// replayBody replays an already-read head ahead of a live upstream body while
// keeping that body's Close. A NopCloser here would leave the socket
// unclosable: the stall watchdog ends a stuck stream by closing the reader,
// and the deferred close releases the connection, so both have to reach the
// upstream body rather than a wrapper that swallows the close.
type replayBody struct {
	io.Reader
	io.Closer
}

// renameMaxTokensBody moves max_tokens onto max_completion_tokens and drops
// the old key, keeping an explicit client-sent target value. A body without
// max_tokens, or one that does not parse as an object, returns unchanged.
func renameMaxTokensBody(body []byte) []byte {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	raw, ok := m["max_tokens"]
	if !ok {
		return body
	}
	if _, exists := m["max_completion_tokens"]; !exists {
		m["max_completion_tokens"] = raw
	}
	delete(m, "max_tokens")
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}

// volcengineArkGLM5OutputCeiling is Volcengine Ark's output-token ceiling for
// GLM-5 models. Ark answers HTTP 400 for a GLM-5 request that asks for more
// than this, so a client budget above it is folded down before dispatch.
const volcengineArkGLM5OutputCeiling = 4096

// volcengineArkKimiOutputCeiling is Volcengine Ark's output-token ceiling for
// the Kimi family. Mirrors upstream paramSupport.js: the Kimi-K2.7-Code
// catalogue advertises maxOutput 262144, but Ark caps the family at 32768 and
// answers 400 "integer above maximum value, expected <= 32768" for a larger
// budget. clampToModelMaxOutput alone leaves it uncapped precisely because the
// advertised ceiling is far above the endpoint's, so the endpoint cap is
// pinned here and min() with the model ceiling still applies when a variant
// declares something lower.
const volcengineArkKimiOutputCeiling = 32768

// clampVolcengineArkOutputTokens folds an output budget above the Ark endpoint
// ceiling down to it, for the two model families Ark caps below their
// advertised maxOutput: GLM-5 (4096) and Kimi (32768). A budget at or below the
// ceiling, a request that sets no budget, and every other model are left
// byte-identical. All three output-budget spellings are clamped: max_tokens,
// max_completion_tokens and max_output_tokens.
func clampVolcengineArkOutputTokens(provider string, body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	model, _ := m["model"].(string)
	ceiling, ok := volcengineArkOutputCeilingFor(model)
	if !ok {
		return body
	}
	// The endpoint ceiling, further bounded by the model's declared maxOutput
	// from the capability registry when that is lower.
	maxOutputCap := ceiling
	if maxOutput := providers.GetCapabilitiesForModel(provider, model).MaxOutput; maxOutput > 0 && maxOutput < maxOutputCap {
		maxOutputCap = maxOutput
	}
	changed := false
	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		v, ok := m[field]
		if !ok {
			continue
		}
		n, ok := outputBudgetOf(v)
		if !ok || n <= int64(maxOutputCap) {
			continue
		}
		m[field] = maxOutputCap
		changed = true
	}
	if !changed {
		return body
	}
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}

// volcengineArkOutputCeilingFor returns the Ark endpoint output ceiling for a
// model, and whether the model has one at all.
//
// Matching is by family substring, which is what makes a new variant land
// without an edit here: "Kimi-K2.6", "kimi-k2.7-code" and a Doubao id carrying
// the qualifier all match. A model in neither capped family is left alone,
// because Ark's other models accept their advertised maxOutput.
func volcengineArkOutputCeilingFor(model string) (int, bool) {
	lower := strings.ToLower(model)
	switch {
	case strings.Contains(lower, "glm-5"):
		return volcengineArkGLM5OutputCeiling, true
	case strings.Contains(lower, "kimi"):
		return volcengineArkKimiOutputCeiling, true
	default:
		return 0, false
	}
}

// DowngradeJsonSchemaToJSONObject downgrades response_format from "json_schema"
// to {"type":"json_object"} for providers like DeepSeek or openai-compatible nodes
// that do not support OpenAI Structured Outputs (upstream decolua/9router PR #5304).
func DowngradeJsonSchemaToJSONObject(body []byte) []byte {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	rawRF, ok := m["response_format"]
	if !ok || len(rawRF) == 0 {
		return body
	}
	var rf struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rawRF, &rf); err != nil {
		return body
	}
	if rf.Type != "json_schema" {
		return body
	}
	m["response_format"] = jsontext.Value(`{"type":"json_object"}`)
	if out, err := json.Marshal(m); err == nil {
		return out
	}
	return body
}

// normalizeGroqGPTOSSRequest patches a Groq gpt-oss request so strict JSON
// validation survives the model's Harmony reasoning channel. Groq answers
// 400 json_validate_failed ("Failed to validate JSON") when a structured
// response_format rides next to a raw/unparsed reasoning stream that leaks
// analysis-channel text into the content. Pinning reasoning_format to
// "parsed" moves the chain-of-thought into message.reasoning and leaves the
// JSON payload clean. A client-supplied reasoning_format is respected.
// Non-gpt-oss Groq models and non-JSON requests are left byte-identical.
//
// It also clamps reasoning_effort to Groq's enum for gpt-oss
// (low|medium|high, probed live 2026-11-07: minimal/xhigh/auto/none/max all
// answer 400). Out-of-range levels coming from the unified thinking pass
// (the capability table advertises minimal..xhigh for gpt-oss) are folded to
// the nearest valid level by rank; a valid level or an absent effort is
// left untouched. This clamp runs on every gpt-oss request, not only JSON
// ones, because the 400 is unrelated to response_format.
func normalizeGroqGPTOSSRequest(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	model, _ := m["model"].(string)
	if !isGroqGPTOSSModel(model) {
		return body
	}
	changed := false
	if clamped, ok := clampGroqReasoningEffort(m["reasoning_effort"]); ok {
		m["reasoning_effort"] = clamped
		changed = true
	}
	if rf, ok := m["response_format"]; ok {
		if rfMap, ok := rf.(map[string]any); ok {
			if rfType, _ := rfMap["type"].(string); rfType == "json_object" || rfType == "json_schema" {
				if _, exists := m["reasoning_format"]; !exists {
					m["reasoning_format"] = "parsed"
					changed = true
				}
			}
		}
	}
	if !changed {
		return body
	}
	if out, err := marshalStable(m); err == nil {
		return out
	}
	return body
}

// clampGroqReasoningEffort folds a reasoning_effort outside Groq's
// gpt-oss enum (low|medium|high) to the nearest valid level by rank.
// Ranking follows the unified effort vocabulary (none < minimal < low <
// medium < high < xhigh < max): anything at or below low becomes low,
// anything at or above high becomes high, anything else (auto, unknown,
// non-string) becomes medium. (clamped, true) when the wire value must
// change; a valid level or an absent effort returns ("", false).
func clampGroqReasoningEffort(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		if v == nil {
			return "", false
		}
		return "medium", true
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "low", "medium", "high":
		return "", false
	case "", "none", "minimal", "default":
		return "low", true
	case "xhigh", "max", "ultra":
		return "high", true
	}
	return "medium", true
}

// isGroqGPTOSSModel reports whether a Groq wire model id is a gpt-oss
// Harmony model (openai/gpt-oss-120b, openai/gpt-oss-20b) whose reasoning
// stream must be parsed for structured outputs to validate.
func isGroqGPTOSSModel(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lower, "gpt-oss")
}

// applyToolNameAlias rewrites req.Body to alias tool names that violate the
// upstream's function-name constraint (over 64 chars, or carrying a char
// outside [A-Za-z0-9_-]) for the providers that enforce it, and returns the
// fitted body and map for response restoration. If the provider does not
// enforce the limit or no name violates it, req.Body is unchanged and a nil map
// is returned. translator.UsesToolNameHash is the single source of truth for
// which providers that is (openai, azure, azure-openai, azure-ai).
func applyToolNameAlias(req *Request) ([]byte, map[string]string) {
	if !translator.UsesToolNameHash(req.Provider) {
		return req.Body, nil
	}
	return translator.FitToolNamesForProvider(req.Body, req.Provider)
}

// ForwardOpenAI sends an OpenAI-format request and writes the response.
func ForwardOpenAI(w http.ResponseWriter, req *Request) error {
	// Alias tool names the upstream would reject (over 64 chars, or carrying a
	// char outside [A-Za-z0-9_-]). OmniRoute #20258 spec:
	// `${safePrefix}_${sha256(name)[:12]}`.
	fittedBody, toolNameMap := applyToolNameAlias(req)
	if len(toolNameMap) > 0 {
		req.Body = fittedBody
		req.ToolNameMap = mergeToolNameMaps(req.ToolNameMap, toolNameMap)
	}
	// Provider-scoped param rules from upstream paramSupport strip unsupported
	// params on the outgoing body (executors/default.js:91). The openai rule
	// renames max_tokens because current OpenAI models answer 400 "Use
	// 'max_completion_tokens' instead".
	if req.Provider == "openai" {
		req.Body = renameMaxTokensBody(req.Body)
	}
	if req.Provider == "deepseek" {
		req.Body = DowngradeJsonSchemaToJSONObject(req.Body)
	}
	if req.Provider == "groq" {
		req.Body = normalizeGroqGPTOSSRequest(req.Body)
	}
	if req.Provider == "volcengine-ark" {
		// Volcengine Ark answers HTTP 400 when a GLM-5 or Kimi model is asked
		// for more than its endpoint ceiling (4096 and 32768 respectively), so
		// a client budget above it is folded down before the request leaves the
		// upstream. The ceiling is further bounded by the model's declared
		// maxOutput from the capability registry when that is lower.
		req.Body = clampVolcengineArkOutputTokens(req.Provider, req.Body)
	}
	body := req.Body
	if isMistralVibeRequest(req) {
		// ForwardMistral normally does this before calling us; the guard keeps
		// direct callers (tests and internal relays) on the same wire contract.
		body = normalizeMistralVibeRequest(body)
		if req.OnUpstreamError == nil {
			req.OnUpstreamError = func(status int, detail []byte) ([]byte, bool) {
				if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
					return nil, false
				}
				return snapMistralVibeReasoningEffort(body, detail)
			}
		}
	}
	// The response body is transferred to bodyCloser below, not leaked here.
	resp, err := proxy.ForwardOpenAI(req.Ctx, req.Client, req.Config, req.APIKey, body, req.IsStream) //nolint:bodyclose
	if err != nil && req.OnUpstreamError != nil {
		// Non-2xx answers arrive as a typed UpstreamError with the body already
		// captured. A provider-scoped hook may repair a fixable param; replay
		// at most once, then fall through to the original error.
		var upstreamErr *proxy.UpstreamError
		if errors.As(err, &upstreamErr) {
			if rewritten, ok := req.OnUpstreamError(upstreamErr.StatusCode, upstreamErr.Body); ok {
				req.OnUpstreamError = nil
				body = rewritten
				resp, err = proxy.ForwardOpenAI(req.Ctx, req.Client, req.Config, req.APIKey, body, req.IsStream) //nolint:bodyclose
			}
		}
	}
	if err != nil {
		return fmt.Errorf("ForwardOpenAI upstream: %w", err)
	}

	var bodyCloser io.Closer = resp.Body
	defer func() {
		if bodyCloser != nil {
			bodyCloser.Close()
		}
	}()

	// Forward the upstream's retry and rate-limit headers before any branch
	// below writes a status: they tell the client when it is worth retrying,
	// and dropping them turns a throttle into an opaque failure. Applied on
	// every response path, like upstream upstreamResponseHeaders.
	forwardUpstreamResponseHeaders(w, resp.Header)

	if req.IsStream {
		streamBody := io.ReadCloser(resp.Body)
		if !isEventStreamResponse(resp.Header) {
			// A 200 that is not an event stream is usually one document, not
			// a stream. Piping it through the SSE scanner yields zero frames,
			// SSECopy closes it with [DONE], and the client reads a
			// successful empty completion while the router never gets a
			// chance to fail over. A bounded head sniff decides instead of a
			// whole-body read: SSE always announces itself in the first
			// field lines, so a provider that mislabels its stream as JSON
			// still streams frame by frame, and only a genuine document (an
			// HTML error page, a blank 200) is read whole and validated as
			// JSON.
			head := sniffStreamHead(resp.Body)
			if proxy.LooksLikeSSE(head) {
				// An event stream the provider mislabelled: hand the sniffed
				// head back and let the rest stream live. The upstream body
				// stays the Closer so the stall watchdog and the deferred
				// close can still reach the socket.
				streamBody = replayBody{Reader: io.MultiReader(bytes.NewReader(head), resp.Body), Closer: resp.Body}
			} else {
				rest, rerr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes-int64(len(head))))
				if rerr != nil {
					return fmt.Errorf("read upstream body: %w", rerr)
				}
				if isMistralVibeRequest(req) {
					full := append(head, rest...)
					full = normalizeMistralVibeCompletion(full)
					return jsonResponse(req.Ctx, w, bytes.NewReader(full), req.TranslateResp, req.ResponseBuf)
				}
				return jsonResponse(req.Ctx, w, bytes.NewReader(append(head, rest...)), req.TranslateResp, req.ResponseBuf)
			}
		}
		stallReader := proxy.NewStallReaderWithContext(req.Ctx, streamBody, req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "openai")
		bodyCloser = stallReader
		if req.UpstreamClaude {
			// Upstream is Claude Messages, client is OpenAI (/v1/chat/completions):
			// translate the response instead of passing Claude SSE through.
			return handleClaudeMessagesStream(w, req, stallReader)
		}
		return execSSEStream(w, stallReader, req)
	}
	if req.UpstreamClaude {
		return handleClaudeMessagesNonStream(w, req, resp.Body)
	}
	if req.ToolNameMap != nil {
		// Claude OAuth tool cloaking: restore original tool names before
		// the response reaches the client.
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
		if rerr != nil {
			return fmt.Errorf("read upstream body: %w", rerr)
		}
		decloaked := DecloakClaudeResponseBody(raw, req.ToolNameMap)
		return jsonResponse(req.Ctx, w, bytes.NewReader(decloaked), req.TranslateResp, req.ResponseBuf)
	}
	if isMistralVibeRequest(req) {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
		if rerr != nil {
			return fmt.Errorf("read upstream body: %w", rerr)
		}
		raw = normalizeMistralVibeCompletion(raw)
		return jsonResponse(req.Ctx, w, bytes.NewReader(raw), req.TranslateResp, req.ResponseBuf)
	}
	return jsonResponse(req.Ctx, w, resp.Body, req.TranslateResp, req.ResponseBuf)
}

func execSSEStream(w http.ResponseWriter, upstream io.Reader, req *Request) error {
	startTime := req.StartTime
	if startTime.IsZero() {
		startTime = time.Now()
	}
	return sseStream(sseStreamOpts{
		W: w, Upstream: upstream, Translate: req.TranslateResp, StartTime: startTime,
		TTFT: req.TTFT, Buf: req.ResponseBuf, Ctx: req.Ctx, ToolNameMap: req.ToolNameMap,
		LiftReasoningAliases: req.LiftReasoningAliases,
		MistralVibe:          isMistralVibeRequest(req),
	})
}

// isEventStreamResponse reports whether an upstream response is an event
// stream. A missing Content-Type is not one: the body decides.
func isEventStreamResponse(h http.Header) bool {
	return strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream")
}

// sseStreamOpts bundles sseStream inputs. Eight positional params (an
// io.Reader next to an io.Writer, two adjacent time/TTFT values) made call
// sites unreadable; named fields fix the call sites while the function body
// intentionally keeps short local aliases.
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
}

// sseStream pipes SSE chunks to client with optional format translation.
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
			o.Upstream = &mistralVibeSSEPatchReader{
				src: o.Upstream, patcher: &mistralVibeStreamPatcher{},
			}
		}
		return streamChatToResponses(o)
	}

	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	defer hw.Close()
	flusher := proxy.WriteSSEHeaders(hw)

	if !translate {
		if toolNameMap != nil {
			decloaker := NewClaudeStreamDecloaker(toolNameMap)
			var writeErr error
			doneSent := false
			sawTerminal := false // saw message_delta (with stop_reason) or message_stop
			var streamUsage *translator.OpenAIUsage
			err := proxy.ScanStream(upstream, func(chunk []byte) {
				if writeErr != nil || doneSent {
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
					if bytes.Contains(ev.Payload, []byte(`"message_delta"`)) || bytes.Contains(ev.Payload, []byte(`"message_stop"`)) {
						sawTerminal = true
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
					if acc := translator.AccumulateClaudeStreamUsage(streamUsage, ev.Payload); acc != nil && acc != streamUsage {
						streamUsage = acc
						translator.SetUsage(ctx, streamUsage)
					}
					markTTFT(&Request{TTFT: ttft, StartTime: startTime}, startTime)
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
				}
			})
			if writeErr != nil {
				return fmt.Errorf("write to client: %w", writeErr)
			}
			// Truncated or mid-stream aborted upstream. HTTP 200 is already
			// on the wire, so report the failure in-band: openai-python
			// raises on a `data:` payload carrying `error` rather than
			// keeping the truncated text (upstream 93001213).
			if err != nil || !sawTerminal {
				code, message := proxy.ClassifyStreamAbort(err)
				_, _ = hw.Write(proxy.BuildStreamErrorBytes(code, message, proxy.SSEFormatClaude))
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
		var streamUsage *translator.OpenAIUsage
		return proxy.SSECopy(hw, upstream, flusher, func(chunk []byte) {
			markTTFT(&Request{TTFT: ttft, StartTime: startTime}, startTime)
			if buf != nil {
				_, _ = buf.Write(chunk)
			}
			streamUsage = captureUsageFromSSEChunk(ctx, streamUsage, chunk)
		}, patchers...)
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
	err := proxy.ScanStream(upstream, func(chunk []byte) {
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
		markTTFT(&Request{TTFT: ttft, StartTime: startTime}, startTime)
		if buf != nil {
			_, _ = buf.Write(translated)
		}
		hw.Write(translated)
		if flusher != nil {
			flusher.Flush()
		}
	})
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
		hw.Write([]byte("data: [DONE]\n\n"))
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

// captureUsageFromSSEChunk accumulates usage from SSE frames across chunks.
// acc carries the running Claude stream usage (message_start + message_delta)
// across calls; the caller threads it back in. A Claude event is handled first
// because a message_delta carries only output_tokens, and the generic parsers
// would otherwise replace the prompt/cache figures set at message_start.
func captureUsageFromSSEChunk(ctx context.Context, acc *translator.OpenAIUsage, chunk []byte) *translator.OpenAIUsage {
	const maxUsageFrame = 1 << 20
	trimmed := bytes.TrimSpace(chunk)
	if len(trimmed) > maxUsageFrame {
		trimmed = trimmed[:maxUsageFrame]
	}
	if !bytes.Contains(trimmed, []byte("data:")) {
		return acc
	}
	// Every parser the scan feeds requires the JSON `"usage"` key, so a chunk
	// without the substring cannot yield usage. The check is what keeps this
	// cheap: without it, each read pays a fresh ScanStream — a new 64KB
	// scanner buffer per call — on content chunks that never carry usage.
	if !bytes.Contains(trimmed, []byte(`"usage"`)) {
		return acc
	}
	_ = proxy.ScanStream(bytes.NewReader(trimmed), func(payload []byte) {
		if bytes.Equal(bytes.TrimSpace(payload), []byte("[DONE]")) {
			return
		}
		if next := translator.AccumulateClaudeStreamUsage(acc, payload); next != acc {
			acc = next
			translator.SetUsage(ctx, acc)
			return
		}
		usage := translator.ParseResponseUsage(payload)
		if usage == nil {
			usage = translator.ParseResponsesUsage(payload)
		}
		if usage != nil {
			acc = usage
			translator.SetUsage(ctx, usage)
		}
	})
	return acc
}

// jsonResponse writes the upstream JSON response with optional translation.
func jsonResponse(ctx context.Context, w http.ResponseWriter, upstream io.Reader, translate bool, buf io.Writer) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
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

	if armed, canFallback := proxy.ZeroContentProbe(ctx); armed && proxy.IsZeroContentResponse(body) {
		if canFallback {
			return &proxy.ZeroContentError{Body: body}
		}
		// The last member of a combo serves its zero-content response normally (FR3).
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
	// A model asked for machine-readable JSON may still answer with a ```json
	// fence. Unwrap it here — after the guardrail has seen the model's own
	// words, before either write path hands bytes to the client — so the
	// unwrapped body is what the log buffer and both the OpenAI and Claude
	// write paths send. Only a body whose contents parse as JSON is unwrapped,
	// and only for a request that asked for JSON.
	body = jsonfence.ApplyContents(ctx, body)

	if buf != nil {
		buf.Write(body)
	}

	// A /v1/responses client on a Chat Completions upstream needs the answer in
	// the Responses shape; translate marks a Claude client, which it is not.
	// The raw Chat body still went to the log buffer and to usage parsing,
	// exactly as it does for the Claude path.
	if translator.NeedsResponsesBridge(ctx) {
		return jsonResponseAsResponses(ctx, w, body)
	}

	if translate {
		translated, usage, err := translator.TranslateOpenAIToClaude(body)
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
		w.Write(translated)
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
	w.Write(body)
	return nil
}

// sseDataFrames returns the JSON payload of every `data:` frame.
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
