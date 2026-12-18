package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/translator"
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
	if req.OnUpstreamError == nil {
		req.OnUpstreamError = func(status int, detail []byte) ([]byte, bool) {
			if rewritten, ok := claudeThinkingRecovery(body, status, detail); ok {
				return rewritten, true
			}
			return DowngradeRejectedToolChoice(body, status, detail)
		}
	} else {
		// Preserve an existing provider hook while still allowing the generic
		// forced-pin repair. The composed hook remains one replay total.
		providerHook := req.OnUpstreamError
		req.OnUpstreamError = func(status int, detail []byte) ([]byte, bool) {
			if rewritten, ok := providerHook(status, detail); ok {
				return rewritten, true
			}
			if rewritten, ok := claudeThinkingRecovery(body, status, detail); ok {
				return rewritten, true
			}
			return DowngradeRejectedToolChoice(body, status, detail)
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
		if isOllamaNDJSONResponse(req.Provider, resp.Header) {
			// Ollama's native stream is NDJSON, not SSE, so the document branch
			// below would read the whole 200, fail the JSON parse, and report a
			// healthy stream as an unusable body (upstream a63ed187).
			return relayOllamaNDJSON(w, resp.Body, req.ResponseBuf)
		}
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
			relay = proxy.NewRecoverableStream(req.Ctx, relay, func() (io.ReadCloser, error) {
				resp, err := proxy.ForwardOpenAI(req.Ctx, req.Client, req.Config, req.APIKey, wireBody, true)
				if err != nil {
					return nil, err
				}
				if resp.StatusCode != http.StatusOK {
					_ = resp.Body.Close()
					return nil, fmt.Errorf("stream recovery reopen status %d", resp.StatusCode)
				}
				return resp.Body, nil
			})
			bodyCloser = relay
		}
		if req.UpstreamClaude {
			// Upstream is Claude Messages, client is OpenAI (/v1/chat/completions):
			// translate the response instead of passing Claude SSE through.
			return handleClaudeMessagesStream(w, req, relay)
		}
		// #2713: a genuine finish_reason "length" on the chat passthrough is
		// extended with ONE bounded continuation on the same connection
		// (opt-in); every other lane keeps its own wire shape.
		if resilience.LengthContinuationEnabled() && !req.TranslateResp {
			if limit, eligible := proxy.LengthContinuationEligible(body); eligible {
				relay = proxy.NewLengthContinuationStream(req.Ctx, relay, func(ctx context.Context, contBody []byte) (io.ReadCloser, error) {
					resp, err := proxy.ForwardOpenAI(ctx, req.Client, req.Config, req.APIKey, contBody, true)
					if err != nil {
						return nil, err
					}
					if resp.StatusCode != http.StatusOK {
						_ = resp.Body.Close()
						return nil, fmt.Errorf("length continuation status %d", resp.StatusCode)
					}
					return resp.Body, nil
				}, body, limit)
				bodyCloser = relay
			}
		}
		return execSSEStream(w, relay, req)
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
	buffered := io.ReadCloser(resp.Body)
	if isEventStreamResponse(resp.Header) {
		// An SSE-only upstream answered a non-streaming request with an event
		// stream. Buffering it below must not hang forever when the upstream
		// stalls mid-stream: the same watchdog the streaming branch arms
		// bounds every idle gap, and the aborted read surfaces 502 so combo
		// fallback rotates (#2322).
		buffered = proxy.NewStallReaderWithContext(req.Ctx, resp.Body, req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "openai-nonstream")
		bodyCloser = buffered
	}
	return jsonResponse(req.Ctx, w, buffered, req.TranslateResp, req.ResponseBuf)
}
