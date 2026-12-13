package chat

import (
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
)

// Custom model rows: the operator-registered entries under a provider alias.
// Publishing them, registering the capability flags they declare, and resolving
// their token limits are one concern, so they sit together rather than inside
// the catalog builders.

// appendLooseCustomModels lists custom models on a fresh install (upstream
// lists every llm-typed custom row when there are no connections at all).
func (h *ChatHandler) appendLooseCustomModels(
	data []ModelInfoObject,
	seen map[string]bool,
	disabled map[string]map[string]bool,
	filterConnected bool,
	usable map[string]bool,
) []ModelInfoObject {
	prefixMap := h.providerNodePrefixMap()
	customs := h.customModelsByProvider()
	alive := h.aliveAliases()
	for providerID, list := range customs {
		if !alive[providerID] {
			continue
		}
		// A custom row whose alias names no live provider is an orphan: the
		// node it pointed at was deleted, or a backup restored rows for a
		// gateway that no longer exists. Upstream never advertises them —
		// buildConnectedProviderIds only emits models for aliases backed by
		// an active connection — and a request for one fails with "no active
		// connections for provider" anyway, so listing it only pollutes the
		// picker. Measured on a real database: 1504 uuid-prefixed rows, all
		// orphaned, went from advertised to hidden.
		if filterConnected && !isUsableProvider(providerID, usable) {
			continue
		}
		// Custom rows are keyed by provider, so this loop is the second way a
		// hidden provider can reach the listing: the static dump above skips it,
		// but an operator-pinned custom model on mimo-free would still publish
		// `mimo-free/<id>` under ?all=1 and on a fresh install.
		if hiddenProvider(providerID) {
			continue
		}
		prefix := providerID
		if mapped, ok := prefixMap[providerID]; ok && mapped != "" {
			prefix = mapped
		}
		for _, cm := range list {
			if !isLLMCustomModel(cm.Type) {
				continue
			}
			if disabled[providerID][cm.ID] || disabled[prefix][cm.ID] {
				continue
			}
			h.registerCustomModelCaps(prefix, providerID, cm)
			// Upstream filters custom rows on their own `type` only — the id
			// heuristic is never applied to a custom model.
			fullID := prefix + "/" + cm.ID
			if seen[fullID] {
				continue
			}
			seen[fullID] = true
			ctxLen, maxOut := declaredTokenLimits(cm)
			caps := providers.GetCapabilitiesDetailForModel(prefix, cm.ID)
			if caps.ContextWindow > 0 && ctxLen == 0 {
				ctxLen = caps.ContextWindow
			}
			if maxOut == 0 {
				maxOut = caps.MaxOutput
			}
			ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, fullID, cm.ID)
			data = append(data, ModelInfoObject{
				ID:                  fullID,
				Object:              "model",
				OwnedBy:             prefix,
				Capabilities:        &caps,
				ContextLength:       optionalTokenLimit(ctxLen),
				MaxCompletionTokens: optionalTokenLimit(maxOut),
				ThinkingLevels:      providers.GetThinkingLevels(prefix, cm.ID),
				Pricing:             pricing.BuildOpenRouterPricing(prefix, cm.ID),
			})
		}
	}
	return data
}

// registerCustomModelCaps publishes the capability flags and token limits
// saved on a custom model so capability lookups elsewhere see them, like
// upstream customModelCaps.
func (h *ChatHandler) registerCustomModelCaps(prefix, providerID string, cm *db.CustomModel) {
	ctxLen, maxOut := declaredTokenLimits(cm)
	if len(cm.Caps) == 0 && ctxLen == 0 && maxOut == 0 {
		return
	}
	var caps providers.Capabilities
	if cm.Caps["vision"] {
		caps.Vision = true
	}
	if cm.Caps["reasoning"] {
		caps.Reasoning = true
	}
	if cm.Caps["search"] {
		caps.Search = true
	}
	if cm.Caps["tools"] {
		caps.Tools = true
	}
	if cm.Caps["image"] || cm.Caps["imageOutput"] {
		caps.ImageOutput = true
	}
	if cm.Caps["audio"] {
		caps.AudioInput = true
	}
	caps.ContextWindow = ctxLen
	caps.MaxOutput = maxOut
	providers.SetCustomModelCaps(prefix, cm.ID, caps)
	if prefix != providerID {
		providers.SetCustomModelCaps(providerID, cm.ID, caps)
	}
}

