package chat

import (
	"context"
	"fmt"
	"os"
	"strings"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/updater"
)

// GetProviderConfig returns the upstream configuration for a provider.
func (h *ChatHandler) GetProviderConfig(provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	return h.getProviderConfigCtx(context.Background(), provider, connData)
}

// getProviderConfig is the context-less twin kept for callers outside the
// request path (and the package's tests); it resolves without a request
// holder, exactly as before.
func (h *ChatHandler) getProviderConfig(provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	return h.getProviderConfigCtx(context.Background(), provider, connData)
}

// claudeMessagesRequest reports whether this request travels on a provider's
// Claude Messages lane, judged by the endpoint the caller reached rather than by
// the provider id: the same provider serves both wires on one credential
// (upstream resolveTransport picks the transport matching the client's
// sourceFormat), so the endpoint is what says which lane is in play.
func claudeMessagesRequest(endpoint string) bool {
	return endpoint == "/v1/messages" || endpoint == "/v1/v1/messages"
}

// withClaudeMessagesLane moves a provider that declares a second, Messages-
// shaped endpoint onto it, and stamps the version header that endpoint requires
// (upstream CLAUDE_API_HEADERS). The config and its header map are copied, so
// the shared registry entry is never mutated; the OpenAI lane keeps BaseURL and
// sends no anthropic-version at all.
func withClaudeMessagesLane(cfg *providers.ProviderConfig, connData *ConnectionData) *providers.ProviderConfig {
	if cfg == nil || cfg.ClaudeMessagesURL == "" {
		return cfg
	}
	cloned := *cfg
	// A connection that overrode baseUrl named its own OpenAI route; the
	// provider's Claude endpoint belongs to the registry host, so it is only
	// dialled when the connection did not replace that host.
	if connData == nil || connData.BaseURL == "" {
		cloned.BaseURL = cfg.ClaudeMessagesURL
	}
	cloned.StaticHeaders = providers.WithHeader(cfg.StaticHeaders, "anthropic-version", providers.AnthropicAPIVersion)
	// The Messages endpoint may read a different credential header than the
	// OpenAI lane does (upstream transports[].auth of the "claude" format).
	if cfg.ClaudeAuthHeader != "" {
		cloned.AuthHeader = cfg.ClaudeAuthHeader
		if cfg.ClaudeAuthScheme != "" {
			cloned.AuthScheme = cfg.ClaudeAuthScheme
		}
	}
	return &cloned
}

// withResponsesLane moves a provider that declares a third, Responses-shaped
// endpoint onto it, so a /v1/responses client keeps its own wire end to end
// instead of being converted to Chat Completions and back (upstream
// transports[] entry of format "openai-responses"). The copy rule is
// withClaudeMessagesLane's, for the same reason: the registry entry is shared
// by every request.
func withResponsesLane(cfg *providers.ProviderConfig, connData *ConnectionData) *providers.ProviderConfig {
	if cfg == nil || cfg.ResponsesURL == "" {
		return cfg
	}
	cloned := *cfg
	// A connection that overrode baseUrl named its own route, so the
	// provider's Responses endpoint is only dialled when it did not.
	if connData == nil || connData.BaseURL == "" {
		cloned.BaseURL = cfg.ResponsesURL
	}
	return &cloned
}

