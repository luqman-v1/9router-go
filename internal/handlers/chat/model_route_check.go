package chat

import (
	"context"
	"strings"

	"9router/proxy/internal/providers"
)

// ModelRouteCheck is the pre-flight verdict for one model id: whether dispatch
// can route it right now, and when it cannot, why.
type ModelRouteCheck struct {
	Routable bool   `json:"routable"`
	Provider string `json:"provider,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

const (
	// ModelRouteNoActiveConnection means the id resolves to a provider the
	// gateway knows, but no active connection or no-auth lane can serve it.
	ModelRouteNoActiveConnection = "no_active_connection"
	// ModelRouteUnresolved means the id does not resolve to any provider.
	ModelRouteUnresolved = "unresolved"
)

// CheckModelRoute resolves modelStr the way dispatch does and reports whether
// the resolved provider can take a request: an active connection, a configured
// no-auth/default-key lane, or (for a combo) at least one member that can.
func (h *ChatHandler) CheckModelRoute(ctx context.Context, modelStr string) ModelRouteCheck {
	modelStr = strings.TrimSpace(modelStr)
	if modelStr == "" {
		return ModelRouteCheck{Reason: ModelRouteUnresolved}
	}
	info, err := h.resolveModel(ctx, modelStr)
	if err != nil || info == nil {
		return ModelRouteCheck{Reason: ModelRouteUnresolved}
	}
	if len(info.ComboModels) > 0 {
		for _, member := range info.ComboModels {
			memberInfo := h.resolveModelEntry(ctx, member)
			if memberInfo != nil && h.providerCanServe(ctx, memberInfo.Provider) {
				return ModelRouteCheck{Routable: true, Provider: memberInfo.Provider}
			}
		}
		return ModelRouteCheck{Provider: info.Provider, Reason: ModelRouteNoActiveConnection}
	}
	if h.providerCanServe(ctx, info.Provider) {
		return ModelRouteCheck{Routable: true, Provider: info.Provider}
	}
	if h.providerKnown(ctx, info.Provider) {
		return ModelRouteCheck{Provider: info.Provider, Reason: ModelRouteNoActiveConnection}
	}
	return ModelRouteCheck{Provider: info.Provider, Reason: ModelRouteUnresolved}
}

// providerCanServe mirrors the connection checks handleAccountFallback makes
// before dispatching: an active connection under the provider, or a keyless /
// default-key lane the registry serves without one.
func (h *ChatHandler) providerCanServe(ctx context.Context, provider string) bool {
	if provider == "" {
		return false
	}
	canon := providers.ResolveAlias(provider)
	if cfg, ok := providers.KnownProviders[canon]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
		return true
	}
	if h.Repo == nil {
		return false
	}
	if conns, err := h.Repo.ProviderConnectionsForRequest(ctx, provider, true); err == nil && len(conns) > 0 {
		return true
	}
	if canon != provider {
		if conns, err := h.Repo.ProviderConnectionsForRequest(ctx, canon, true); err == nil && len(conns) > 0 {
			return true
		}
	}
	return false
}

// providerKnown reports whether the provider resolves to a registry entry,
// a custom node prefix, or rows that exist but are inactive. Unknown prefixes
// are reported as unresolved instead of a missing connection.
func (h *ChatHandler) providerKnown(ctx context.Context, provider string) bool {
	if provider == "" {
		return false
	}
	if _, ok := providers.KnownProviders[providers.ResolveAlias(provider)]; ok {
		return true
	}
	if h.Repo == nil {
		return false
	}
	if node, _, err := h.Repo.GetProviderNodeByPrefix(provider); err == nil && node != nil {
		return true
	}
	if conns, err := h.Repo.ProviderConnectionsForRequest(ctx, provider, false); err == nil && len(conns) > 0 {
		return true
	}
	if nodes, err := h.Repo.GetProviderNodes(); err == nil {
		for _, n := range nodes {
			if n != nil && n.ID == provider {
				return true
			}
		}
	}
	return false
}
