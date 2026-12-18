package chat

import (
	"context"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/thinking"
	json "encoding/json/v2"
	"fmt"
	"strings"
)

// ResolveModel resolves a model string through aliases, combos, and provider/model parsing.
// Exported so other handlers (media, responses, etc.) can resolve model names.
// ctx carries the request's per-request memos; nil resolves without them.
func (h *ChatHandler) ResolveModel(ctx context.Context, modelStr string) (*ModelInfo, error) {
	return h.resolveModel(ctx, modelStr)
}

// resolveModelWithPrefs is resolveModel plus the request-level provider
// preferences (the OpenRouter-style "provider" object): a combo's member
// list is filtered and reordered by the caller's steer, and a single-model
// request is rejected when its one provider is excluded. The zero-value
// preferences are a no-op wrapper, so the dispatch paths that carry none
// behave exactly as resolveModel does.
func (h *ChatHandler) resolveModelWithPrefs(ctx context.Context, modelStr string, prefs providerPreferences) (*ModelInfo, error) {
	info, err := h.resolveModel(ctx, modelStr)
	if err != nil || info == nil || !prefs.active() {
		return info, err
	}
	prefixToNode, nerr := h.nodePrefixToIDMap()
	if nerr != nil {
		return nil, fmt.Errorf("provider preferences cannot be enforced: %w", nerr)
	}
	if len(info.ComboModels) > 0 {
		kept, ferr := prefs.filterCandidates(info.ComboModels, prefixToNode)
		if ferr != nil {
			return nil, ferr
		}
		// The combo's primary fields describe what a client sees first —
		// the context-window lookup and the usage row read Provider/Model —
		// so they must describe the first surviving member as resolution
		// resolves it, not as the entry string spells it: a surviving
		// "bn/model" member carries the node's id and a connection, and a
		// textual split would hand the Messages/Responses setup the prefix
		// instead. Resolve it; fall back to the split only when the entry
		// no longer resolves (no active connection behind the node).
		if first := h.resolveModelEntry(ctx, kept[0]); first != nil {
			info.Provider, info.Model, info.ConnectionID = first.Provider, first.Model, first.ConnectionID
		} else {
			info.Provider, info.Model = splitProviderModel(kept[0])
			info.ConnectionID = ""
		}
		info.ComboModels = kept
		return info, nil
	}
	if serr := prefs.allowsSingle(info.Provider, info.Model, prefixToNode); serr != nil {
		return nil, serr
	}
	return info, nil
}

// resolveProviderAlias resolves a provider alias to its canonical ID.
func resolveProviderAlias(alias string) string {
	if canonical, ok := providers.ProviderAliasMap[alias]; ok {
		return canonical
	}
	return alias
}

// resolveModelEntry parses a single "provider/model" string into a ModelInfo
// without combo or alias resolution (used when iterating combo entries).
// If the entry has no "/" (i.e. it's a combo name), it resolves the combo
// and returns its first concrete model with the combined model list.
func (h *ChatHandler) resolveModelEntry(ctx context.Context, entry string) *ModelInfo {
	return h.resolveModelEntryGuarded(ctx, entry, nil, nil)
}

