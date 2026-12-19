package handlerutil

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/constants"
)

// deterministicJSON makes Go maps serialize with their keys in sorted order, so
// the same data always produces byte-identical JSON. Without it, encoding/json/v2
// marshals maps in the runtime's randomized iteration order, which makes list
// order shift between requests (e.g. the dashboard models list on every refresh).
var deterministicJSON = json.Deterministic(true)

// errorTypes maps HTTP status codes to OpenAI-compatible error types and codes.
var errorTypes = map[int]struct {
	errType string
	errCode string
}{
	http.StatusBadRequest:            {errType: "invalid_request_error", errCode: "bad_request"},
	http.StatusUnauthorized:          {errType: "authentication_error", errCode: "invalid_api_key"},
	http.StatusPaymentRequired:       {errType: "billing_error", errCode: "payment_required"},
	http.StatusForbidden:             {errType: "permission_error", errCode: "insufficient_quota"},
	http.StatusNotFound:              {errType: "invalid_request_error", errCode: "model_not_found"},
	http.StatusMethodNotAllowed:      {errType: "invalid_request_error", errCode: "method_not_allowed"},
	http.StatusNotAcceptable:         {errType: "invalid_request_error", errCode: "model_not_supported"},
	http.StatusTooManyRequests:       {errType: "rate_limit_error", errCode: "rate_limit_exceeded"},
	http.StatusRequestEntityTooLarge: {errType: "invalid_request_error", errCode: "payload_too_large"},
	http.StatusInternalServerError:   {errType: "server_error", errCode: "internal_server_error"},
	http.StatusBadGateway:            {errType: "server_error", errCode: "bad_gateway"},
	http.StatusServiceUnavailable:    {errType: "server_error", errCode: "service_unavailable"},
	http.StatusGatewayTimeout:        {errType: "server_error", errCode: "gateway_timeout"},
}

// WriteJSONError writes a standardized JSON error response with status-code-aware
// error types matching OpenAI API conventions.
func WriteJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)

	errType := "invalid_request_error"
	errCode := fmt.Sprintf("%d", status)
	if t, ok := errorTypes[status]; ok {
		errType = t.errType
		errCode = t.errCode
	}

	errResp := map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    errCode,
		},
	}
	if err := json.MarshalWrite(w, errResp, deterministicJSON); err != nil {
		w.Write([]byte(`{"error":{"message":"internal error","type":"server_error","code":"internal_server_error"}}`))
	}
}

// WriteJSONErrorCode writes a standardized JSON error with an explicit code.
// WriteJSONError derives the code from the status, which is enough when one
// status means exactly one thing — but 502 covers "the upstream refused the
// connection" as well as "the upstream answered something we could not read",
// and a client (or a support conversation) needs to tell those apart. Callers
// that resolved a more precise code pass it here; the error *type* still comes
// from the status, so the shape of the envelope is unchanged.
func WriteJSONErrorCode(w http.ResponseWriter, status int, code, message string) {
	if code == "" {
		WriteJSONError(w, status, message)
		return
	}

	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)

	errType := "invalid_request_error"
	if t, ok := errorTypes[status]; ok {
		errType = t.errType
	}

	errResp := map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	}
	if err := json.MarshalWrite(w, errResp, deterministicJSON); err != nil {
		w.Write([]byte(`{"error":{"message":"internal error","type":"server_error","code":"internal_server_error"}}`))
	}
}

// WriteJSONErrorType writes a standardized JSON error with an explicit type and
// code.
//
// WriteJSONErrorCode covers the case where only the code needs to differ from
// the status default. A few errors are also a distinct type: an exhausted
// budget answers 429 like a rate limit, but a client has to be able to tell
// "you are sending too fast" from "your budget is spent" — only the second one
// is fixed by an operator, so the type is what a client branches on.
func WriteJSONErrorType(w http.ResponseWriter, status int, errType, code, message string) {
	if errType == "" || code == "" {
		WriteJSONError(w, status, message)
		return
	}

	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)

	errResp := map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	}
	if err := json.MarshalWrite(w, errResp, deterministicJSON); err != nil {
		// The header is already written, so this is the only way left to tell
		// the client something. A failed write leaves the client with a broken
		// body either way; there is nothing to retry and nowhere to report it.
		_, _ = w.Write([]byte(`{"error":{"message":"internal error","type":"server_error","code":"internal_server_error"}}`))
	}
}

// WriteJSON writes a JSON response directly to the ResponseWriter with zero intermediate byte buffering.
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)
	if err := json.MarshalWrite(w, data, deterministicJSON); err != nil {
		w.Write([]byte(`{"error":{"message":"internal error","type":"invalid_request_error","code":500}}`))
	}
}

// WriteJSONIndented writes a JSON response indented with two spaces — the shape
// the upstream dashboard's backup download produces with JSON.stringify(payload,
// null, 2). A handler that hands the body to the user as a file uses it so the
// saved backup stays human-readable.
func WriteJSONIndented(w http.ResponseWriter, status int, data any) {
	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)
	if err := json.MarshalWrite(w, data, deterministicJSON, jsontext.WithIndent("  ")); err != nil {
		w.Write([]byte(`{"error":{"message":"internal error","type":"invalid_request_error","code":500}}`))
	}
}

func WriteModelsList(w http.ResponseWriter, status int, meta any, modelsJSON []byte) {
	metaJSON, err := json.Marshal(meta, deterministicJSON)
	if err != nil {
		WriteJSONError(w, http.StatusInternalServerError, "failed to encode models")
		return
	}
	trimmed := bytes.TrimRight(metaJSON, " 	\r\n")
	if !bytes.HasSuffix(trimmed, []byte("}")) {
		WriteJSONError(w, http.StatusInternalServerError, "failed to encode models")
		return
	}
	w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	w.WriteHeader(status)
	trimmed = trimmed[:len(trimmed)-1]
	_, _ = w.Write(trimmed)
	_, _ = w.Write([]byte(`,"data":`))
	_, _ = w.Write(modelsJSON)
	_, _ = w.Write([]byte(`,"models":`))
	_, _ = w.Write(modelsJSON)
	_, _ = w.Write([]byte(`}`))
}

