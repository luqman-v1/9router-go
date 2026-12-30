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