// getProviderConfigCtx is getProviderConfig with the request context, so the
// provider-override merge reads the settings row through the request's holder
// instead of paying its own row read.
func (h *ChatHandler) getProviderConfigCtx(ctx context.Context, provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	var baseCfg *providers.ProviderConfig

	if connData != nil && connData.BaseURL != "" {
		// The override is completed to a chat-completions route: the dashboard
		// stores a bare host for a self-hosted endpoint (the Ollama Local host
		// field is typed as "http://192.168.1.10:11434"), and a host alone names
		// no route, so the POST used to land on the server root. A URL that
		// already names a route is passed through untouched.
		//
		// A custom node's baseUrl is a PREFIX rather than an endpoint the
		// operator named, so it is completed by a different rule (#768).
		baseURL := CompatibleNodeLaneURL(provider, connectionAPIType(connData), connData.BaseURL)
		if cfg, ok := providers.KnownProviders[provider]; ok {
			cloned := cfg
			cloned.BaseURL = baseURL
			baseCfg = &cloned
		} else {
			baseCfg = &providers.ProviderConfig{
				BaseURL:    baseURL,
				AuthHeader: constants.HeaderAuthorization,
				AuthScheme: constants.AuthSchemeBearer,
			}
		}
	} else if cfg, ok := providers.KnownProviders[provider]; ok {
		// Clone config so per-request headers don't mutate global registry
		cloned := cfg
		baseCfg = &cloned
	} else {
		node, nodeData, err := h.Repo.GetProviderNodeByID(provider)
		if err != nil {
			return nil, fmt.Errorf("failed to look up provider node %s: %w", provider, err)
		}
		if node != nil && nodeData != nil && nodeData.BaseURL != "" {
			baseCfg = &providers.ProviderConfig{
				BaseURL:    CompatibleNodeLaneURL(provider, nodeData.APIType, nodeData.BaseURL),
				AuthHeader: constants.HeaderAuthorization,
				AuthScheme: constants.AuthSchemeBearer,
			}
		}
	}

	// Upstream parity: resolve {accountId} in the transport baseUrl from the
	// connection's providerSpecificData.accountId, with CLOUDFLARE_ACCOUNT_ID
	// as a legacy fallback (open-sse/executors/default.js:181).
	if baseCfg != nil && strings.Contains(baseCfg.BaseURL, "{accountId}") {
		accountID := ""
		if connData != nil {
			if aid, ok := connData.ProviderSpecificData["accountId"].(string); ok && aid != "" {
				accountID = aid
			}
		}
		if accountID == "" {
			accountID = os.Getenv("CLOUDFLARE_ACCOUNT_ID")
		}
		if accountID == "" {
			// Return nil config with a specific error, matching upstream's
			// `${provider} requires accountId in providerSpecificData`.
			// The caller in chat.go reads cfg == nil and produces the user-visible message.
			return nil, fmt.Errorf("cloudflare-ai requires accountId in providerSpecificData (the Account ID field in the dashboard or CLOUDFLARE_ACCOUNT_ID env var)")
		}
		baseCfg.BaseURL = strings.Replace(baseCfg.BaseURL, "{accountId}", accountID, 1)
	}

	if baseCfg == nil {
		return nil, fmt.Errorf("provider %q has no baseUrl in connection data and is not in KnownProviders", provider)
	}

	// A compatible node's wire format comes from the same table its lane comes
	// from (providers.CompatibleNodeWires), so the two cannot drift apart —
	// that drift was the "no choices in OpenAI response" bug: the lane sent
	// the request to /messages while the format machinery still treated the
	// upstream as Chat Completions.
	if format := compatibleNodeFormat(provider); format != "" && baseCfg.Format == "" {
		cloned := *baseCfg
		cloned.Format = format
		baseCfg = &cloned
	}

	// An edge relay pool (vercel/cloudflare/deno/netlify) is not a CONNECT proxy:
	// it forwards on x-relay-target / x-relay-path. It used to be applied here by
	// rewriting BaseURL to the relay host and stamping those headers into
	// StaticHeaders, which made relay support a per-provider convention — every
	// executor that built its own request had to re-apply it by hand, and the
	// ones that did not (trae, zed, windsurf, the embeddings lane) leaked the
	// operator's real IP or sent a provider path to the relay's root.
	//
	// The relay now travels with the connection's client (proxy.RelayTransport),
	// which moves the dial and names the URL the caller actually built. BaseURL
	// therefore stays the real provider endpoint, and this function only records
	// which relay fronts the connection so an executor can opt out of a transport
	// the relay cannot carry.
	if connData != nil {
		relayURL, noProxy := h.resolveEdgeRelay(connData)
		if relayURL != "" && !internalproxy.ShouldBypassNoProxy(baseCfg.BaseURL, noProxy) {
			cloned := *baseCfg
			cloned.RelayURL = relayURL
			baseCfg = &cloned
		}
	}

	// Stamp the pool this connection routed through onto the config, so
	// resilienceProxyKey reads it back and the breaker and semaphore key on
	// provider+pool rather than on the provider alone.
	//
	// Without this the egress component was always "direct": nothing in the
	// production path recorded the pool, only tests fabricated it, so one dead
	// pool still opened the provider's single breaker and took every other
	// egress with it.
	//
	// This is a field on ProviderConfig rather than a HeaderOverrides entry,
	// which is where it used to be expected to live: that map is applied to the
	// outbound request (internal/proxy/openai.go), so an internal key written
	// there is sent to every upstream provider. It follows RelayURL — a
	// gateway-internal value the executors read, never one they forward.
	if connData != nil && connData.ProxyPoolID != "" {
		cloned := *baseCfg
		cloned.ProxyPoolID = connData.ProxyPoolID
		baseCfg = &cloned
	}

	// A per-connection quotaHeaders override (issue #2137) wins over the
	// provider preset: the same provider id can front upstreams that spell
	// the quota headers differently. The config is cloned, so the shared
	// registry entry is never mutated.
	if connData != nil {
		if names := headerquota.ResolveNames(baseCfg, connData.ProviderSpecificData); names.Enabled() && names != baseCfg.QuotaHeaders {
			cloned := *baseCfg
			cloned.QuotaHeaders = names
			baseCfg = &cloned
		}
	}
	cfg := h.applyProviderOverrides(ctx, provider, h.withCodexIdentity(provider, h.withClaudeIdentity(provider, h.withClineIdentity(provider, baseCfg))))
	// A provider that publishes a third, Responses-shaped endpoint (upstream
	// registry transports[] entry of format "openai-responses") serves a
	// /v1/responses caller on it, so the body keeps its own wire end to end
	// instead of being converted to Chat Completions and back. The lane is
	// chosen here, on the client wire format the context carries, rather than
	// as a registry-level format switch: the same key answers the Chat
	// Completions and Messages lanes too, and a Chat caller must stay on
	// BaseURL. Every reader of the config then sees one verdict —
	// newResponsesContext leaves the body unconverted and
	// tryForwardWithConnection picks the Responses forwarder.
	if translator.IsResponsesClient(ctx) {
		cfg = withResponsesLane(cfg, connData)
	}
	return cfg, nil
}

