package chat

import (
	json "encoding/json/v2"
	"sort"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// ModelVisibilityEntry is one model on the dashboard's Models page.
type ModelVisibilityEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Custom   bool   `json:"custom,omitempty"`
	Disabled bool   `json:"disabled"`
}

// ModelVisibilityProvider is one provider group on the Models page.
type ModelVisibilityProvider struct {
	// Provider is the storage alias the disabledModels row is written under.
	// It is the same key the provider detail page uses, so a toggle here and a
	// toggle there edit one list rather than two that disagree.
	Provider string `json:"provider"`
	// ID is the canonical provider id. It can differ from Provider, the storage
	// alias: freebuff is identified as "freebuff" and stored as "fb".
	ID string `json:"id"`
	// Kind marks a synthetic group rather than a provider. Empty for provider
	// groups; "combos" for the combo names /v1/models publishes alongside them.
	Kind      string                 `json:"kind,omitempty"`
	Label     string                 `json:"label,omitempty"`
	Connected bool                   `json:"connected"`
	Active    bool                   `json:"active"`
	Models    []ModelVisibilityEntry `json:"models"`
}

// inventoryGroup accumulates the facts about one provider while the inventory
// is assembled, before the model set is materialised.
type inventoryGroup struct {
	id        string
	prefix    string
	label     string
	connected bool
	active    bool
	// rep is the connection /v1/models would use for this provider: the first
	// active row, matching buildModelsListForMode's firstPerProvider. A pinned
	// enabledModels list on that row decides the published set, so the page
	// must read the same row rather than union every connection.
	rep     *models.ProviderConnection
	customs []*db.CustomModel
	pinned  map[string]bool
	live    map[string]bool
}

// ModelInventory lists, per provider, the chat models /v1/models can publish
// plus every id already parked in disabledModels, each with its current state.
//
// It exists so the Models page can answer "what would /v1/models serve, and
// what did I switch off?" without re-deriving the catalog in the browser. The
// provider set is deliberately the configured one — providers with a
// connection row, the noAuth providers that publish without one, and any
// provider that owns custom models — because a model on a provider the
// operator never connected cannot appear in /v1/models, and listing the whole
// registry would offer toggles that change nothing.
//
// Disabled ids are added even when the catalog no longer carries them: a model
// switched off earlier (or a live-catalog model the static snapshot predates)
// must stay visible, or there would be no way to switch it back on.
func (h *ChatHandler) ModelInventory() []ModelVisibilityProvider {
	disabled := h.disabledModelIndex()
	groups := make(map[string]*inventoryGroup)
	ensure := func(provID string) (string, *inventoryGroup) {
		key, id, prefix, label := inventoryProviderKey(provID)
		group := groups[key]
		if group == nil {
			group = &inventoryGroup{id: id, prefix: prefix, label: label}
			groups[key] = group
		}
		return key, group
	}

	for _, conn := range h.allConnections() {
		if conn == nil || conn.Provider == "" || hiddenProvider(conn.Provider) {
			continue
		}
		_, group := ensure(conn.Provider)
		group.connected = true
		if conn.IsActive != 0 {
			group.active = true
			if group.rep == nil {
				group.rep = conn
			}
		}
	}
	for key, group := range groups {
		group.pinned, group.live = h.inventoryConnectionModels(key, group)
	}

	// noAuth providers publish through upstream's fake "noauth" connection, so
	// a fresh install must still offer them here.
	for provID, cfg := range providers.KnownProviders {
		if !cfg.NoAuth || cfg.Hidden {
			continue
		}
		ensure(provID)
	}

	for _, list := range h.customModelsByProvider() {
		for _, cm := range list {
			if cm == nil || cm.ProviderAlias == "" || cm.ID == "" || hiddenProvider(cm.ProviderAlias) {
				continue
			}
			_, group := ensure(cm.ProviderAlias)
			group.customs = append(group.customs, cm)
		}
	}

	out := make([]ModelVisibilityProvider, 0, len(groups)+1)
	if combos := h.inventoryComboModels(disabled); len(combos) > 0 {
		out = append(out, ModelVisibilityProvider{
			Provider:  CombosModelBucket,
			ID:        CombosModelBucket,
			Kind:      CombosModelBucket,
			Label:     "Combos",
			Connected: true,
			Active:    true,
			Models:    combos,
		})
	}
	for key, group := range groups {
		groupModels := inventoryModels(key, group, disabled)
		// A noAuth provider that publishes no chat models (an image or TTS
		// lane) is not a row the operator can act on. A connected provider
		// stays even when it is empty: that is a fact worth showing.
		if !group.connected && len(groupModels) == 0 {
			continue
		}
		out = append(out, ModelVisibilityProvider{
			Provider:  key,
			ID:        group.id,
			Label:     group.label,
			Connected: group.connected,
			Active:    group.active,
			Models:    groupModels,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		// /v1/models pushes combos before the provider entries, so the page
		// shows the same order.
		if (out[i].Kind == CombosModelBucket) != (out[j].Kind == CombosModelBucket) {
			return out[i].Kind == CombosModelBucket
		}
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		if out[i].Connected != out[j].Connected {
			return out[i].Connected
		}
		return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label)
	})
	return out
}

