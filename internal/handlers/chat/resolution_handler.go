package chat

import (
	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/promptcache"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/proxy/oauth"
	"9router/proxy/internal/resilience"
	"net/http"
	"time"

	"9router/proxy/internal/semanticcache"
)

// NewChatHandler creates a ChatHandler with the given repository and a streaming-capable HTTP client.
// Pass a TokenSaverConfig to enable token saver features, or nil for all-off defaults.
func NewChatHandler(repo *db.Repo, ts ...*shared.TokenSaverConfig) *ChatHandler {
	executor.RegisterAll()
	oauth.RegisterAll()
	cfg := &shared.TokenSaverConfig{}
	if len(ts) > 0 && ts[0] != nil {
		cfg = ts[0]
	}
	// Timeout: 0 is required so long SSE streams are not cut short, but a
	// ResponseHeaderTimeout bounds how long we wait for the upstream to
	// start responding — closing the "accept then go silent" gap without
	// killing a stream that has already begun.
	var transport http.RoundTripper
	safeTransport := proxy.NewSafeTransport()
	// The per-phase connect bounds (dial, proxy CONNECT, TLS handshake) each
	// carry their own timeout and stack to ~100s against a dead upstream, so
	// the total connect phase gets one budget on top.
	transport = proxy.WithConnectBudget(proxy.NewFallbackTransport(safeTransport), constants.DefaultConnectTimeout)
	var sc *semanticcache.Cache
	if cfg != nil {
		ttl := time.Duration(cfg.SemanticCacheTTL()) * time.Minute
		maxEntries := cfg.SemanticCacheMaxEntries()
		var store semanticcache.Store
		if repo != nil && repo.RawDB() != nil {
			store = semanticcache.NewPersistentStore(repo.RawDB(), maxEntries, ttl)
		}
		sc = semanticcache.New(semanticcache.Config{
			Enabled:             cfg.SemanticCacheEnabled(),
			TTL:                 ttl,
			MaxEntries:          maxEntries,
			SimilarityThreshold: 0.95,
		}, store, cfg.SemanticCacheEnabled)
	}
	// Exact-prompt cache: keyed on an identical request body, bounded in BYTES
	// rather than entries so its footprint stays predictable on the small host
	// this gateway runs on. Constructed unconditionally, like the semantic
	// cache above: the arm condition lives in the request path
	// (PromptCacheEnabled), so an operator flipping the dashboard switch gets
	// a live cache instead of one that only appears after a restart. A cache
	// built only when the flag was already true at construction times made the
	// exact layer the one response cache a dashboard toggle could not reach.
	var pc *promptcache.Cache
	if cfg != nil {
		pc = promptcache.NewWithConfig(promptcache.Config{
			Capacity:      cfg.SemanticCacheMaxEntries(),
			TTL:           time.Duration(cfg.SemanticCacheTTL()) * time.Minute,
			MaxBytes:      promptcache.DefaultMaxBytes,
			MaxEntryBytes: promptcache.DefaultMaxEntryBytes,
		})
	}
	// Provider-level admission control. Defaults only: the breaker is
	// per-provider and the semaphore per provider:account:proxy, so neither
	// needs per-connection configuration to be useful.
	return &ChatHandler{
		Repo: repo,
		Client: &http.Client{
			Transport: transport,
			Timeout:   0, // no timeout for streaming support
		},
		TokenSaver:      cfg,
		SemanticCache:   sc,
		PromptCache:     pc,
		Resilience:      resilience.DefaultController(),
		stickyState:     make(map[string]*comboStickyState),
		SessionAffinity: NewSessionAffinityStore(10000, 2*time.Hour),
	}
}

// SetRateLimiter attaches the process-wide rate limiter so the metering path
// can reconcile a TPM reservation against the turn's real token count.
//
// It is a setter rather than a constructor argument because the limiter is
// built by the router (it needs the configured window), while the handler is
// constructed by several call sites that do not care about rate limiting.
func (h *ChatHandler) SetRateLimiter(rl *middleware.RateLimiter) {
	if h != nil {
		h.RateLimiter = rl
	}
}