// UpdateModelInBody returns a copy of body with the "model" field set to modelName.
func UpdateModelInBody(body []byte, modelName string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return body
	}
	m["model"] = modelName
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// SetAuthHeader applies the provider's auth scheme to the request.
func SetAuthHeader(req *http.Request, apiKey, authHeader, authScheme string) {
	if authHeader == "" {
		authHeader = "Authorization"
	}
	switch authScheme {
	case "bearer":
		req.Header.Set(authHeader, "Bearer "+apiKey)
	case "raw":
		req.Header.Set(authHeader, apiKey)
	default:
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
}

// GetString safely extracts a string value from a map[string]any by key.
func GetString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// SessionHeaderKeys defines the client request header keys that carry session IDs in priority order.
var SessionHeaderKeys = []string{
	"commandcode-session-id",
	"x-claude-code-session-id",
	"x-session-id",
	"session-id",
	"session_id",
	"x-amp-thread-id",
	"x-opencode-session",
	"x-opencode-session-id",
	"x-session-affinity",
	"x-deepseek-harness-session-id",
	"agent-session-id",
}

// ExtractSessionID extracts the session identifier from incoming HTTP request headers.
func ExtractSessionID(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, key := range SessionHeaderKeys {
		if val := strings.TrimSpace(r.Header.Get(key)); val != "" {
			return val
		}
	}
	return ""
}

type sessionIDKey struct{}

// WithSessionID returns a context carrying the given session ID.
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionIDKey{}, sessionID)
}

// GetSessionID retrieves the session ID from the context if present.
func GetSessionID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if val, ok := ctx.Value(sessionIDKey{}).(string); ok {
		return val
	}
	return ""
}

// RunTagHeader is the client header carrying a per-run cost tag (#2712,
// OmniRoute's x-omniroute-session-id). It is a different dimension from the
// session id above: a run tag names one billable agent run (<lane>/<run-id>),
// so it is stored verbatim as usageHistory.sessionTag and never folded into
// the agent-session identity.
const RunTagHeader = "x-omniroute-session-id"

type runTagKey struct{}

// WithRunTag returns a context carrying the request's run tag.
func WithRunTag(ctx context.Context, runTag string) context.Context {
	if runTag == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, runTagKey{}, runTag)
}

// GetRunTag retrieves the request's run tag from the context if present.
func GetRunTag(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if val, ok := ctx.Value(runTagKey{}).(string); ok {
		return val
	}
	return ""
}

type clientBetaKey struct{}

// claudeClientFingerprintHeaders are the caller headers the Claude OAuth
// fingerprint reads: the detection pair (UA, X-App), the caller's beta list,
// and the per-request ids a native Claude Code client attaches.
var claudeClientFingerprintHeaders = []string{
	"User-Agent",
	"X-App",
	"Anthropic-Beta",
	"anthropic-beta",
	"x-client-request-id",
	"x-claude-code-agent-id",
	"x-claude-code-parent-agent-id",
}

type clientFingerprintKey struct{}

// WithClientFingerprintHeaders carries the caller headers the Claude OAuth
// fingerprint needs on the context: UA/X-App for Claude Code detection, the
// beta list, and the per-request ids. Only those headers are copied, so the
// request's full header map is never retained on the context.
func WithClientFingerprintHeaders(ctx context.Context, h http.Header) context.Context {
	if ctx == nil || len(h) == 0 {
		return ctx
	}
	copied := http.Header{}
	for _, name := range claudeClientFingerprintHeaders {
		if values, ok := h[http.CanonicalHeaderKey(name)]; ok {
			copied[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	if len(copied) == 0 {
		return ctx
	}
	return context.WithValue(ctx, clientFingerprintKey{}, copied)
}

// ClientFingerprintHeaders returns the caller headers saved by
// WithClientFingerprintHeaders, or nil. http.Header lookups are
// case-insensitive, so callers read them with Get.
func ClientFingerprintHeaders(ctx context.Context) http.Header {
	if ctx == nil {
		return nil
	}
	if h, ok := ctx.Value(clientFingerprintKey{}).(http.Header); ok {
		return h
	}
	return nil
}

// WithClientAnthropicBeta carries the caller's own anthropic-beta flags on the
// context. They have to be merged into the upstream request rather than dropped:
// a client asking for a beta the gateway does not list would otherwise fail
// without ever being told why. (Upstream mergeAnthropicBeta, v0.5.91.)
func WithClientAnthropicBeta(ctx context.Context, beta string) context.Context {
	if beta == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, clientBetaKey{}, beta)
}

// GetClientAnthropicBeta returns the caller's anthropic-beta flags, or "".
func GetClientAnthropicBeta(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if val, ok := ctx.Value(clientBetaKey{}).(string); ok {
		return val
	}
	return ""
}

type clientAnthropicVersionKey struct{}

// WithClientAnthropicVersion carries the caller's own anthropic-version header
// on the context, so a caller that pins a version keeps it instead of being
// rewritten to the registry default.
func WithClientAnthropicVersion(ctx context.Context, version string) context.Context {
	if version == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, clientAnthropicVersionKey{}, version)
}

// GetClientAnthropicVersion returns the caller's anthropic-version, or "".
func GetClientAnthropicVersion(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if val, ok := ctx.Value(clientAnthropicVersionKey{}).(string); ok {
		return val
	}
	return ""
}
