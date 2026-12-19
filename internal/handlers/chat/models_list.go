package chat

import (
	"context"
	"slices"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
)

// ModelInfoObject represents a model entry in the /v1/models response. The
// key set mirrors upstream exactly: id, object, owned_by, capabilities and
// (for LLM entries) context_length / max_completion_tokens.
type ModelInfoObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
	// Capabilities is a per-model CapabilitiesDetail, or a ComboCapabilities
	// for combo entries — upstream publishes those two shapes with different
	// key sets, so the field cannot be one concrete type.
	Capabilities any `json:"capabilities,omitempty"`
	// ContextLength / MaxCompletionTokens are pointers because a combo can
	// only promise what every seat agrees on, and a combo with no LLM seat
	// promises nothing at all — it omits the keys rather than publish a zero
	// the client would read as a real limit. Upstream emits them on combo
	// entries too (comboSeatLimits in src/app/api/v1/models/route.js), taking
	// the smallest window in the combo's seat tree.
	ContextLength       *int `json:"context_length,omitempty"`
	MaxCompletionTokens *int `json:"max_completion_tokens,omitempty"`
	// ThinkingLevels is the selectable reasoning-level set the dashboard
	// picker shows ("none,low,…"), emitted so clients can build an effort
	// selector from the gateway instead of a per-model table. Omitted when the
	// model has no reasoning. Upstream 7abc190d added the same field to
	// buildModelsList (getThinkingLevels → model.thinking_levels).
	ThinkingLevels []string                   `json:"thinking_levels,omitempty"`
	Pricing        *pricing.OpenRouterPricing `json:"pricing,omitempty"`
}

// buildModelsListResult mirrors upstream buildModelsList(["llm"]) and reports
// the mode it used. Combos come first, then one model set per active
// connection, with the static catalog dump only when the connections table
// itself is empty (and unconditionally in modeListCatalog).
func (h *ChatHandler) buildModelsListResult(ctx context.Context, mode ModelsListMode) ModelsListResult {
	var allConns []*models.ProviderConnection
	if h.Repo != nil {
		allConns, _ = h.Repo.GetProviderConnections("", false)
	}

	// Connections is the number of distinct providers with an active
	// connection, counted from the connection rows directly: `usable` also
	// folds in noAuth providers and canonical aliases, which would
	// double-count a single connection.
	activeCount := 0
	seenProviders := make(map[string]bool, len(allConns))
	for _, conn := range allConns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		canon := providers.ResolveAlias(conn.Provider)
		if seenProviders[canon] {
			continue
		}
		seenProviders[canon] = true
		activeCount++
	}
	activeConns := activeConnections(allConns)
	usable := h.connectedProviderIDs(allConns)

	data := h.buildModelsListForMode(ctx, mode, allConns, activeConns, usable)
	return ModelsListResult{Models: data, Mode: modelsListModeString(mode), Connections: activeCount}
}

// buildModelsList is the upstream-faithful entry point used by model lookup.
func (h *ChatHandler) buildModelsList(ctx context.Context) []ModelInfoObject {
	conns := h.allConnections()
	return h.buildModelsListForMode(ctx, modeListAll, conns, activeConnections(conns), nil)
}

