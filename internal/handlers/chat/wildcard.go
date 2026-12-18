package chat

import (
	"context"
	"slices"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Wildcard model routing (issue #2722): a combo member spelled "provider/*"
// or "*" is a routing wildcard, the LiteLLM model_list pattern of an entry
// that catches every requested model no registered entry matches. The consult
// happens only at resolveModel's final miss, so an exact registered member
// always wins, and the id is never blind-forwarded: it is accepted only from
// a connection that advertises it (pinned enabledModels, live catalog, or the
// static registry — the same precedence /v1/models publishes). The per-key
// allowlist keeps gating the resolved id like any other, because the resolved
// provider/model spelling joins the access candidates.

// resolveWildcardModel consults the combos' wildcard members on a resolution
// miss and returns the literal-id ModelInfo when a connection advertises it.
func (h *ChatHandler) resolveWildcardModel(ctx context.Context, modelStr string) *ModelInfo {
	if h == nil || h.Repo == nil || modelStr == "" {
		return nil
	}
	members, err := h.Repo.ComboWildcardMembers(ctx)
	if err != nil || len(members) == 0 {
		return nil
	}
	for _, entry := range members {
		provider, wildcard := db.SplitWildcardMember(entry)
		if !wildcard {
			continue
		}
		if provider != "" {
			if info := h.wildcardModelForProvider(ctx, provider, modelStr); info != nil {
				return info
			}
			continue
		}
		// A bare "*" names no provider: scan every provider that has an
		// active connection. Static-registry providers cost no network, and
		// live feeds are served from the 5-minute catalog cache.
		conns, err := h.Repo.GetProviderConnections("", true)
		if err != nil {
			return nil
		}
		seen := make(map[string]bool, len(conns))
		for _, conn := range conns {
			if conn == nil || seen[conn.Provider] {
				continue
			}
			seen[conn.Provider] = true
			if info := h.wildcardModelForProvider(ctx, conn.Provider, modelStr); info != nil {
				return info
			}
		}
	}
	return nil
}

// wildcardModelForProvider resolves the literal id on one provider: the
// member's spelling may be an alias or a provider node prefix, and the first
// active connection that advertises the id wins. The connection is pinned so
// dispatch reuses the very connection the advertisement was verified against.
func (h *ChatHandler) wildcardModelForProvider(ctx context.Context, provider, model string) *ModelInfo {
	if h.Repo == nil || provider == "" {
		return nil
	}
	if node, _, err := h.Repo.GetProviderNodeByPrefix(provider); err == nil && node != nil {
		provider = node.ID
	} else {
		provider = resolveProviderAlias(provider)
	}
	conns, err := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
	if err != nil || len(conns) == 0 {
		return nil
	}
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		var connData shared.ConnectionData
		if conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &connData)
		}
		if h.connectionAdvertisesModel(ctx, conn, &connData, provider, model) {
			return &ModelInfo{Provider: provider, Model: model, ConnectionID: conn.ID}
		}
	}
	return nil
}

// connectionAdvertisesModel reports whether a connection publishes modelID by
// the same precedence the /v1/models listing uses: the operator's pinned
// enabledModels, else the live catalog, else the static registry. A custom
// compatible node with neither a pinned list nor a feed publishes nothing,
// matching the listing's guard, so the wildcard never forwards to it.
func (h *ChatHandler) connectionAdvertisesModel(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID, modelID string) bool {
	if conn == nil || connData == nil || modelID == "" {
		return false
	}
	ids := parseConnectionModelData(conn).EnabledModels()
	if len(ids) == 0 {
		for _, live := range h.resolveLiveCatalog(ctx, conn, connData, providerID) {
			ids = append(ids, live.ID)
		}
	}
	if len(ids) == 0 && !isCompatibleProviderID(providerID) {
		staticAlias := providers.GetProviderAlias(providerID)
		if staticAlias == "" {
			staticAlias = providerID
		}
		ids = providers.GetProviderModels(staticAlias)
		if len(ids) == 0 {
			ids = providers.GetProviderModels(providerID)
		}
	}
	return slices.Contains(ids, modelID)
}