// resolveEdgeRelay returns the edge relay an assigned pool puts in front of a
// connection, plus the pool's noProxy list. An inactive or non-relay pool
// answers "", which leaves the request direct.
func (h *ChatHandler) resolveEdgeRelay(connData *ConnectionData) (relayURL, noProxy string) {
	if connData.ProxyPoolID != "" && h.Repo != nil {
		if pool, err := h.Repo.GetProxyPool(connData.ProxyPoolID); err == nil && pool != nil && pool.IsActive {
			if pool.IsEdgeRelay() {
				relayURL = pool.NextURL()
				noProxy = pool.NoProxy
				logProxyOnce(connData.ProxyPoolID, relayURL, pool.Type)
			}
		}
	}
	if relayURL == "" && connData.ProviderSpecificData != nil {
		if u, ok := connData.ProviderSpecificData["vercelRelayUrl"].(string); ok && u != "" {
			relayURL = u
			if np, ok := connData.ProviderSpecificData["connectionNoProxy"].(string); ok {
				noProxy = np
			}
		}
	}
	return relayURL, noProxy
}

// withClineIdentity stamps the 9Router client identity onto cline/clinepass
// configs (upstream buildClineHeaders). The version comes from the linked
// binary; the registry literal cannot carry it (import cycle), so it is
// applied here per request on the already-cloned config.
func (h *ChatHandler) withClineIdentity(provider string, cfg *providers.ProviderConfig) *providers.ProviderConfig {
	if cfg == nil || (provider != "cline" && provider != "clinepass") {
		return cfg
	}
	cloned := *cfg
	cloned.StaticHeaders = providers.ClineIdentityHeaders(updater.CurrentVersion, cfg.StaticHeaders)
	return &cloned
}

// applyProviderOverrides merges the operator's stored header overrides for a
// provider into a per-request config.
//
// This is the single injection point: every executor builds its outbound
// headers from cfg, so merging here reaches all of them without each one
// learning the feature. It is also after the relay rewrite, so a relay's own
// headers are on the table the override wins over — which is what upstream's
// executor-level merge does too.
//
// The overrides are recorded twice, on purpose. Folding them into
// StaticHeaders is what every forwarder already reads, so nothing that builds
// its own header map from that field changes behaviour. Carrying them in
// HeaderOverrides as well lets a forwarder that assembles the map itself
// (CodeBuddy rebuilds the full channel-verification set) re-apply them after
// its own values, which is the order upstream uses
// (open-sse/executors/base.js:132). Without the second copy such an executor
// silently replaces an override the dashboard accepted.
func (h *ChatHandler) applyProviderOverrides(ctx context.Context, provider string, cfg *providers.ProviderConfig) *providers.ProviderConfig {
	if cfg == nil || h.Repo == nil {
		return cfg
	}
	stored, err := h.Repo.GetProviderOverrideForRequest(ctx, ProviderOverrideKey(provider))
	if err != nil || stored == nil || len(stored.Headers) == 0 {
		return cfg
	}
	merged := *cfg
	merged.StaticHeaders = providers.MergeHeaderOverrides(cfg.StaticHeaders, stored.Headers)
	merged.HeaderOverrides = stored.Headers
	return &merged
}

// ProviderOverrideKey resolves the settings key one provider's overrides are
// stored under. The dashboard writes the canonical registry id (upstream keys
// everything by `resolveProviderAlias(id)`), while the request path knows a
// connection's provider as the alias a model id carries — `cc/claude-opus-4-5`
// arrives as `claude`, the alias, not the canonical id. Both sides therefore
// canonicalize, which is what makes one entry answer for both spellings.
//
// A custom provider node's id has no alias mapping, so it resolves to itself.
func ProviderOverrideKey(provider string) string {
	if provider == "" {
		return provider
	}
	return providers.ResolveAlias(provider)
}
