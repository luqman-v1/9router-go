package chat

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"9router/proxy/internal/errclass"
	"9router/proxy/internal/providers"
)

func (h *ChatHandler) resilienceAdmit(ctx context.Context, provider string, cfg *providers.ProviderConfig) (func(), bool) {
	if h.Resilience == nil {
		return func() {}, true
	}
	account := resilienceAccountKey(cfg, h.apiKeyForResilience(cfg))
	proxy := resilienceProxyKey(cfg)
	release, ok := h.Resilience.Reserve(ctx, providers.ResolveAlias(provider), account, proxy)
	if !ok {
		return nil, false
	}
	return release, true
}

func (h *ChatHandler) resilienceReport(provider string, cfg *providers.ProviderConfig, status int) {
	h.resilienceReportWithRetryAfter(provider, cfg, status, "")
}

// resilienceReportWithRetryAfter is resilienceReport with the upstream's
// Retry-After value, which only the 429 path reads. Callers that have the
// response's header hand pass it here; the bare form is the header-less case.
func (h *ChatHandler) resilienceReportWithRetryAfter(provider string, cfg *providers.ProviderConfig, status int, retryAfter string) {
	if h.Resilience == nil {
		return
	}
	if status == http.StatusTooManyRequests {
		// A 429 throttles THIS account, so hold its gate instead of charging
		// the provider breaker: queued and future requests for the account
		// wait out the upstream's own hint rather than piling onto it. The
		// wait is clamped to the shared Retry-After ceiling; a header that
		// names no usable wait falls back to a short default so the account
		// is not held open-endedly.
		wait := 30 * time.Second
		if d, ok := parseRetryAfterHeader(retryAfter); ok {
			wait = errclass.CapRetryAfter(d)
		}
		h.Resilience.BlockAccount(providers.ResolveAlias(provider),
			resilienceAccountKey(cfg, h.apiKeyForResilience(cfg)), resilienceProxyKey(cfg), wait)
		return
	}
	if status == 0 {
		// No response was produced: a dial failure, a reset connection, a
		// context that expired before headers. There is no status to classify,
		// and from the breaker's side the provider did not answer — which is
		// exactly what a 503 means. Counting it is what lets a provider that
		// stopped accepting connections be held back.
		h.Resilience.ReportFailure(providers.ResolveAlias(provider),
			resilienceAccountKey(cfg, h.apiKeyForResilience(cfg)), resilienceProxyKey(cfg), nil, 0)
		return
	}
	if !resilienceIsProviderFailure(status) {
		// Not a provider failure: the breaker is neither charged nor cleared.
		// A 2xx still counts as success, which is what lets a provider recover.
		if status >= 200 && status < 300 {
			h.Resilience.ReportSuccess(providers.ResolveAlias(provider),
				resilienceAccountKey(cfg, h.apiKeyForResilience(cfg)), resilienceProxyKey(cfg), nil)
		}
		return
	}
	h.Resilience.ReportFailure(providers.ResolveAlias(provider),
		resilienceAccountKey(cfg, h.apiKeyForResilience(cfg)), resilienceProxyKey(cfg), nil, status)
}

func resilienceIsProviderFailure(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout, 520, 524:
		return true
	default:
		return false
	}
}

func (h *ChatHandler) apiKeyForResilience(cfg *providers.ProviderConfig) string {
	if cfg == nil {
		return ""
	}
	if cfg.DefaultAPIKey != "" {
		return cfg.DefaultAPIKey
	}
	return ""
}

func resilienceAccountKey(cfg *providers.ProviderConfig, apiKey string) string {
	if apiKey == "" {
		// No credential to distinguish accounts by: key on the endpoint so at
		// least separate compatible nodes do not share a gate.
		return "host:" + resilienceHost(cfg)
	}
	mac := hmac.New(sha256.New, resilienceHashKey())
	_, _ = mac.Write([]byte(apiKey))
	return "key:" + hex.EncodeToString(mac.Sum(nil)[:8])
}

// resilienceProxyKey returns the proxy component of the semaphore key.
//
// The config's ProxyPoolID field is the production channel: getProviderConfig
// stamps the pool the connection routed through (internal/handlers/chat
// connections.go). A HeaderOverrides entry is still honoured so a config built
// any other way keeps working, but it is not what the request path writes —
// that map is forwarded upstream, so it must never carry an internal key.
//
// Absent both, the traffic is direct, and all direct traffic for the provider
// shares one gate.
func resilienceProxyKey(cfg *providers.ProviderConfig) string {
	if cfg == nil {
		return "direct"
	}
	if cfg.ProxyPoolID != "" {
		return cfg.ProxyPoolID
	}
	if cfg.HeaderOverrides != nil {
		for _, k := range []string{"x-9router-proxy-pool", "X-9Router-Proxy-Pool"} {
			if v, ok := cfg.HeaderOverrides[k]; ok && v != "" {
				return v
			}
		}
	}
	return "direct"
}

// resilienceHashKey is a process-local HMAC key for the resilience account
// key: the gate state lives only in this process, so the key resets with it.
var resilienceHashKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
})

func resilienceHost(cfg *providers.ProviderConfig) string {
	if cfg == nil || cfg.BaseURL == "" {
		return "unknown"
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" {
		return cfg.BaseURL
	}
	return u.Host
}

// releaseOnCloseBody releases the admission slot when the wrapped upstream
// body closes, so a reopened stream holds its slot exactly as long as the
// body it re-dialed (#2936). release is idempotent — Acquire's contract — so
// a give-up path closing the body is safe.
type releaseOnCloseBody struct {
	io.ReadCloser
	release func()
}

func (b releaseOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// recordReopenAttempt appends a transparent stream-recovery re-dial to the
// request's fallback attempt log, so the extra upstream request is visible
// next to the dial it recovered (#2936). No recorder on the context no-ops.
func recordReopenAttempt(ctx context.Context, provider string, body []byte, resp *http.Response, err error, latency time.Duration) {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	RecordAttemptFromContext(ctx, "", "", provider, wireModelFromBody(body), status, err, latency.Milliseconds())
}