// buildModelsListForMode is the shared builder. usable may be nil for
// modeListAll, in which case no provider filtering is applied.
func (h *ChatHandler) buildModelsListForMode(
	ctx context.Context,
	mode ModelsListMode,
	allConns []*models.ProviderConnection,
	activeConns []*models.ProviderConnection,
	usable map[string]bool,
) []ModelInfoObject {
	var data []ModelInfoObject
	seen := make(map[string]bool)
	disabled := h.disabledModelIndex()
	isDisabled := func(provider, modelID string) bool {
		return modelDisabled(disabled, provider, modelID)
	}
	filterConnected := mode == modeListConnected && usable != nil

	// 1. Combos first (upstream pushes them before provider models).
	data = h.appendCombos(data, seen, isDisabled)

	// 2. Nothing to scope to: static catalog dump + custom models, so a fresh
	// install still has a usable picker (upstream connections.length === 0).
	// In connected mode the dump is narrowed to providers that are actually
	// usable, so the endpoint stops advertising the whole catalog.
	//
	// Rows exist but none of them is active — every connection disabled in the
	// dashboard — is the same situation, and gating on row count answered it
	// with an empty list (#46). It is treated as "no usable credentialed
	// provider": the answer narrows to the noAuth subset rather than the whole
	// catalog, because unlike a genuinely fresh install there IS a configured
	// install here and dumping 1300+ models would re-advertise providers the
	// operator explicitly switched off. A provider whose rows are ALL inactive
	// still publishes nothing, since filterConnected keeps it out of the dump.
	catalogWhenEmpty := len(activeConns) == 0
	if catalogWhenEmpty && len(allConns) > 0 && !filterConnected && mode != modeListCatalog {
		filterConnected = true
	}

	if catalogWhenEmpty || mode == modeListCatalog {
		for alias, models := range providers.ProviderModels {
			if canon := providers.ResolveAlias(alias); canon != alias && providers.GetProviderAlias(canon) != alias {
				continue
			}
			if filterConnected && !isUsableProvider(alias, usable) {
				continue
			}
			// The static dump is the path that publishes the most — it answers
			// both a fresh install and every ?all=1 request — so it needs the
			// hidden check as much as the connected path does.
			if hiddenProvider(alias) {
				continue
			}
			for _, mID := range models {
				if isDisabled(alias, mID) || !isLLMModelEntry(alias, alias, alias, mID, false) {
					continue
				}
				data = appendStaticModel(data, seen, alias, mID)
			}
		}
		data = h.appendLooseCustomModels(data, seen, disabled, filterConnected, usable)
		return finalizeModels(data)
	}

	// 3. One connection per provider, isActive !== false (upstream filters on
	// isActive only — no credential requirement for listing).
	firstPerProvider := make(map[string]*models.ProviderConnection)
	order := make([]string, 0, len(allConns))
	for _, conn := range allConns {
		if conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		// An active connection to a hidden provider publishes that provider's
		// whole catalog on the unfiltered paths (default mode, ?all=1), where
		// `usable` is not consulted at all. Hidden is about being offered, not
		// about being routable, so the connection still serves traffic — it just
		// does not seed the listing.
		if hiddenProvider(conn.Provider) {
			continue
		}
		if filterConnected && !isUsableProvider(conn.Provider, usable) {
			continue
		}
		if _, ok := firstPerProvider[conn.Provider]; !ok {
			firstPerProvider[conn.Provider] = conn
			order = append(order, conn.Provider)
		}
	}

	customs := h.customModelsByProvider()
	aliases := h.modelAliasTargets()
	nodePrefixes := h.providerNodePrefixMap()

	// Upstream injects a fake "noauth" connection for every noAuth provider
	// that has no active connection row, in every mode (route.js:379-386:
	// "Include no-auth free providers (e.g. opencode) so their models are
	// exposed in /v1/models"). The per-provider loop then publishes that
	// provider's static catalog (+ custom models) exactly like a connected
	// one, so `oc/muse-spark-…` is listed whether or not the operator created
	// a connection. Without this, modeListAll and modeListConnected answered
	// with zero noAuth entries the moment any other connection existed.
	//
	// Sorted ids: the registry map iterates in random order and the response
	// must be byte-stable across calls (TestHandleModels_StableKeyOrder).
	noAuthIDs := make([]string, 0, 8)
	for id, cfg := range providers.KnownProviders {
		if cfg.NoAuth && !cfg.Hidden {
			noAuthIDs = append(noAuthIDs, id)
		}
	}
	slices.Sort(noAuthIDs)
	for _, id := range noAuthIDs {
		if _, ok := firstPerProvider[id]; ok {
			continue
		}
		// The static dump published the alias spelling (e.g. "oc"); publish
		// the same one here so ids stay consistent across modes.
		alias := providers.GetProviderAlias(id)
		if alias == "" || alias == id {
			alias = id
		}
		if _, ok := firstPerProvider[alias]; ok {
			continue
		}
		firstPerProvider[alias] = nil
		order = append(order, alias)
	}

	for _, provID := range order {
		conn := firstPerProvider[provID]
		data = h.appendConnectionModels(ctx, data, seen, conn, provID, customs, aliases, nodePrefixes, isDisabled)
	}
	// 4. Connected mode additionally publishes the noAuth registry providers
	// that have no connection row, mirroring the dashboard picker, which keeps
	// every noAuth provider selectable regardless of connections. A provider
	// already covered by an active connection is skipped: that connection's
	// enabledModels / live catalog has decided its model set, and re-adding the
	// static catalog here would re-publish models the connection pinned out.
	if filterConnected {
		data = appendNoAuthCatalogModels(data, seen, order, isDisabled)
	}

	return finalizeModels(data)
}

