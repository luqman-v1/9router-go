package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// OpenCode Zen serves three endpoints off one key
// (open-sse/providers/registry/opencode-zen.js transports[]):
//
//	/zen/v1/chat/completions  Chat Completions
//	/zen/v1/messages          Claude Messages
//	/zen/v1/responses         OpenAI Responses
//
// Upstream picks the endpoint from the model's declared formats rather than the
// client's: a model that only speaks one lane is translated into that lane from
// whichever format the client used. This file is the Go form of that decision
// (open-sse/handlers/chatCore.js resolveTransport + modelTargetFormat, then
// open-sse/executors/opencode-zen.js).

const (
	zenMessagesPath  = "/messages"
	zenResponsesPath = "/responses"
)

// zenBaseURL resolves the API prefix of the request's base URL: the registry
// default or a connection override. Free-tier models answer behind the keyless
// v2 inference gate (keyed /zen/v1 requests for them 403), so the prefix follows
// the model and the lane: the v2 gate only serves the OpenAI-compatible surface,
// so the messages lane keeps the legacy prefix (see zenFreePrefix).
//
// A relayed connection needs no branch here. The relay moves the dial, not the
// URL: cfg.BaseURL is the real opencode.ai endpoint either way, and the lane
// path this returns is what the transport names in x-relay-path.
func zenBaseURL(cfg *providers.ProviderConfig, cleanModel, lanePath string) string {
	if cfg == nil {
		return ""
	}
	if isOpencodeFreeModel(cleanModel) {
		if lanePath == zenMessagesPath {
			return opencodeMessagesInferenceBase(cfg.BaseURL)
		}
		return opencodeInferenceBase(cfg.BaseURL)
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	base = strings.TrimSuffix(base, "/chat/completions")
	return strings.TrimSuffix(base, "/messages")
}

// isRelayConfig reports whether an edge relay fronts this connection. The relay
// travels with the client, so the only thing an executor still needs to know is
// whether to stand aside: opencode's stealth TLS client owns the socket and
// would bypass the relay entirely.
func isRelayConfig(cfg *providers.ProviderConfig) bool {
	return cfg != nil && cfg.RelayURL != ""
}

// ServesMessagesEndpoint reports whether a provider answers a model on a
// Claude Messages endpoint, so a /v1/messages client can be forwarded in its own
// format instead of being translated to OpenAI first.
func ServesMessagesEndpoint(provider, model string) bool {
	formats, declared := providers.GetModelFormats(provider, model)
	if !declared {
		return false
	}
	switch provider {
	case "commandcode-goat", "cmc-goat":
		// Command Code's /models feed declares supported_endpoints per model and
		// ForwardCommandcodeGoat routes every FormatClaude-capable model to /messages.
		return formats.SupportsFormat(providers.FormatClaude)
	default:
		return formats.TargetFormat == providers.FormatClaude
	}
}

// zenTargetFormat reports which of the three lanes a request must travel on.
func zenTargetFormat(ctx context.Context, model string) string {
	formats, declared := providers.GetModelFormats("opencode-zen", model)
	if !declared {
		return providers.FormatOpenAI
	}
	// A client that already speaks a lane the model serves is forwarded as-is;
	// upstream prefers that match over the model-level target format.
	if formats.SupportsFormat(clientFormatFor(ctx)) {
		return clientFormatFor(ctx)
	}
	return formats.TargetFormat
}

// clientFormatFor reports the wire format the caller is speaking. A /v1/messages
// caller is already Claude-shaped by the time it reaches an executor — the
// handler converts it to OpenAI for providers that do not speak Claude upstream
// — so the conversation endpoint only needs the Chat/Responses distinction.
func clientFormatFor(ctx context.Context) string {
	if translator.IsResponsesClient(ctx) {
		return providers.FormatOpenAIResponses
	}
	return providers.FormatOpenAI
}

// zenRequestMode reports whether a Claude-native request may stay in Messages
// form instead of being converted to OpenAI, and which wire format the body is
// currently in. A /v1/messages body is converted away from Claude format only
// for providers without a Messages endpoint, so a model routed to that
// endpoint must keep the client's own format end to end.
func zenRequestMode(req *Request, model string) (claudeNative bool, sourceFormat string) {
	ctx := reqCtx(req)
	clientFormat := clientFormatFor(ctx)
	if !req.ClaudeClient {
		return false, clientFormat
	}
	// A Responses caller is never Claude-native, even when the model is
	// answered from /messages: its body still has to be converted.
	if clientFormat == providers.FormatOpenAIResponses {
		return false, clientFormat
	}
	if zenTargetFormat(ctx, model) == providers.FormatClaude {
		return true, providers.FormatClaude
	}
	return false, clientFormat
}

// ForwardOpencodeZen handles requests for opencode-zen, the pay-as-you-go lane
// that shares its catalog with the free tier.
func ForwardOpencodeZen(w http.ResponseWriter, req *Request) error {
	var reqObj struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &reqObj)
	cleanModel := stripOpenCodePrefix(reqObj.Model, "opencode-zen", "ocz")

	claudeNative, sourceFormat := zenRequestMode(req, cleanModel)
	switch zenTargetFormat(reqCtx(req), cleanModel) {
	case providers.FormatClaude:
		return forwardZenMessages(w, req, cleanModel, claudeNative, sourceFormat)
	case providers.FormatOpenAIResponses:
		return forwardZenResponses(w, req, cleanModel, sourceFormat)
	default:
		return forwardZenChat(w, req, cleanModel, sourceFormat)
	}
}