// resolveModelEntryGuarded is resolveModelEntry with the set of combo names
// already being expanded on this path. A combo that lists itself (directly or
// through another combo) otherwise re-enters the branch below forever and
// takes the whole process down with a stack overflow — every single-name hop
// re-queries the database, so nothing else bounds it.
func (h *ChatHandler) resolveModelEntryGuarded(ctx context.Context, entry string, visiting map[string]bool, connMap map[string]*ModelInfo) *ModelInfo {
	if !strings.Contains(entry, "/") {
		if h.Repo == nil || visiting[entry] {
			return nil
		}
		if combo, err := h.Repo.GetComboByNameForRequest(ctx, entry); err == nil && combo != nil && combo.Models != "" {
			subModels := combo.ModelNames()
			if len(subModels) == 0 {
				_ = json.Unmarshal([]byte(combo.Models), &subModels)
			}
			if len(subModels) > 0 {
				if visiting == nil {
					visiting = make(map[string]bool, 4)
				}
				visiting[entry] = true
				var first *ModelInfo
				for _, sub := range subModels {
					if info := h.resolveModelEntryGuarded(ctx, sub, visiting, connMap); info != nil {
						first = info
						break
					}
				}
				delete(visiting, entry)
				if first != nil {
					first.ComboModels = subModels
					strat, sticky, judge := h.resolveComboRouting(ctx, combo.Name, combo.Strategy)
					first.Strategy = strat
					first.StickyLimit = sticky
					first.JudgeModel = judge
					return first
				}
			}
		}
		return nil
	}
	parts := strings.SplitN(entry, "/", 2)
	prefix := parts[0]
	model := parts[1]

	if info := h.resolvePrefixProvider(ctx, prefix, model); info != nil {
		return info
	}

	if connMap != nil {
		if connInfo, ok := connMap[prefix]; ok && connInfo != nil {
			return &ModelInfo{Provider: connInfo.Provider, Model: model, ConnectionID: connInfo.ConnectionID}
		}
		normPrefix := strings.ToLower(strings.ReplaceAll(prefix, " ", "-"))
		if connInfo, ok := connMap[normPrefix]; ok && connInfo != nil {
			return &ModelInfo{Provider: connInfo.Provider, Model: model, ConnectionID: connInfo.ConnectionID}
		}
	}

	provider := resolveProviderAlias(prefix)
	if provider != prefix {
		if info := h.resolvePrefixProvider(ctx, provider, model); info != nil {
			return info
		}
		if h.Repo != nil {
			if node, _, err := h.Repo.GetProviderNodeByPrefix(prefix); err == nil && node != nil {
				conns, _ := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
				if len(conns) == 0 {
					return &ModelInfo{Provider: node.ID, Model: model}
				}
			}
		}
		return &ModelInfo{Provider: provider, Model: model}
	}

	if _, ok := providers.KnownProviders[prefix]; ok {
		return &ModelInfo{Provider: prefix, Model: model}
	}

	if connMap == nil && h.Repo != nil {
		if prov, connID, ok := h.Repo.ResolveConnectionRoutingByPrefix(prefix); ok {
			return &ModelInfo{Provider: prov, Model: model, ConnectionID: connID}
		}
	}

	return &ModelInfo{Provider: provider, Model: model}
}