// declaredTokenLimits reads the limits the operator set on a custom model
// row. Zero means "not declared" and hands the decision back to the substring
// table, so a row saved before these fields existed keeps behaving exactly as
// it did.
func declaredTokenLimits(cm *db.CustomModel) (contextWindow int, maxOutput int) {
	if cm == nil {
		return 0, 0
	}
	return cm.ContextWindow, cm.MaxOutput
}

// declaredTokenLimitsFor returns the limits a custom model row declared for
// one provider/model pair. The row is addressed by the alias the client sees
// or by the provider node's storage id, since a custom row is keyed by the
// latter while /v1/models publishes it under the former. Returns (0, 0) when
// nothing was declared, which hands the decision back to the substring table.
func (h *ChatHandler) declaredTokenLimitsFor(provider, modelID string) (contextWindow int, maxOutput int) {
	if h.Repo == nil || modelID == "" || provider == "" {
		return 0, 0
	}
	bare := modelID
	if _, after, ok := strings.CutLast(modelID, "/"); ok {
		bare = after
	}
	customs := h.customModelsByProvider()
	keys := []string{provider}
	if node, _, err := h.Repo.GetProviderNodeByPrefix(provider); err == nil && node != nil {
		keys = append(keys, node.ID)
	}
	for _, key := range keys {
		for _, cm := range customs[key] {
			if cm.ID == bare {
				return declaredTokenLimits(cm)
			}
		}
	}
	return 0, 0
}

// fillTokenLimitGaps completes a (context, output) pair from the substring
// token table. It only runs after the capability chain, so it fills a gap the
// chain left (e.g. an operator declared only the window) and never overrides a
// value the capabilities already report.
func fillTokenLimitGaps(ctxLen, maxOut int, ids ...string) (int, int) {
	for _, id := range ids {
		if ctxLen != 0 && maxOut != 0 {
			break
		}
		tableCtx, tableMax := providers.GetModelTokenLimits(id)
		if ctxLen == 0 {
			ctxLen = tableCtx
		}
		if maxOut == 0 {
			maxOut = tableMax
		}
	}
	return ctxLen, maxOut
}

// fillCatalogLimitsByPrefix fills a zero limit from the models.dev catalog
// addressed by the prefix the client used. A custom gateway's catalog entry is
// keyed by that public prefix — the node's storage id has no catalog entry of
// its own — so the caps chain keyed on the storage id misses it and the model
// publishes the substring table's floor instead of the declared limits
// (upstream decolua/9router#a0cf3dd6). Only zeros are filled, so a registry
// provider whose chain already answered is untouched.
func fillCatalogLimitsByPrefix(ctxLen, maxOut int, requestedModel string) (int, int) {
	if (ctxLen != 0 && maxOut != 0) || requestedModel == "" {
		return ctxLen, maxOut
	}
	prefix, rest, ok := strings.Cut(requestedModel, "/")
	if !ok || prefix == "" || rest == "" {
		return ctxLen, maxOut
	}
	catalogCtx, catalogMax := providers.GetCatalogLimits(prefix, rest)
	if ctxLen == 0 {
		ctxLen = catalogCtx
	}
	if maxOut == 0 {
		maxOut = catalogMax
	}
	return ctxLen, maxOut
}

// optionalTokenLimit boxes a token limit for ModelInfoObject: a non-positive
// value is "nothing known", which the entry omits rather than publishes.
func optionalTokenLimit(limit int) *int {
	if limit <= 0 {
		return nil
	}
	return &limit
}