// zenChatLaneBody converts a Responses payload for a model the /responses lane
// does not serve. Without it the Messages and Chat endpoints reject the
// unknown "input" key.
//
// A fail-closed allowed_tools filter is a client error, not an upstream fault:
// it is mapped to a 400 *proxy.UpstreamError so the lane's forwarder-error path
// surfaces 4xx instead of the generic 502. Every other conversion failure keeps
// its own error and stays a 502.
func zenChatLaneBody(body []byte) ([]byte, error) {
	converted, err := translator.ResponsesToChatRequest(body)
	if err != nil {
		if errors.Is(err, translator.ErrInvalidToolChoice) || errors.Is(err, translator.ErrMissingMessageRole) {
			return nil, &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: []byte(err.Error()), Local: true}
		}
		return nil, err
	}
	return converted.Body, nil
}

// zenShapedBody applies the tool-name shaping the request's destination gate
// expects, and returns the shaped body with the rename map the response side
// needs to restore the caller's spelling.
//
// The shaper must follow the gate the request lands on, not the lane it arrived
// from: a free id travels to the keyless /inference gate whichever lane carried
// it, and that gate wants the genuine CLI 2.x read/shell definitions. Shaping a
// free request with the legacy quartet — the /zen/v1 fingerprint — sends a body
// the inference gate refuses, which is what the messages lane used to do.
func zenShapedBody(body []byte, cleanModel string, free bool) ([]byte, map[string]string) {
	if free {
		return shapeOpenCodeFreeBody(body, false, cleanModel)
	}
	return translator.ConcealFingerprintTools(body)
}

func reqCtx(req *Request) context.Context {
	if req.Ctx != nil {
		return req.Ctx
	}
	return context.Background()
}

// stripOpenCodePrefix removes the provider prefix a caller may have typed
// ("ocz/muse-spark-1.3") plus the thinking suffix, leaving the bare model id
// upstream receives.
func stripOpenCodePrefix(model string, prefixes ...string) string {
	clean := model
	for _, p := range prefixes {
		clean = strings.TrimPrefix(clean, p+"/")
	}
	for _, p := range []string{"opencode-go/", "opencode-zen/", "opencode/", "ocg/", "ocz/", "oc/"} {
		clean = strings.TrimPrefix(clean, p)
	}
	if parenIdx := strings.IndexByte(clean, '('); parenIdx != -1 {
		clean = clean[:parenIdx]
	}
	return strings.TrimSpace(clean)
}

// zenHeaders builds the fingerprint headers the free-tier gate expects, keeping
// the caller's key rather than the public placeholder
// (open-sse/executors/opencode-zen.js buildHeaders).
//
// A relay header set (x-relay-target / x-relay-path) is carried over verbatim:
// BuildEdgeRelayHeaders stamps those when an edge pool fronts a provider, and
// the relay answers 400 "Missing x-relay-target header" without them.
func zenHeaders(cfg *providers.ProviderConfig, session string, stream bool, free bool) map[string]string {
	headers := proxy.BuildOpenCodeHeaders(nil, session, stream)
	if !free {
		// The keyed lane keeps the v1 identity: upstream leaves opencode-zen
		// on opencode/1.19.4 + desktop while only the keyless free executor
		// moves to v2. Free-tier models keep the v2 cli identity above, which
		// is what the inference gate expects alongside Bearer public.
		headers["x-opencode-client"] = "desktop"
		headers["User-Agent"] = proxy.DefaultOpenCodeV1UA
		// Drop the public credential BuildOpenCodeHeaders seeds. This map is
		// assigned to cfg.StaticHeaders, and proxy.Forward applies StaticHeaders
		// *after* setting Authorization: Bearer <apiKey> — so leaving the
		// placeholder here overwrote the caller's key with "Bearer public" on
		// every paid zen request. The free lane keeps it deliberately: the
		// inference gate answers only the public credential.
		delete(headers, "Authorization")
	}
	for k, v := range cfg.StaticHeaders {
		switch strings.ToLower(k) {
		case "x-relay-target", "x-relay-path", "x-opencode-project":
			headers[k] = v
		case "x-opencode-client":
			// Paid lane only: a connection may override the desktop default.
			// Free-tier models always travel as the cli identity the gate
			// expects, never as the connection's desktop default.
			if !free && v != "" {
				headers[k] = v
			}
		}
	}
	return headers
}