// resolveModel resolves a model string through aliases, combos, and provider/model parsing.
// Returns the first concrete ModelInfo found, or an error.
func (h *ChatHandler) resolveModel(ctx context.Context, modelStr string) (*ModelInfo, error) {
	if modelStr == "" {
		return nil, fmt.Errorf("missing model")
	}
	// Strip [1m] context marker before resolution (PR #3691)
	modelStr = stripModelContextMarker(modelStr)
	// A "(level)" thinking suffix is a request override, not part of the model
	// id, so it comes off before the name is resolved against the aliases and
	// the combos — otherwise "mycombo(high)" resolves to neither.
	modelStr, _ = thinking.ParseSuffix(modelStr)

	// 1. Standard format: "provider/model"
	if strings.Contains(modelStr, "/") {
		parts := strings.SplitN(modelStr, "/", 2)
		prefix := parts[0]
		model := parts[1]

		// Check custom prefix provider node first (before built-in alias resolution shadows it, e.g. "oa" or "cc")
		if info := h.resolvePrefixProvider(ctx, prefix, model); info != nil {
			return info, nil
		}

		provider := resolveProviderAlias(prefix)
		if provider != prefix {
			if info := h.resolvePrefixProvider(ctx, provider, model); info != nil {
				return info, nil
			}
			// If the alias-resolved provider has no active connections, check if the prefix
			// matches a providerNode so errors point to the intended custom node ID.
			if h.Repo != nil {
				if node, _, err := h.Repo.GetProviderNodeByPrefix(prefix); err == nil && node != nil {
					conns, _ := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
					if len(conns) == 0 {
						return &ModelInfo{Provider: node.ID, Model: model}, nil
					}
				}
			}
		}
		return &ModelInfo{Provider: provider, Model: model}, nil
	}

	// 2. Check if it's a stored combo name. Combo routing beats an individual
	// model alias: the cited precedence (OmniRoute src/lib/modelAliasResolver.ts
	// resolveModelAliasWithSeedFallback) consults getComboByName before the alias
	// table, so an alias that answered first would hijack the combo's own name —
	// the client asked for the combo and got one unrelated model. The dashboard's
	// name guard refuses creating either once the other exists, so the only way
	// to reach the collision is an import, a backup restore or a hand-edited row,
	// and that is exactly the case a client cannot work around.
	if h.Repo != nil {
		combo, err := h.Repo.GetComboByNameForRequest(ctx, modelStr)
		if err == nil && combo != nil && combo.Models != "" {
			modelStrings := combo.ModelNames()
			if len(modelStrings) == 0 {
				_ = json.Unmarshal([]byte(combo.Models), &modelStrings)
			}
			if len(modelStrings) > 0 {
				normalizeWebComboSeats(combo.Kind, modelStrings)
				// Flatten nested combos into concrete leaves so rotation covers
				// every reachable model (a nested combo entry used to collapse to
				// its first leaf, so combo-wombo -> free-tier never rotated).
				flattened, flatErr := h.flattenComboModels(ctx, modelStrings)
				if flatErr != nil {
					return nil, flatErr
				}
				if len(flattened) > 0 {
					firstInfo := h.resolveModelEntry(ctx, flattened[0])
					if firstInfo == nil {
						firstInfo, _ = h.resolveModel(ctx, flattened[0])
					}
					if firstInfo != nil {
						firstInfo.ComboModels = flattened
						strat, sticky, judge := h.resolveComboRouting(ctx, combo.Name, combo.Strategy)
						firstInfo.Strategy = strat
						firstInfo.StickyLimit = sticky
						firstInfo.JudgeModel = judge
						return firstInfo, nil
					}
				}
			}
		}
	}

	// 3. Check if it's a model alias (e.g., "gpt-4o" -> "openai/gpt-4o"), now that
	// no combo owns the name.
	if h.Repo != nil {
		aliasTarget, err := h.Repo.GetModelAlias(modelStr)
		if err == nil && aliasTarget != "" {
			if strings.Contains(aliasTarget, "/") {
				parts := strings.SplitN(aliasTarget, "/", 2)
				prefix := parts[0]
				model := parts[1]

				if info := h.resolvePrefixProvider(ctx, prefix, model); info != nil {
					return info, nil
				}

				provider := resolveProviderAlias(prefix)
				if provider != prefix {
					if info := h.resolvePrefixProvider(ctx, provider, model); info != nil {
						return info, nil
					}
					if h.Repo != nil {
						if node, _, err := h.Repo.GetProviderNodeByPrefix(prefix); err == nil && node != nil {
							conns, _ := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
							if len(conns) == 0 {
								return &ModelInfo{Provider: node.ID, Model: model}, nil
							}
						}
					}
				}
				return &ModelInfo{
					Provider: provider,
					Model:    model,
				}, nil
			}
		}
	}

	// Codex-only GPT model slugs (open-sse/services/model.js MODEL_PREFIX_
	// PROVIDERS): these exist on backend-api/codex/models but not on the OpenAI
	// API, so a bare id from the Codex CLI's own picker used to fall through to
	// openai and 404 for anyone holding only a Codex OAuth account (#4405).
	// The rules sit ahead of the generic gpt-* fallback; plain gpt-4* / gpt-3.5*
	// / gpt-4o* stay on openai.
	//
	// After step 3 deliberately: a stored combo owns the bare id it is named
	// after, exactly as upstream orders it (src/sse/services/model.js resolves
	// the combo before the prefix inference). The cursor presets seed combos
	// named `gpt-5.2-codex` / `gpt-5.3-codex`, and running this rule first made
	// them served-yet-unrouteable.
	//
	// Outside the Repo guard so it resolves with nil Repo / an empty DB.
	if codexOnlyModelSlug(modelStr) {
		return &ModelInfo{Provider: "codex", Model: modelStr}, nil
	}

	// A bare `claude-*` id infers provider "anthropic" (API key). When no
	// anthropic connection is active but a Claude OAuth connection is, switch to
	// "claude" instead of failing with "No active credentials for provider:
	// anthropic" (upstream 29f3db11 parity, src/sse/services/model.js fallbackToClaudeOAuth).
	if strings.HasPrefix(strings.ToLower(modelStr), "claude-") {
		provider := "anthropic"
		if h.Repo != nil {
			anthropicConns, _ := h.Repo.ProviderConnectionsForRequest(ctx, "anthropic", true)
			if len(anthropicConns) == 0 {
				claudeConns, _ := h.Repo.ProviderConnectionsForRequest(ctx, "claude", true)
				if len(claudeConns) > 0 {
					provider = "claude"
				}
			}
		}
		return &ModelInfo{Provider: provider, Model: modelStr}, nil
	}

	// 3.5 Check if it's a bare provider alias (e.g., "ag" -> "antigravity")
	// Check custom prefix provider nodes first for bare alias
	if info := h.resolvePrefixProvider(ctx, modelStr, ""); info != nil {
		return info, nil
	}
	if h.Repo != nil {
		if canonical := resolveProviderAlias(modelStr); canonical != modelStr {
			if _, ok := providers.KnownProviders[canonical]; ok {
				if conns, err := h.Repo.ProviderConnectionsForRequest(ctx, canonical, true); err == nil && len(conns) > 0 {
					return &ModelInfo{Provider: canonical, Model: ""}, nil
				}
			}
		}
		if _, ok := providers.KnownProviders[modelStr]; ok {
			if conns, err := h.Repo.ProviderConnectionsForRequest(ctx, modelStr, true); err == nil && len(conns) > 0 {
				return &ModelInfo{Provider: modelStr, Model: ""}, nil
			}
		}

		// 4. Check common providers as a fallback
		for _, provider := range []string{"openai", "anthropic", "deepseek"} {
			conns, err := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
			if err == nil && len(conns) > 0 {
				return &ModelInfo{Provider: provider, Model: modelStr}, nil
			}
		}
	}
	// 5. Wildcard combo members ("provider/*" or "*"): after every registered
	// resolution has missed, an unregistered id may still be forwarded
	// literally to a provider whose connection advertises it (issue #2722).
	if info := h.resolveWildcardModel(ctx, modelStr); info != nil {
		return info, nil
	}
	return nil, fmt.Errorf("could not resolve model: %s", modelStr)
}

