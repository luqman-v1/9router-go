package headroom

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

// DefaultTimeoutMs is the default timeout in milliseconds for compression requests,
// matching the default HeadroomTimeoutMs from settings.
const DefaultTimeoutMs = 3000

// The two compression engines. The built-in one is the default because it needs
// nothing installed; the external one exists for operators who want the Python
// proxy's semantic compression.
const (
	// EngineBuiltin compresses in-process.
	EngineBuiltin = "builtin"
	// EngineExternal posts to the configured proxy URL.
	EngineExternal = "external"
)

// NormalizeEngine resolves the operator's engine choice.
//
// Anything unrecognized, including the empty string an existing settings row
// carries, resolves to the built-in engine: a typo must not silently select a
// proxy that is not running, and a fresh install must compress without one.
func NormalizeEngine(engine string) string {
	switch engine {
	case EngineExternal:
		return EngineExternal
	default:
		return EngineBuiltin
	}
}

// HeadroomClient handles in-flight request compression via the Headroom proxy.
type HeadroomClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	// builtin is the in-process engine. It is always present; useBuiltin decides
	// whether Compress consults it instead of the external proxy.
	builtin *BuiltinEngine
	// useBuiltin is decided once at construction, from settings the operator
	// controls, not per request.
	useBuiltin bool
}

// NewClient creates a new HeadroomClient. If httpClient is nil, a client
// configured with proxy.NewSafeTransport is used.
//
// engine selects which engine Compress consults: EngineBuiltin (the default for
// an empty or unknown value) runs in-process, EngineExternal posts to baseURL.
func NewClient(baseURL string, apiKey string, httpClient *http.Client) *HeadroomClient {
	return NewClientWithEngine(baseURL, apiKey, httpClient, EngineBuiltin)
}

// NewClientWithEngine is NewClient with the engine chosen by the caller.
//
// The engine is passed rather than inferred from the URL, because "a URL is
// configured" and "the operator wants the external proxy" are different facts:
// the default URL is present in every settings row, so inferring from it would
// send every request to a proxy that is not installed.
func NewClientWithEngine(baseURL string, apiKey string, httpClient *http.Client, engine string) *HeadroomClient {
	if httpClient == nil {
		httpClient = &http.Client{
			Transport: proxy.NewSafeTransport(),
		}
	}
	baseURL = strings.TrimSpace(baseURL)
	c := &HeadroomClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: httpClient,
		builtin:    NewBuiltinEngine(),
	}
	// EngineExternal with no URL to reach has no engine at all, and a client
	// that fails every request is worse than one that compresses: the operator
	// asked for compression and the URL is simply not filled in yet. Falling
	// back to the built-in engine keeps the switch meaningful and the setting
	// recoverable.
	c.useBuiltin = NormalizeEngine(engine) != EngineExternal || baseURL == ""
	return c
}

// NewHeadroomClient is an alias for NewClient.
func NewHeadroomClient(baseURL string, apiKey string, httpClient *http.Client) *HeadroomClient {
	return NewClient(baseURL, apiKey, httpClient)
}

