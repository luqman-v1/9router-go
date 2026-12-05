package providers

import (
	"net/http"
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
func StrictReasoningRemoving(provider string) bool {
	switch provider {
	case "groq", "mistral", "cerebras":
		return true
	}
	return false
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