// resolvePrefixProvider checks if a provider name is a providerNode prefix.
// If so, it finds the matching connection and returns a pinned ModelInfo.
func (h *ChatHandler) resolvePrefixProvider(ctx context.Context, prefix string, model string) *ModelInfo {
	if h.Repo == nil {
		return nil
	}
	node, _, err := h.Repo.GetProviderNodeByPrefix(prefix)
	if err != nil || node == nil {
		return nil
	}

	conn, _, err := h.getBestConnectionWithContext(ctx, node.ID, "", nil, model)
	if err != nil || conn == nil {
		// A provider refusal is the one failure this must not swallow into a
		// bare-prefix lookup: the prefix is not a provider any connection is
		// registered under, so the client would read "no active connections for
		// provider: <prefix>" and never see the reason the node gave — an expired
		// contract, a spent lifetime quota, or a node at its own capacity.
		// Pinning the node lets the dispatch path answer with its own typed
		// refusal, which is what it does for every other caller.
		//
		// Every other failure keeps the previous behaviour: resolution falls
		// through to the bare prefix and the connection error surfaces from the
		// path that owns it.
		if _, refused := providerLimitRefusal(err); refused {
			return &ModelInfo{Provider: node.ID, Model: model}
		}
		return nil
	}

	return &ModelInfo{
		Provider:     node.ID,
		Model:        model,
		ConnectionID: conn.ID,
	}
}

// wireModelForNode rewrites a client-facing model id onto the id the node's
// upstream gateway serves. A provider node publishes its models as
// "<prefix>/<id>", and the prefix only routes the request to the node — the
// gateway beyond it has never heard of it, so forwarding the prefixed id
// verbatim answers 400 "no model endpoints" (kiro and zed strip their own
// prefixes for the same reason). Only an exact "<prefix>/" match is removed;
// a node with no prefix, a model requested unprefixed, and a registry
// provider all pass through unchanged.
func (h *ChatHandler) wireModelForNode(provider, model string) string {
	if !isCompatibleProviderID(provider) {
		return model
	}
	prefix := h.providerNodePrefixMap()[provider]
	if prefix == "" {
		return model
	}
	if rest, ok := strings.CutPrefix(model, prefix+"/"); ok {
		return rest
	}
	return model
}

// resolveComboRouting retrieves the routing strategy, sticky limit, and judge model
// for a combo, prioritizing per-combo settings, then global combo settings, then combo.Strategy.
func (h *ChatHandler) resolveComboRouting(ctx context.Context, comboName string, fallbackStrategy string) (strategy string, stickyLimit int, judgeModel string) {
	strategy = fallbackStrategy
	if strategy == "" {
		strategy = "fallback"
	}
	stickyLimit = 1

	if h.Repo == nil {
		return strategy, stickyLimit, ""
	}

	settings := h.settingsForRequest(ctx)
	if settings == nil {
		return strategy, stickyLimit, ""
	}

	if cs, ok := settings.ComboStrategies[comboName]; ok {
		if cs.Strategy != "" {
			strategy = cs.Strategy
		}
		if cs.StickyLimit > 0 {
			stickyLimit = cs.StickyLimit
		}
		judgeModel = cs.JudgeModel
		return strategy, stickyLimit, judgeModel
	}

	if settings.ComboStrategy != "" {
		strategy = settings.ComboStrategy
	}
	if settings.ComboStickyRoundRobinLimit > 0 {
		stickyLimit = settings.ComboStickyRoundRobinLimit
	}

	return strategy, stickyLimit, ""
}

// isCopilotResponsesModel reports whether a resolved GitHub Copilot model id is
// served by the Responses-native upstream (GPT-6.x / GPT-5.5+).
func isCopilotResponsesModel(provider, model string) bool {
	return executor.IsCopilotResponsesModel(provider, model)
}
