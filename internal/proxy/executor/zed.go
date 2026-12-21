package executor

// Zed Cloud serving lane.
//
// Zed is not an OpenAI-compatible endpoint. A completion is two calls behind
// two different auth layers:
//
//	layer 1  Authorization: {user_id} {access_token}   POST /client/llm_tokens
//	layer 2  Authorization: Bearer {llm_token}         POST /completions
//
// and the model call takes a Zed envelope that wraps the provider-native body:
//
//	{"provider":"anthropic","model":"claude-haiku-5-5",
//	 "provider_request":{...Anthropic Messages body...},"thread_id":"..."}
//
// The client of this gateway speaks OpenAI chat completions, so the reply is
// translated back: Claude SSE through the translator package, Responses SSE
// through the same Codex bridge every Responses upstream uses.
//
// The account-level calls (token exchange, model catalogue) live in
// internal/providers/zed.go, which the dashboard's live catalogue already
// uses. This file owns only the serving lane, and keeps its own token cache so
// the exchange travels on the connection's own HTTP client (proxy pools, TLS
// fallback) instead of a bare one.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

const (
	// zedDefaultOrigin is the host serving both the account API and the model
	// API. The connection's BaseURL decides the origin when it names one, so a
	// test or a mirror can point elsewhere.
	zedDefaultOrigin = "https://cloud.zed.dev"

	// zedLLMTokenTTL bounds a cached LLM token whose JWT carries no readable
	// expiry. Same conservative window the catalogue client uses.
	zedLLMTokenTTL = 30 * time.Minute

	// zedLLMTokenSkew retires a token slightly before its stated expiry so a
	// request never starts on one that dies mid-flight.
	zedLLMTokenSkew = 60 * time.Second

	// zedDefaultMaxOutputTokens is the output budget a Claude body gets when
	// the client named none. Anthropic requires a positive max_tokens.
	zedDefaultMaxOutputTokens = 4096
)

// Zed's status-protocol headers. Upstream zedAuth.js sends them so the cloud
// can emit {"status":...} frames and a stream-ended request-completion status;
// without them a failed completion can be reported only as a dropped stream.
const (
	zedHeaderExpiredToken   = "x-zed-expired-token"
	zedHeaderOutdatedToken  = "x-zed-outdated-token"
	zedHeaderSupportsStatus = "x-zed-client-supports-status-messages"
	zedHeaderStreamEnded    = "x-zed-client-supports-stream-ended-request-completion-status"
	zedHeaderSupportsXAI    = "x-zed-client-supports-x-ai"
	zedHeaderVersion        = "x-zed-version"
	zedUserAgent            = "9router/zed"
	zedVersion              = "0.200.0"
)

// zedOrigin derives the account/model API origin from the connection's base
// URL. The registry points BaseURL at /completions; only its origin is used,
// because the two Zed APIs live at fixed paths under one host.
func zedOrigin(cfg *providers.ProviderConfig) string {
	if cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(cfg.BaseURL)); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	return zedDefaultOrigin
}

// zedCredentials reads the three providerSpecificData values and the stored
// credential blob off the request.
func zedCredentials(req *Request) providers.ZedCredentials {
	creds := providers.ZedCredentials{AccessToken: req.APIKey}
	if psd := req.ConnData; psd != nil {
		creds.UserID = zedConnString(psd, "userId")
		creds.OrganizationID = zedConnString(psd, "organizationId")
		creds.SystemID = zedConnString(psd, "systemId")
	}
	return creds
}

