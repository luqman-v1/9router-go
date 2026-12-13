package chat

import (
	"context"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
)

// One connection's model set: the operator's pinned list, the live catalogue,
// or the static registry, merged with that provider's custom rows and alias
// targets. It is the per-connection branch of the catalog build and stays
// apart from the builders that decide which connections to visit.

// appendConnectionModels reproduces the per-connection branch of upstream
// buildModelsList: enabledModels override, else the static catalog, merged with
// custom models and alias targets registered for that same provider.
func (h *ChatHandler) appendConnectionModels(
	ctx context.Context,
	data []ModelInfoObject,
	seen map[string]bool,
	conn *models.ProviderConnection,
	providerID string,
	customs map[string][]*db.CustomModel,
	aliases map[string]string,
	nodePrefixes map[string]string,
	isDisabled func(provider, modelID string) bool,
) []ModelInfoObject {
	connData := parseConnectionModelData(conn)

	// A Mistral connection can opt into the reference gateway's Vibe wire
	// contract with providerSpecificData.usageLane = "vibe". Keep the parse
	// local to this connection: the ordinary Mistral API lane is untouched.
	var sharedData shared.ConnectionData
	if conn != nil && conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &sharedData)
	}
	vibeMistral := providerID == "mistral" && providers.IsMistralVibeConnection(sharedData.ProviderSpecificData)

	staticAlias := providers.GetProviderAlias(providerID)
	if staticAlias == "" {
		staticAlias = providerID
	}
	outputAlias := staticAlias
	switch {
	case connData.ProviderSpecificData.Prefix != "":
		outputAlias = connData.ProviderSpecificData.Prefix
	case connData.Prefix != "":
		outputAlias = connData.Prefix
	case isCompatibleProviderID(providerID):
		// Older dashboard builds created the connection without copying the
		// node's prefix into providerSpecificData. The node row still owns the
		// public alias, so publish that instead of the internal node id. The
		// disabled-model gate below checks staticAlias as well, which keeps
		// lists written under the old node-id spelling effective.
		if prefix := nodePrefixes[providerID]; prefix != "" {
			outputAlias = prefix
		}
	}

	ids := connData.EnabledModels()
	// Azure deployment pools publish the pooled deployment names as the
	// connection's model ids (upstream buildModelsList, 0641ab75): the
	// deployment IS the model on this provider.
	if providerID == "azure" {
		var sharedPSD shared.ConnectionData
		if conn != nil && conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &sharedPSD)
		}
		if pool := providers.GetAzureDeploymentPool(sharedPSD.ProviderSpecificData); len(pool) > 0 {
			ids = pool
		}
	}
	hasExplicitEnabledModels := len(ids) > 0
	var pinnedSet map[string]bool
	if hasExplicitEnabledModels {
		pinnedSet = make(map[string]bool, len(ids)*4)
		for _, raw := range ids {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			pinnedSet[trimmed] = true
			bare := stripModelPrefix(trimmed, outputAlias, staticAlias, providerID)
			pinnedSet[bare] = true
			pinnedSet[outputAlias+"/"+bare] = true
			pinnedSet[staticAlias+"/"+bare] = true
			pinnedSet[providerID+"/"+bare] = true
		}
	}

	// Upstream: a live catalog replaces the static one only when the operator
	// has not pinned enabledModels on the connection. A nil conn is the
	// noAuth fake connection (upstream's {id: "noauth"} placeholder): it has
	// no data to parse and no credentials, so it goes straight to static.
	liveByID := make(map[string]LiveModel)
	if len(ids) == 0 && conn != nil {
		for _, live := range h.resolveLiveCatalog(ctx, conn, &sharedData, providerID) {
			liveByID[live.ID] = live
			ids = append(ids, live.ID)
		}
	}
	if len(ids) == 0 && !isCompatibleProviderID(providerID) {
		ids = providers.GetProviderModels(staticAlias)
		if len(ids) == 0 {
			ids = providers.GetProviderModels(outputAlias)
		}
	}

	if vibeMistral && !hasExplicitEnabledModels {
		// The reference gateway publishes chat models only, plus a clone of
		// each target under its gateway-only alias. Upstream aliases that
		// carry the same name are dropped before the clones are added.
		chatIDs := make([]string, 0, len(ids))
		for _, id := range ids {
			if providers.IsMistralVibeAlias(id) {
				continue
			}
			if live, ok := liveByID[id]; ok && live.CompletionChat != nil && !*live.CompletionChat {
				delete(liveByID, id)
				continue
			}
			chatIDs = append(chatIDs, id)
		}
		ids = chatIDs
		if len(ids) == 0 {
			// No live feed (or no chat models in it): use the tested model
			// set from the reference gateway's README.
			ids = append(ids, providers.MistralVibeCanonicalModels...)
		}
		for _, alias := range providers.MistralVibeAliases {
			targetPresent := false
			for _, id := range ids {
				if id == alias.Target {
					targetPresent = true
					break
				}
			}
			if !targetPresent {
				continue
			}
			ids = append(ids, alias.Alias)
			if live, ok := liveByID[alias.Target]; ok {
				clone := live
				clone.ID = alias.Alias
				clone.Name = alias.Alias
				liveByID[alias.Alias] = clone
			}
		}
	}

	merged := make([]string, 0, len(ids))
	seenID := make(map[string]bool, len(ids))
	typedCustom := make(map[string]bool, len(ids))
	typedCustomLimits := make(map[string][2]int)
	// Upstream strips the outputAlias/staticAlias/providerId qualifier from
	// operator-entered ids (enabledModels, alias targets) and from custom rows
	// it does not — that is why `openrouter/openrouter/free` stays
	// double-prefixed upstream. Upstream runs catalog ids through that same
	// strip: its rawModelIds are built from the static registry and the live
	// /models feed alike, then every entry loses the qualifier
	// (src/app/api/v1/models/route.js, `rawModelIds` → qualifier strip). This
	// path deliberately diverges and publishes catalog ids verbatim, because
	// they are the upstream provider's own spelling: NVIDIA serves
	// `nvidia/nemotron-3-ultra-550b-a55b` beside `stepfun-ai/step-5-preview`,
	// so the upstream-style strip published
	// `nvidia/nemotron-3-ultra-550b-a55b` — an id no provider answers.
	// Resolution splits a client id at the first slash, so that spelling
	// forwarded the bare `nemotron-3-…` and drew a 404. appendStaticModel and
	// appendLooseCustomModels already publish verbatim; this path now agrees
	// with them, and the live feed's own token limits finally match the
	// published id they were fetched for.
	add := func(raw string, fromCustom, fromCatalog bool) {
		modelID := strings.TrimSpace(raw)
		if !fromCustom && !fromCatalog {
			modelID = stripModelPrefix(modelID, outputAlias, staticAlias, providerID)
		}
		if modelID == "" || seenID[modelID] {
			return
		}
		seenID[modelID] = true
		typedCustom[modelID] = fromCustom
		merged = append(merged, modelID)
	}
	// A pinned enabledModels list is operator-entered; without one the ids
	// above came from the live feed or the static registry, so they are
	// catalog ids.
	catalogSourced := !hasExplicitEnabledModels
	for _, raw := range ids {
		add(raw, false, catalogSourced)
	}
	// Custom models registered for this provider. Upstream matches
	// alias === staticAlias || outputAlias || providerId.
	for _, key := range []string{staticAlias, outputAlias, providerID} {
		for _, cm := range customs[key] {
			if !isLLMCustomModel(cm.Type) {
				continue
			}
			// When connection explicitly pins enabledModels, custom models outside
			// the pin must not bypass the whitelist.
			if hasExplicitEnabledModels {
				cmID := strings.TrimSpace(cm.ID)
				bare := stripModelPrefix(cmID, outputAlias, staticAlias, providerID)
				if !pinnedSet[cmID] && !pinnedSet[bare] && !pinnedSet[key+"/"+bare] {
					continue
				}
			}
			// Upstream resolves custom-model capabilities from the saved caps,
			// so publish them before the capability lookup below.
			h.registerCustomModelCaps(outputAlias, key, cm)
			cmCtxLen, cmMaxOut := declaredTokenLimits(cm)
			typedCustomLimits[cm.ID] = [2]int{cmCtxLen, cmMaxOut}
			add(cm.ID, true, false)
		}
	}
	// Legacy alias targets pointing at this provider.
	for _, target := range aliases {
		if strings.HasPrefix(target, outputAlias+"/") ||
			strings.HasPrefix(target, staticAlias+"/") ||
			strings.HasPrefix(target, providerID+"/") {
			if hasExplicitEnabledModels {
				targetTrimmed := strings.TrimSpace(target)
				bare := stripModelPrefix(targetTrimmed, outputAlias, staticAlias, providerID)
				if !pinnedSet[targetTrimmed] && !pinnedSet[bare] {
					continue
				}
			}
			add(target, false, false)
		}
	}

	for _, modelID := range merged {
		if isDisabled(outputAlias, modelID) || isDisabled(staticAlias, modelID) || isDisabled(providerID, modelID) {
			continue
		}
		// Upstream resolves kind from the custom row's own type, then the
		// registry entry's declared kind, and only then falls back to the id
		// heuristic (modelKind → staticModelKindById → inferKindFromUnknownModelId).
		if !isLLMModelEntry(outputAlias, staticAlias, providerID, modelID, typedCustom[modelID]) {
			continue
		}
		fullID := outputAlias + "/" + modelID
		if seen[fullID] {
			continue
		}
		seen[fullID] = true

		declaredCtxLen, declaredMaxOut := typedCustomLimits[modelID][0], typedCustomLimits[modelID][1]

		live, hasLive := liveByID[modelID]

		ctxLen, maxOut := declaredCtxLen, declaredMaxOut
		// A custom gateway's catalog entry is keyed by its public prefix, not
		// by the node's storage id the caps chain is addressed with (upstream
		// decolua/9router#a0cf3dd6 catalogProvider). It runs before that chain
		// so the substring table's floor cannot claim the gap first.
		ctxLen, maxOut = fillCatalogLimitsByPrefix(ctxLen, maxOut, fullID)
		// A live catalogue that states its own limits outranks every static
		// table: it describes the exact model this account may run, down to
		// the window the provider will actually accept. Kiro's resolver only
		// publishes a capability block, so it keeps upstream's behaviour of
		// reporting the table default (see the branch below).
		if hasLive && live.LimitsAuthoritative {
			if ctxLen == 0 {
				ctxLen = live.ContextLength
			}
			if maxOut == 0 {
				maxOut = live.MaxOutput
			}
		}
		// Anything the operator did not declare comes from the same chain that
		// fills `capabilities` (per-model caps → catalog → substring table), so
		// context_length / max_completion_tokens can never disagree with it.
		caps := providers.GetCapabilitiesDetailForModel(providerID, modelID)
		if caps.ContextWindow > 0 && ctxLen == 0 {
			ctxLen = caps.ContextWindow
		}
		if maxOut == 0 {
			maxOut = caps.MaxOutput
		}
		// A custom gateway's catalog entry is keyed by its public prefix, not
		// by the node's storage id the caps chain used (upstream catalogProvider).
		// It runs before the substring table so the table's floor cannot claim
		// the gap first.
		ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID, fullID)
		// A live resolver may publish its own capability block (kiro does:
		// {thinking, agentic}). Upstream then uses that block verbatim and
		// fills the window from the static fallback, so a kiro model reports
		// context_length from the table default rather than the live payload.
		if hasLive && live.Capabilities != nil {
			data = append(data, ModelInfoObject{
				ID:                  fullID,
				Object:              "model",
				OwnedBy:             outputAlias,
				Capabilities:        live.Capabilities,
				ContextLength:       optionalTokenLimit(ctxLen),
				MaxCompletionTokens: optionalTokenLimit(maxOut),
				Pricing:             pricing.BuildOpenRouterPricing(outputAlias, modelID),
			})
			continue
		}
		// Live catalogs (grok-cli) publish limits the static table may not
		// know; use them when it has nothing to say.
		if hasLive {
			if ctxLen == 0 {
				ctxLen = live.ContextLength
			}
			if maxOut == 0 {
				maxOut = live.MaxOutput
			}
		}
		data = append(data, ModelInfoObject{
			ID:                  fullID,
			Object:              "model",
			OwnedBy:             outputAlias,
			Capabilities:        &caps,
			ContextLength:       optionalTokenLimit(ctxLen),
			MaxCompletionTokens: optionalTokenLimit(maxOut),
			ThinkingLevels:      providers.GetThinkingLevels(providerID, modelID),
			Pricing:             pricing.BuildOpenRouterPricing(outputAlias, modelID),
		})
	}
	return data
}