// A free id on the messages lane keeps the legacy /inference/v1 prefix (see
// opencodeMessagesInferenceBase). Measured 2026-11-18: both
// /inference/v1/messages and /inference/anthropic/v1/messages?beta=true route
// — each answers 429 FreeUsageLimitError, while a bogus path under the same
// origin answers 404/405 — so the /anthropic route exists and is a candidate.
// It is NOT adopted here because neither path could be driven to a 200 from the
// probe egress: its free allowance was spent. Switching a working lane on
// route-existence alone would trade a known-good path for an unverified one.
// Revisit with a clean egress; the reference sends
// anthropic-beta: interleaved-thinking-2025-05-14 alongside that route.

func zenAuthHeaders(apiKey string) map[string]string {
	return map[string]string{"x-api-key": apiKey}
}

// normalizeZenResponsesBody applies the Responses-lane requirements: the output
// cap is max_output_tokens, reasoning is an object, the request is streamed and
// not stored, and prior-turn reasoning items are dropped because their
// encrypted_content cannot be validated across rotated accounts
// (open-sse/executors/opencode-zen.js transformRequest + sanitizeResponsesItems).
func normalizeZenResponsesBody(body []byte, cleanModel string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body, nil
	}
	if out, ok := m["max_output_tokens"]; !ok || out == nil {
		if v := firstNonNil(m["max_completion_tokens"], m["max_tokens"]); v != nil {
			m["max_output_tokens"] = v
		}
	}
	delete(m, "max_tokens")
	delete(m, "max_completion_tokens")

	applyZenResponsesReasoning(m)

	if inList, ok := m["input"].([]any); ok {
		clean := make([]any, 0, len(inList))
		for _, item := range inList {
			itemMap, ok := item.(map[string]any)
			if !ok {
				clean = append(clean, item)
				continue
			}
			if itemMap["type"] == "reasoning" {
				continue
			}
			delete(itemMap, "encrypted_content")
			delete(itemMap, "reasoning_encrypted_content")
			clean = append(clean, itemMap)
		}
		m["input"] = clean
	}

	// A model that rejects forced pins (declared forcedToolChoice:false)
	// answers any non-"auto" choice here with a hard 4xx (upstream PR #4062
	// shape); normalize every other choice to "auto" for those models only.
	// The decision is the model's capability declaration, never its name.
	if !providers.GetCapabilitiesForModel("opencode-zen", cleanModel).CanForceToolChoice() {
		if tc, ok := m["tool_choice"]; ok && tc != nil {
			if s, isStr := tc.(string); !isStr || s != "auto" {
				m["tool_choice"] = "auto"
			}
		}
	}

	m["stream"] = true
	m["store"] = false
	// Deterministic marshaling keeps the serialized request prefix stable
	// across the turns of a session, which prefix-caching upstreams
	// (deepseek) require.
	return marshalStable(m)
}

// applyZenResponsesReasoning folds a Chat-shaped reasoning_effort into the
// Responses wire format, which nests effort under reasoning:{effort,summary}
// and rejects a top-level reasoning_effort outright (strict upstreams answer
// "unknown parameter `reasoning_effort`"). An explicit "none" has no nested
// equivalent and is expressed upstream by removing reasoning entirely — sending
// effort "none" instead asks a model to think at the lowest level rather than
// to not think, which is a different (and billable) request. Parity with the
// openai-responses branch of applyFormat in
// open-sse/translator/concerns/thinkingUnified.js.
func applyZenResponsesReasoning(m map[string]any) {
	effort, ok := m["reasoning_effort"].(string)
	if !ok {
		if existing, isMap := m["reasoning"].(map[string]any); isMap && existing["summary"] == nil {
			existing["summary"] = "auto"
		}
		return
	}
	delete(m, "reasoning_effort")
	if strings.EqualFold(strings.TrimSpace(effort), "none") {
		delete(m, "reasoning")
		return
	}
	if effort == "" {
		return
	}
	reasoning, isMap := m["reasoning"].(map[string]any)
	if !isMap {
		reasoning = map[string]any{}
	}
	reasoning["effort"] = effort
	if reasoning["summary"] == nil {
		reasoning["summary"] = "auto"
	}
	m["reasoning"] = reasoning
}

// withJSONFields merges top-level fields into a JSON object body, leaving it
// untouched when it does not parse.
func withJSONFields(body []byte, fields map[string]any) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	for k, v := range fields {
		if v == "" {
			continue
		}
		m[k] = v
	}
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}

func copyHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mergeToolNameMaps(base, extra map[string]string) map[string]string {
	if len(extra) == 0 {
		return base
	}
	merged := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	return merged
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// upstreamStatusError converts a non-200 upstream reply into a typed error so
// the caller sees the real status and body for failover decisions.
func upstreamStatusError(resp *http.Response) error {
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
	return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header}
}