// Compress performs in-flight request compression.
//
// The engine is exclusive, not a fallback chain: the built-in engine runs when
// it is selected, and the external proxy runs when it is selected. Which one
// applies is decided once from the engine setting, so an operator who picked
// the external proxy gets exactly that proxy and an operator who picked the
// built-in engine never posts to a URL that may not exist.
//
// Either way the result passes the same guards: structural integrity (message
// count, role order, tool call IDs, function signatures, thinking blocks,
// images), no CCR markers or hashes, and a byte-gain check so a compressor that
// reports savings it did not deliver cannot talk the gateway into committing
// them. Every failure fails open while respecting downstream context
// cancellation (G03).
func (c *HeadroomClient) Compress(ctx context.Context, body []byte, model string, timeoutMs int) ([]byte, bool, error) {
	// Downstream cancellation stops dispatch immediately (G03)
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}

	if len(body) == 0 {
		return body, false, nil
	}

	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		return body, false, nil // fail-open
	}

	rawMessages, ok := reqMap["messages"].([]any)
	if !ok || len(rawMessages) == 0 {
		return c.compressNativeToolOutputs(ctx, reqMap, model, timeoutMs, body)
	}

	// A body carrying an error result or a tool the compressor was never cleared
	// for is not compressed at all. Checked here, before any network call, so the
	// proxy never reads content the gateway decided is not its to shorten.
	if unsafeForCompression(reqMap) {
		return body, false, nil
	}

	if model == "" {
		if m, ok := reqMap["model"].(string); ok {
			model = m
		}
	}

	if c.useBuiltin {
		if next, did := c.compressBuiltin(ctx, rawMessages, reqMap, body); did {
			return next, true, nil
		}
		return body, false, nil
	}
	respMsgs, savedTokens, ok := c.callCompress(ctx, rawMessages, model, timeoutMs)
	if !ok {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return body, false, nil
	}

	reqMap["messages"] = respMsgs
	newBody, err := json.Marshal(reqMap)
	if err != nil {
		return body, false, nil
	}

	// Byte-gain guard: a result that is not meaningfully smaller is not worth the
	// risk of a lossy round trip. The proxy reports its own token counts, but
	// this compares the bytes actually about to be sent, so a proxy that reports
	// phantom savings cannot talk the gateway into committing them.
	//
	// Upstream db81a8c9 (#4855): check both messageBytes and bodyBytes so that
	// large unchanged tool schemas dominating the outbound body do not cause
	// false phantom-savings rejections when messages shrank meaningfully.
	rawMsgBytes, _ := json.Marshal(rawMessages)
	compMsgBytes, _ := json.Marshal(respMsgs)
	diag := &HeadroomDiagnostics{
		Before: HeadroomSizes{
			BodyBytes:    len(body),
			MessageBytes: len(rawMsgBytes),
		},
		After: HeadroomSizes{
			BodyBytes:    len(newBody),
			MessageBytes: len(compMsgBytes),
		},
	}
	stats := &HeadroomStats{TokensSaved: savedTokens}

	if IsHeadroomPhantomSavings(stats, diag) {
		log.Warn("headroom", FormatHeadroomPhantomWarning(diag))
	}

	// Byte-gain guard: a result that is not meaningfully smaller is not worth the
	// risk of a lossy round trip. The proxy reports its own token counts, but
	// this compares the bytes actually about to be sent, so a proxy that reports
	// phantom savings cannot talk the gateway into committing them.
	if len(newBody) >= len(body)*95/100 {
		return body, false, nil
	}

	return newBody, true, nil
}

// callCompress posts one message list to the /v1/compress endpoint and returns
// the proxy's messages when the response passes every guard: no skipped
// compression, no CCR hashes, positive reported savings, and the
// permitted-region diff validation. ok=false means the caller fails open.
func (c *HeadroomClient) callCompress(ctx context.Context, messages []any, model string, timeoutMs int) ([]any, int, bool) {
	compressReq := map[string]any{
		"messages": messages,
		"model":    model,
		"config": map[string]any{
			"mode": "lossy_inline",
		},
	}

	payloadBytes, err := json.Marshal(compressReq)
	if err != nil {
		return nil, 0, false
	}

	if timeoutMs <= 0 {
		timeoutMs = DefaultTimeoutMs
	}
	endpoint := c.baseURL + "/v1/compress"

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	if IsLoopbackHeadroomUrl(c.baseURL) {
		reqCtx = proxy.WithAllowLoopback(reqCtx)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, 0, false
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	// Upstream Headroom v0.44.0 uses x-headroom-session-id to isolate prefix
	// cache trackers across parallel Claude Code subagent lineages (#2085).
	if sessID := handlerutil.GetSessionID(ctx); sessID != "" {
		httpReq.Header.Set("x-headroom-session-id", sessID)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, 0, false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, 0, false
	}

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, false
	}

	// Deep byte scan: CCR markers are strictly forbidden
	if bytes.Contains(respBytes, []byte("<<ccr:")) {
		return nil, 0, false
	}

	type compressResponse struct {
		Messages           []any    `json:"messages"`
		TokensBefore       any      `json:"tokens_before,omitempty"`
		TokensAfter        any      `json:"tokens_after,omitempty"`
		TokensSaved        any      `json:"tokens_saved,omitempty"`
		CompressionSkipped bool     `json:"compression_skipped,omitempty"`
		SkipReason         string   `json:"skip_reason,omitempty"`
		CcrHashes          []string `json:"ccr_hashes,omitempty"`
	}

	var compResp compressResponse
	if err := json.Unmarshal(respBytes, &compResp); err != nil {
		return nil, 0, false
	}

	if compResp.CompressionSkipped {
		return nil, 0, false
	}

	if len(compResp.CcrHashes) > 0 {
		return nil, 0, false
	}

	if compResp.TokensSaved != nil {
		if saved, ok := toFloat64(compResp.TokensSaved); ok && saved <= 0 {
			return nil, 0, false
		}
	}

	if len(compResp.Messages) == 0 {
		return nil, 0, false
	}

	// Permitted-region diff validation
	if !validateMessagesPreserved(messages, compResp.Messages) {
		return nil, 0, false
	}

	savedTokens := 0
	if compResp.TokensSaved != nil {
		if s, ok := toFloat64(compResp.TokensSaved); ok {
			savedTokens = int(s)
		}
	}
	return compResp.Messages, savedTokens, true
}
