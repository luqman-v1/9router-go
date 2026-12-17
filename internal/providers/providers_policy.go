package providers

import (
	json "encoding/json/v2"
	"net/http"
	"strings"
	"time"
)

// RetryableStatusCodes are HTTP status codes that trigger account fallback.
var RetryableStatusCodes = map[int]bool{
	http.StatusUnauthorized:       true, // 401
	http.StatusPaymentRequired:    true, // 402 (insufficient funds on paid models)
	http.StatusForbidden:          true, // 403 (Gemini/antigravity daily-quota errors can come as 403)
	http.StatusTooManyRequests:    true, // 429
	http.StatusBadGateway:         true, // 502
	http.StatusServiceUnavailable: true, // 503
	http.StatusGatewayTimeout:     true, // 504
}

// FallbackTriggerSet resolves one combo's effective fallback trigger set
// (issue #2690, Portkey's per-target on_status_codes). The combo's stored
// override is a full replacement: the listed codes are the whole trigger set
// for that combo's member walk, widening or narrowing the global map. An
// empty, absent or unparseable override falls back to the global
// RetryableStatusCodes map, so every combo written before the feature keeps
// today's behaviour. This only moves the status-code trigger set — typed
// error classification (internal/errclass) stays authoritative outside it,
// and the same-credential retry contract (internal/proxy/retry.go) never
// consults this set.
func FallbackTriggerSet(overrideJSON string) map[int]bool {
	trimmed := strings.TrimSpace(overrideJSON)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return RetryableStatusCodes
	}
	var codes []int
	if err := json.Unmarshal([]byte(trimmed), &codes); err != nil || len(codes) == 0 {
		return RetryableStatusCodes
	}
	set := make(map[int]bool, len(codes))
	for _, code := range codes {
		set[code] = true
	}
	return set
}

// RetryModelScopedError reports whether a failure outside
// RetryableStatusCodes still carries a model-scoped verdict that the caller
// must act on: lock this provider/model pair and leave the credential alone.
// NVIDIA NIM answers 400 "degraded" for an unhealthy cluster behind one model
// (upstream decolua@2275bc0d) — a 400 is otherwise request-scoped, so without
// this the degraded model is re-dialled on every request and the account is
// never told the cluster is sick. Keyed off the rule table, not off a
// provider literal, so any provider-scoped modelScoped rule gets the same
// handling.
func RetryModelScopedError(statusCode int, errorText, provider string) bool {
	return ClassifyErrorForProvider(statusCode, errorText, 0, provider).ModelScoped
}

// PreservesCacheControl reports whether a provider keeps the cache_control
// markers on its content blocks (upstream's quirks.preserveCacheControl).
func PreservesCacheControl(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.PreserveCacheControl
	}
	return false
}

// StrictReasoningRemoving reports whether a provider rejects unknown
// assistant-message reasoning fields echoed on history (upstream
// paramSupport dropMessageFields): groq, mistral, and cerebras answer 400
// or 422 on reasoning_content/reasoning/reasoning_details replayed by
// reasoning clients (e.g. Hermes).
//
// AMD's Radeon Cloud chat-completions endpoint answers 400 to the same echo
// class, and its error names the rejected parameter, so a replaying client
// gets a hard failure rather than a silently ignored field (#2116). Its node
// is operator-named — openai-compatible-chat-<suffix> — so the family is
// matched by prefix rather than one exact id.
func StrictReasoningRemoving(provider string) bool {
	switch provider {
	case "groq", "mistral", "cerebras":
		return true
	}
	return strings.HasPrefix(provider, "openai-compatible-chat-amd")
}

// BindsConversations reports whether a provider ties a conversation to the
// account that opened it, so routing must not move a live conversation to a
// different connection.
func BindsConversations(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.BindsConversations
	}
	return false
}

// IsLocalByDesign reports whether a provider's official upstream is intended
// to run locally on loopback (e.g. ollama-local on localhost:11434).
func IsLocalByDesign(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.LocalByDesign
	}
	return false
}

// ResolveStallTimeout returns the stall timeout for this provider config.
// If c != nil && c.StallTimeoutMs > 0, returns time.Duration(c.StallTimeoutMs) * time.Millisecond.
// Otherwise returns defaultTimeout.
func (c *ProviderConfig) ResolveStallTimeout(defaultTimeout time.Duration) time.Duration {
	if c != nil && c.StallTimeoutMs > 0 {
		return time.Duration(c.StallTimeoutMs) * time.Millisecond
	}
	return defaultTimeout
}
