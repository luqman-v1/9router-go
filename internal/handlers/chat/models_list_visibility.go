package chat

import (
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Which providers are offered, and which of them can actually serve: the
// disabled-model index, the hidden-provider rule, and the connection set the
// catalog gates consult. These are predicates over registry metadata plus
// repository rows, so they sit together and stay out of the builder flow.

// disabledModelIndex collects the `disabledModels` KV scope the dashboard
// writes to, keyed by both the stored alias and its canonical provider.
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

// modelDisabled reports whether a provider/model pair is parked in the
// disabledModels index. The index is keyed by both the stored alias and the
// canonical provider, and a stored id may itself carry a provider prefix, so
// all three spellings are checked. The Models page writes against the same
// rule, which is what keeps a toggle there and a toggle on the provider page
// addressing one list.
func modelDisabled(disabled map[string]map[string]bool, provider, modelID string) bool {
	set := disabled[provider]
	if set == nil {
		return false
	}
	if set[modelID] || set[provider+"/"+modelID] {
		return true
	}
	if slash := strings.IndexByte(modelID, '/'); slash != -1 {
		return set[modelID[slash+1:]]
	}
	return false
}

// connectedProviderIDs is the set of provider ids with at least one active
// connection, plus every noAuth registry provider (usable with no credential).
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

// hiddenProvider reports whether a provider id — or the canonical id it
// resolves to — is marked Hidden. Hidden providers still serve traffic; they
// are simply not offered, so every path that publishes a catalog skips them.
//
// The alias is resolved before the lookup because the publishing loops visit
// each spelling that resolves to itself: `mimo-free` and its `mmf` alias are
// two separate ProviderModels keys, so an alias-only check would let one
// spelling through while blocking the other.
func hiddenProvider(providerID string) bool {
	if providerID == "" {
		return false
	}
	return providers.KnownProviders[providers.ResolveAlias(providerID)].Hidden
}

// isUsableProvider reports whether a provider id (or its canonical form) is
// reachable: either connected, or noAuth in the registry.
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

// activeConnections filters the connection rows down to the ones the operator
// left enabled. It exists so the catalog gate in buildModelsListForMode and the
// reported Connections count agree on what "configured" means: a row the
// dashboard disabled is still a row, and counting it made disabling every
// connection answer /v1/models with an empty list (#46).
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

// allConnections returns every provider connection row, or nil without a Repo.
func (h *ChatHandler) allConnections() []*models.ProviderConnection {
	if h.Repo == nil {
		return nil
	}
	conns, _ := h.Repo.GetProviderConnections("", false)
	return conns
}