// appendNoAuthCatalogModels publishes the static catalog of every noAuth
// registry provider that has no active connection row. Connected mode lists
// connections only, so without this pass a single configured connection would
// make every noAuth provider (opencode and friends) vanish from the response
// while the dashboard picker still shows them. Providers in `connected` are
// skipped because their connection already decided the model set.
func appendNoAuthCatalogModels(
	data []ModelInfoObject,
	seen map[string]bool,
	connected []string,
	isDisabled func(provider, modelID string) bool,
) []ModelInfoObject {
	covered := make(map[string]bool, len(connected)*2)
	for _, provID := range connected {
		covered[provID] = true
		if canon := providers.ResolveAlias(provID); canon != "" {
			covered[canon] = true
		}
		if alias := providers.GetProviderAlias(provID); alias != "" {
			covered[alias] = true
		}
	}

	for alias, modelIDs := range providers.ProviderModels {
		if covered[alias] {
			continue
		}
		// Publish a provider once, under the alias upstream uses.
		if canon := providers.ResolveAlias(alias); canon != alias && providers.GetProviderAlias(canon) != alias {
			continue
		}
		if !providers.IsNoAuthProvider(alias) {
			continue
		}
		// Hidden providers serve traffic without being offered. Checked on the
		// canonical id so every spelling of the same provider (mimo-free and its
		// mmf alias) leaves the catalog together — this loop publishes each
		// alias that resolves to itself, so an alias-only check would let one
		// spelling through while blocking the other.
		canonical := providers.ResolveAlias(alias)
		if canonical == "" {
			canonical = alias
		}
		if providers.KnownProviders[canonical].Hidden {
			continue
		}
		for _, modelID := range modelIDs {
			if isDisabled(alias, modelID) || !isLLMModelEntry(alias, alias, alias, modelID, false) {
				continue
			}
			data = appendStaticModel(data, seen, alias, modelID)
		}
	}
	return data
}

// appendStaticModel emits one static-registry entry (fresh-install path).
func appendStaticModel(data []ModelInfoObject, seen map[string]bool, alias, modelID string) []ModelInfoObject {
	fullID := alias + "/" + modelID
	if seen[fullID] {
		return data
	}
	seen[fullID] = true

	var ctxLen, maxOut int
	// Codex declares its windows and effort levels under the provider ID, not the public prefix.
	provider := alias
	if alias == "cx" {
		provider = "codex"
	}
	caps := providers.GetCapabilitiesDetailForModel(provider, modelID)
	if caps.ContextWindow > 0 && ctxLen == 0 {
		ctxLen = caps.ContextWindow
	}
	if maxOut == 0 {
		maxOut = caps.MaxOutput
	}
	ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID)
	return append(data, ModelInfoObject{
		ID:                  fullID,
		Object:              "model",
		OwnedBy:             alias,
		Capabilities:        &caps,
		ContextLength:       optionalTokenLimit(ctxLen),
		MaxCompletionTokens: optionalTokenLimit(maxOut),
		ThinkingLevels:      providers.GetThinkingLevels(provider, modelID),
		Pricing:             pricing.BuildOpenRouterPricing(alias, modelID),
	})
}

