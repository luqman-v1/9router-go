package chat

import (
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

func (h *ChatHandler) disabledModelIndex() map[string]map[string]bool {
	disabled := make(map[string]map[string]bool)
	if h.Repo == nil {
		return disabled
	}
	disabledKV, err := h.Repo.GetKVScope("disabledModels")
	if err != nil {
		return disabled
	}
	for prov, raw := range disabledKV {
		var ids []string
		if perr := json.Unmarshal([]byte(raw), &ids); perr != nil {
			continue
		}
		set := make(map[string]bool, len(ids)*2)
		canon := providers.ResolveAlias(prov)
		alias := providers.GetProviderAlias(prov)
		for _, id := range ids {
			if id = strings.TrimSpace(id); id != "" {
				set[id] = true
				// Also index stripped variant if stored with provider prefix:
				// e.g. "nvidia/parakeet-ctc-1.1b-asr" -> "parakeet-ctc-1.1b-asr"
				if stripped := strings.TrimPrefix(id, prov+"/"); stripped != id && stripped != "" {
					set[stripped] = true
				}
				if canon != "" && canon != prov {
					if stripped := strings.TrimPrefix(id, canon+"/"); stripped != id && stripped != "" {
						set[stripped] = true
					}
				}
				if alias != "" && alias != prov {
					if stripped := strings.TrimPrefix(id, alias+"/"); stripped != id && stripped != "" {
						set[stripped] = true
					}
				}
			}
		}
		if len(set) == 0 {
			continue
		}
		disabled[prov] = set
		if canon != "" {
			if _, ok := disabled[canon]; !ok {
				disabled[canon] = set
			}
		}
		if alias != "" {
			if _, ok := disabled[alias]; !ok {
				disabled[alias] = set
			}
		}
	}
	return disabled
}

func modelDisabled(disabled map[string]map[string]bool, provider, modelID string) bool {
	set := disabled[provider]
	if set == nil {
		return false
	}
	// A "*" entry disables every model of the provider (upstream 7c6e4c5a1).
	if set["*"] {
		return true
	}
	if set[modelID] || set[provider+"/"+modelID] {
		return true
	}
	if slash := strings.IndexByte(modelID, '/'); slash != -1 {
		return set[modelID[slash+1:]]
	}
	return false
}

func (h *ChatHandler) connectedProviderIDs(conns []*models.ProviderConnection) map[string]bool {
	ids := make(map[string]bool, len(conns))
	for _, conn := range conns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		ids[conn.Provider] = true
		if canon := providers.ResolveAlias(conn.Provider); canon != "" {
			ids[canon] = true
		}
	}
	for id, cfg := range providers.KnownProviders {
		// No Hidden check here. This map only answers "is this provider
		// reachable", and a hidden provider is reachable — it routes traffic
		// from an existing connection. Being offered is a different question,
		// decided at each publishing loop, because this map is not consulted on
		// the paths where hiding matters most: ?all=1 and a fresh install both
		// dump the catalog with no `usable` filter at all.
		if cfg.NoAuth {
			ids[id] = true
		}
	}
	return ids
}

func hiddenProvider(providerID string) bool {
	if providerID == "" {
		return false
	}
	return providers.KnownProviders[providers.ResolveAlias(providerID)].Hidden
}

func isUsableProvider(providerID string, usable map[string]bool) bool {
	if providerID == "" {
		return false
	}
	if usable[providerID] {
		return true
	}
	canon := providers.ResolveAlias(providerID)
	return canon != "" && usable[canon]
}

func activeConnections(conns []*models.ProviderConnection) []*models.ProviderConnection {
	active := make([]*models.ProviderConnection, 0, len(conns))
	for _, conn := range conns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		active = append(active, conn)
	}
	return active
}

func (h *ChatHandler) allConnections() []*models.ProviderConnection {
	if h.Repo == nil {
		return nil
	}
	conns, _ := h.Repo.GetProviderConnections("", false)
	return conns
}