func zedConnString(psd map[string]any, key string) string {
	if v, ok := psd[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// ForwardZed serves a Zed Cloud completion: two-stage auth, the Zed envelope,
// and the provider-native reply translated to OpenAI chat completions.
func ForwardZed(w http.ResponseWriter, req *Request) error {
	if req == nil || req.Config == nil {
		return proxy.UpstreamFailure(http.StatusInternalServerError, "zed: executor misconfigured")
	}
	creds := zedCredentials(req)
	if creds.AccessToken == "" || creds.UserID == "" {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       []byte(`{"error":{"message":"zed: connection is missing the access token or user id","type":"auth_error","code":401}}`),
		}
	}

	requested := strings.TrimSpace(req.ModelName)
	if requested == "" {
		requested = zedBodyModel(req.Body)
	}
	origin := zedOrigin(req.Config)
	// Upstream resolveModel() consults the account's live /models catalogue
	// first so a model id is never guessed against the wrong provider dialect.
	wire := resolveZedWireModel(req.Ctx, req.Client, origin, creds, requested)
	if wire.Provider == "" {
		return proxy.UpstreamFailure(http.StatusBadRequest,
			fmt.Sprintf("zed: model %q is not served by Zed (unknown provider)", requested))
	}

	envelope, err := BuildZedCompletionBody(req.Body, wire, req.SessionID, req.APIKeyID)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusBadRequest, err.Error())
	}

	token, err := zedLLMToken(req.Ctx, req.Client, origin, creds, false)
	if err != nil {
		return err
	}
	resp, err := zedPostCompletion(req, origin, creds, token, envelope)
	if err != nil {
		// A 401 or an expired/outdated-token header on the model call means the
		// cached LLM token is dead (revoked, or expired earlier than its exp
		// claim promised): mint once more and replay. A rejected account token
		// from the exchange itself is not replayed.
		if !zedNeedsTokenRefresh(err) {
			return err
		}
		token, err = zedLLMToken(req.Ctx, req.Client, origin, creds, true)
		if err != nil {
			return err
		}
		resp, err = zedPostCompletion(req, origin, creds, token, envelope)
		if err != nil {
			return err
		}
	}

	var bodyCloser = resp.Body
	defer func() {
		if bodyCloser != nil {
			_ = bodyCloser.Close()
		}
	}()
	forwardUpstreamResponseHeaders(w, resp.Header)

	if req.IsStream {
		streamBody := io.ReadCloser(resp.Body)
		if !isEventStreamResponse(resp.Header) {
			data, rerr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
			if rerr != nil {
				return fmt.Errorf("read zed response: %w", rerr)
			}
			if !proxy.LooksLikeSSE(data) && !zedLooksLikeJSONL(data) {
				return zedWriteWhole(w, req, wire, data)
			}
			streamBody = io.NopCloser(bytes.NewReader(data))
		}
		stall := proxy.NewStallReaderWithContext(req.Ctx, streamBody, req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "zed")
		bodyCloser = stall
		return zedPipeStream(w, req, wire, stall)
	}

	data, rerr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
	if rerr != nil {
		return fmt.Errorf("read zed response: %w", rerr)
	}
	return zedWriteWhole(w, req, wire, data)
}

// zedPipeStream hands a live upstream stream to the translator for the wire
// dialect: Anthropic events to the Claude bridge, Responses events to the
// Codex one.
//
// Zed frames its stream as JSON Lines, so the events are re-framed as SSE
// before they reach a bridge that only speaks SSE.
func zedPipeStream(w http.ResponseWriter, req *Request, wire ZedWireModel, upstream io.Reader) error {
	framed := zedJSONLToSSE(upstream)
	// Zed's bridges do not set TTFT themselves (the Claude one only does on
	// its TranslateResp passthrough), so the first frame read off the stream
	// is what marks the metric. Without this the request is logged with no
	// time-to-first-token at all.
	if req.TTFT != nil && *req.TTFT == 0 {
		start := req.StartTime
		if start.IsZero() {
			start = time.Now()
		}
		framed = &zedTTFTReader{inner: framed, ttft: req.TTFT, start: start}
	}
	switch wire.Provider {
	case "anthropic":
		return handleClaudeMessagesStream(w, req, framed)
	case "google":
		return zedGeminiStream(w, req, framed)
	default:
		return handleCodexStream(w, req, framed)
	}
}