func finalizeModels(data []ModelInfoObject) []ModelInfoObject {
	if data == nil {
		return []ModelInfoObject{}
	}
	return data
}

// providerNodePrefixMap maps providerNode.id → its registered display prefix.
func (h *ChatHandler) providerNodePrefixMap() map[string]string {
	if h.Repo == nil {
		return nil
	}
	prefixMap, err := h.Repo.GetProviderNodePrefixMap()
	if err != nil {
		return nil
	}
	return prefixMap
}

// customModelsByProvider indexes kv.customModels rows by their stored
// providerAlias so a connection can pick up the models registered for it.
func (h *ChatHandler) customModelsByProvider() map[string][]*db.CustomModel {
	out := make(map[string][]*db.CustomModel)
	if h.Repo == nil {
		return out
	}
	customs, err := h.Repo.GetCustomModels()
	if err != nil {
		return out
	}
	for _, cm := range customs {
		if cm == nil || cm.ProviderAlias == "" || cm.ID == "" {
			continue
		}
		out[cm.ProviderAlias] = append(out[cm.ProviderAlias], cm)
	}
	return out
}

// aliveAliases is the set of provider aliases that name something that can
// actually serve a request: a built-in registry provider, a known static
// alias, a configured compatible node (by id or by its prefix), or any
// provider that has at least one connection row.
//
// A custom model whose providerAlias is not in this set is an orphan — the
// node it belonged to was deleted, or a backup restored rows for a gateway
// that no longer exists. Upstream never advertises those
// (buildConnectedProviderIds only emits models for aliases backed by an
// active connection), and a request for one fails with "no active
// connections for provider" anyway, so listing it only pollutes the picker.
//
// ProviderAliasMap is load-bearing: `gh`, `oc`, `cl` and `cbai` are aliases
// (github, opencode, cline, codebuddy-intl), not connections, and must keep
// being listed. Dropping them would hide working routes.
func (h *ChatHandler) aliveAliases() map[string]bool {
	alive := make(map[string]bool)
	for id := range providers.KnownProviders {
		alive[id] = true
	}
	for alias := range providers.ProviderAliasMap {
		alive[alias] = true
	}
	if h.Repo == nil {
		return alive
	}
	if nodes, err := h.Repo.GetProviderNodes(); err == nil {
		prefixes := h.providerNodePrefixMap()
		for _, n := range nodes {
			if n == nil || n.ID == "" {
				continue
			}
			alive[n.ID] = true
			if p := prefixes[n.ID]; p != "" {
				alive[p] = true
			}
		}
	}
	if conns, err := h.Repo.GetProviderConnections("", false); err == nil {
		for _, c := range conns {
			if c == nil || c.Provider == "" {
				continue
			}
			alive[c.Provider] = true
		}
	}
	return alive
}

// modelAliasTargets returns the alias name → target model mapping. Upstream
// merges those targets into the owning provider's list instead of publishing
// the alias key as its own model.
func (h *ChatHandler) modelAliasTargets() map[string]string {
	out := make(map[string]string)
	if h.Repo == nil {
		return out
	}
	aliases, err := h.Repo.GetModelAliases()
	if err != nil {
		return out
	}
	for name, target := range aliases {
		if name == "" || target == "" {
			continue
		}
		out[name] = target
	}
	return out
}

// BuildModelsListResult exposes the model-list builder to the dashboard, which
// needs the same catalog the engine route serves but without the per-key
// access filter: a dashboard session is not an engine API key, so the engine
// route answers 401 to the SPA. mode is the caller's choice; the dashboard
// uses ListModeCatalog to see every model the gateway can route.
func (h *ChatHandler) BuildModelsListResult(ctx context.Context, mode ModelsListMode) ModelsListResult {
	return h.buildModelsListResult(ctx, mode)
}

// ListModeCatalog is the mode that forces the full static catalog dump plus
// custom models, regardless of how many connections are configured.
const ListModeCatalog = modeListCatalog

// ListModeConnected is the mode that publishes only what a client can call
// right now: combos plus models of usable providers.
const ListModeConnected = modeListConnected