// inventoryComboModels lists the combo names /v1/models publishes as a
// synthetic group. A combo is a row an operator can switch off like a model,
// so it belongs on the page; the write still goes through the same
// disabledModels store, under the CombosModelBucket bucket.
func (h *ChatHandler) inventoryComboModels(disabled map[string]map[string]bool) []ModelVisibilityEntry {
	if h.Repo == nil {
		return nil
	}
	combos, err := h.Repo.GetCombos()
	if err != nil {
		return nil
	}
	out := make([]ModelVisibilityEntry, 0, len(combos))
	for _, combo := range combos {
		if !publishedLLMCombo(combo) {
			continue
		}
		out = append(out, ModelVisibilityEntry{
			ID:       combo.Name,
			Disabled: modelDisabled(disabled, CombosModelBucket, combo.Name),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// inventoryConnectionModels resolves the model set a provider's representative
// connection publishes: an explicit enabledModels pin replaces the catalog, and
// otherwise the live catalog cache is merged in. Both maps hold bare ids.
func (h *ChatHandler) inventoryConnectionModels(key string, group *inventoryGroup) (pinned, live map[string]bool) {
	if group == nil || group.rep == nil {
		return nil, nil
	}
	conn := group.rep
	for _, raw := range parseConnectionModelData(conn).EnabledModels() {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if pinned == nil {
			pinned = make(map[string]bool)
		}
		pinned[trimmed] = true
		pinned[stripModelPrefix(trimmed, key, group.id, group.prefix, conn.Provider)] = true
	}
	if len(pinned) > 0 {
		return pinned, nil
	}
	for _, id := range h.cachedLiveModelIDs(conn, conn.Provider) {
		if live == nil {
			live = make(map[string]bool)
		}
		live[id] = true
	}
	return nil, live
}

// inventoryModels materialises one provider's model set: its registry catalog,
// its custom rows, the ids a connection pinned, the live-catalog ids already
// cached, and anything already disabled.
func inventoryModels(key string, group *inventoryGroup, disabled map[string]map[string]bool) []ModelVisibilityEntry {
	entries := make(map[string]*ModelVisibilityEntry)
	add := func(id, name string, custom bool) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		entry, ok := entries[id]
		if !ok {
			entries[id] = &ModelVisibilityEntry{ID: id, Name: name, Custom: custom}
			return
		}
		if entry.Name == "" {
			entry.Name = name
		}
		entry.Custom = entry.Custom || custom
	}

	// A pinned enabledModels list is the whole published set: the static
	// catalog is not consulted for that connection, so offering it here would
	// present toggles that cannot change anything.
	if len(group.pinned) > 0 {
		for id := range group.pinned {
			add(stripModelPrefix(id, key, group.id, group.prefix), "", false)
		}
		for _, cm := range group.customs {
			if !isLLMCustomModel(cm.Type) {
				continue
			}
			bare := stripModelPrefix(cm.ID, key, group.id, group.prefix)
			if group.pinned[cm.ID] || group.pinned[bare] {
				add(cm.ID, cm.Name, true)
			}
		}
	} else {
		for _, modelID := range providers.GetProviderModels(group.prefix) {
			if isLLMModelEntry(group.prefix, group.prefix, group.id, modelID, false) {
				add(modelID, "", false)
			}
		}
		for _, cm := range group.customs {
			if isLLMCustomModel(cm.Type) {
				add(cm.ID, cm.Name, true)
			}
		}
		for id := range group.live {
			add(id, "", false)
		}
	}
	for _, id := range inventoryDisabledIDs(disabled, key, group.id, group.prefix) {
		add(id, "", false)
	}

	out := make([]ModelVisibilityEntry, 0, len(entries))
	for _, entry := range entries {
		entry.Disabled = modelDisabled(disabled, key, entry.ID) ||
			modelDisabled(disabled, group.id, entry.ID) ||
			modelDisabled(disabled, group.prefix, entry.ID)
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// inventoryDisabledIDs unions the stored ids filed under every spelling of the
// provider. disabledModelIndex keys the stored alias plus the canonical id and
// published prefix, so a list written under any one of them is still found.
func inventoryDisabledIDs(disabled map[string]map[string]bool, names ...string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, name := range names {
		for id := range disabled[name] {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// cachedLiveModelIDs returns the ids in the live catalog cache for a
// connection, without triggering a fetch. The dashboard must stay a read; a
// cold or expired entry falls back to the static catalog. Discovery is
// refill-only via the refresh sweep (POST /api/models/live-catalog/refresh
// and the daily background pass), never on this read path.
func (h *ChatHandler) cachedLiveModelIDs(conn *models.ProviderConnection, providerID string) []string {
	if conn == nil || conn.Data == "" {
		return nil
	}
	var connData shared.ConnectionData
	if err := json.Unmarshal([]byte(conn.Data), &connData); err != nil {
		return nil
	}
	if pinnedEnabledModels(&connData) {
		return nil
	}
	key := liveCatalogKey(providerID, conn, &connData)
	live, ok := liveCatalogCached(key)
	if !ok {
		// An expired entry is still what /v1/models serves while it refreshes
		// in the background, so the page should show the same set.
		live, ok = liveCatalogStale(key)
	}
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(live))
	for _, model := range live {
		ids = append(ids, model.ID)
	}
	return ids
}

// inventoryProviderKey resolves the storage alias the dashboard writes
// disabledModels under, plus the canonical id, the published model prefix, and
// the display label. A provider the registry does not know (a compatible node)
// is its own key and prefix.
func inventoryProviderKey(provID string) (key, id, prefix, label string) {
	meta, ok := providers.GetProviderMeta(provID)
	if !ok {
		return provID, provID, provID, provID
	}
	key = meta.Alias
	if key == "" {
		key = meta.ID
	}
	prefix = meta.ModelPrefix
	if prefix == "" {
		prefix = providers.GetProviderAlias(meta.ID)
	}
	if prefix == "" {
		prefix = meta.ID
	}
	return key, meta.ID, prefix, meta.Name
}