// zedWriteWhole answers from a complete upstream body, which may be a JSON
// document or a whole stream (Zed streams even for a non-streaming ask).
func zedWriteWhole(w http.ResponseWriter, req *Request, wire ZedWireModel, data []byte) error {
	// Zed streams even for a non-streaming ask, so this path reads the whole
	// body before answering. The metric still belongs to the first upstream
	// byte: without this the request is logged with no time-to-first-token at
	// all, which is indistinguishable from an executor that never tracked it.
	if len(data) > 0 {
		markTTFT(req.TTFT, req.StartTime)
	}
	if zedLooksLikeJSONL(data) {
		// JSON Lines: re-frame as SSE, then fold it into the single document
		// a non-streaming client expects.
		data = readAllFramed(data)
	}
	if wire.Provider == "anthropic" {
		if !proxy.LooksLikeSSE(data) {
			return handleClaudeMessagesNonStream(w, req, bytes.NewReader(data))
		}
		aggregated, err := zedAggregateClaudeSSE(data)
		if err != nil {
			return err
		}
		if usage := translator.ParseClaudeUsage(aggregated); usage != nil {
			translator.SetUsage(req.Ctx, usage)
		}
		return handleClaudeMessagesNonStream(w, req, bytes.NewReader(aggregated))
	}
	if wire.Provider == "google" {
		if proxy.LooksLikeSSE(data) {
			// A streamed Gemini body: fold the events into one document.
			return zedGeminiWhole(w, req, zedAggregateGeminiSSE(data))
		}
		return zedGeminiWhole(w, req, data)
	}
	if proxy.LooksLikeSSE(data) {
		return handleCodexStream(w, req, bytes.NewReader(data))
	}
	converted, err := zedResponsesJSONToChat(data)
	if err != nil {
		return err
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(converted), req.TranslateResp, req.ResponseBuf)
}

// zedPostCompletion runs POST /completions with the layer-2 bearer token.
// The token is passed in rather than minted here so the caller owns the
// refresh-on-401 policy: one mint, one replay, no nested retries.
func zedPostCompletion(req *Request, origin string, creds providers.ZedCredentials, token string, envelope []byte) (*http.Response, error) {
	headers := map[string]string{
		"Content-Type":          "application/json",
		"Accept":                "application/x-ndjson, text/event-stream, */*",
		"Authorization":         "Bearer " + token,
		"User-Agent":            zedUserAgent,
		zedHeaderVersion:        zedVersion,
		zedHeaderSupportsStatus: "true",
		zedHeaderStreamEnded:    "true",
		zedHeaderSupportsXAI:    "true",
	}
	if creds.SystemID != "" {
		headers[providers.ZedSystemIDHeader] = creds.SystemID
	}
	for k, v := range req.Config.StaticHeaders {
		headers[k] = v
	}
	resp, err := proxy.DoRequest(req.Ctx, req.Client, http.MethodPost, origin+providers.ZedCompletionsPath, headers, envelope)
	if err != nil {
		return nil, fmt.Errorf("zed: completion request: %w", err)
	}
	return resp, nil
}

// zedNeedsTokenRefresh mirrors upstream shouldRefreshZedLlmToken: the cloud
// can mark an LLM token expired/outdated via response headers, which means a
// fresh token must be minted and the completion replayed.
func zedNeedsTokenRefresh(err error) bool {
	var upstreamErr *proxy.UpstreamError
	if !errors.As(err, &upstreamErr) {
		return false
	}
	return upstreamErr.StatusCode == http.StatusUnauthorized ||
		upstreamErr.Header.Get(zedHeaderExpiredToken) != "" ||
		upstreamErr.Header.Get(zedHeaderOutdatedToken) != ""
}

// zedTTFTReader stamps the time-to-first-token metric on the first successful
// read of the upstream stream.
type zedTTFTReader struct {
	inner io.Reader
	ttft  *int64
	start time.Time
	done  bool
}

func (r *zedTTFTReader) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	if n > 0 && !r.done {
		r.done = true
		if *r.ttft == 0 {
			*r.ttft = time.Since(r.start).Milliseconds()
		}
	}
	return n, err
}
