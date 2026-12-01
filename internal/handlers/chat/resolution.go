package chat

import (
	"context"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/promptcache"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/proxy/oauth"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/thinking"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/semanticcache"
)

// NewChatHandler creates a ChatHandler with the given repository and a streaming-capable HTTP client.
// Pass a TokenSaverConfig to enable token saver features, or nil for all-off defaults.
func NewChatHandler(repo *db.Repo, ts ...*shared.TokenSaverConfig) *ChatHandler {
	executor.RegisterAll()
	oauth.RegisterAll()
	cfg := &shared.TokenSaverConfig{}
	if len(ts) > 0 && ts[0] != nil {
		cfg = ts[0]
	}
	// Timeout: 0 is required so long SSE streams are not cut short, but a
	// ResponseHeaderTimeout bounds how long we wait for the upstream to
	// start responding — closing the "accept then go silent" gap without
	// killing a stream that has already begun.
	var transport http.RoundTripper
	safeTransport := proxy.NewSafeTransport()
	transport = proxy.NewFallbackTransport(safeTransport)
	var sc *semanticcache.Cache
	if cfg != nil {
		ttl := time.Duration(cfg.SemanticCacheTTL()) * time.Minute
		maxEntries := cfg.SemanticCacheMaxEntries()
		var store semanticcache.Store
		if repo != nil && repo.RawDB() != nil {
			store = semanticcache.NewPersistentStore(repo.RawDB(), maxEntries, ttl)
		}
		sc = semanticcache.New(semanticcache.Config{
			Enabled:             cfg.SemanticCacheEnabled(),
			TTL:                 ttl,
			MaxEntries:          maxEntries,
			SimilarityThreshold: 0.95,
		}, store, cfg.SemanticCacheEnabled)
	}
	// Exact-prompt cache: keyed on an identical request body, bounded in BYTES
	// rather than entries so its footprint stays predictable on the small host
	// this gateway runs on. Constructed unconditionally, like the semantic
	// cache above: the arm condition lives in the request path
	// (PromptCacheEnabled), so an operator flipping the dashboard switch gets
	// a live cache instead of one that only appears after a restart. A cache
	// built only when the flag was already true at construction times made the
	// exact layer the one response cache a dashboard toggle could not reach.
	var pc *promptcache.Cache
	if cfg != nil {
		pc = promptcache.NewWithConfig(promptcache.Config{
			Capacity:      cfg.SemanticCacheMaxEntries(),
			TTL:           time.Duration(cfg.SemanticCacheTTL()) * time.Minute,
			MaxBytes:      promptcache.DefaultMaxBytes,
			MaxEntryBytes: promptcache.DefaultMaxEntryBytes,
		})
	}
	// Provider-level admission control. Defaults only: the breaker is
	// per-provider and the semaphore per provider:account:proxy, so neither
	// needs per-connection configuration to be useful.
	return &ChatHandler{
		Repo: repo,
		Client: &http.Client{
			Transport: transport,
			Timeout:   0, // no timeout for streaming support
		},
		TokenSaver:      cfg,
		SemanticCache:   sc,
		PromptCache:     pc,
		Resilience:      resilience.DefaultController(),
		stickyState:     make(map[string]*comboStickyState),
		SessionAffinity: NewSessionAffinityStore(10000, 2*time.Hour),
	}
}

// SetRateLimiter attaches the process-wide rate limiter so the metering path
// can reconcile a TPM reservation against the turn's real token count.
//
// It is a setter rather than a constructor argument because the limiter is
// built by the router (it needs the configured window), while the handler is
// constructed by several call sites that do not care about rate limiting.
func (h *ChatHandler) SetRateLimiter(rl *middleware.RateLimiter) {
	if h != nil {
		h.RateLimiter = rl
	}
}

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
		if combo, err := h.Repo.GetComboByName(entry); err == nil && combo != nil && combo.Models != "" {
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
					strat, sticky, judge := h.resolveComboRouting(combo.Name, combo.Strategy)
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

// normalizeWebComboSeats auto-appends /search or /fetch for bare provider names
// in webSearch and webFetch combos, preserving compatibility with legacy combo definitions.
func normalizeWebComboSeats(kind *string, seats []string) {
	if kind == nil {
		return
	}
	suffix := ""
	switch *kind {
	case "webSearch":
		suffix = "/search"
	case "webFetch":
		suffix = "/fetch"
	default:
		return
	}
	for i, seat := range seats {
		if !strings.Contains(seat, "/") {
			seats[i] = seat + suffix
		}
	}
}

// expandComboModels recursively expands combo names into concrete model leaves
// with cycle detection (visiting map) and max depth guard (max 5).
func (h *ChatHandler) expandComboModels(ctx context.Context, models []string, visiting map[string]bool, depth int) []string {
	if depth > 5 {
		return nil
	}
	var out []string
	for _, m := range models {
		if !strings.Contains(m, "/") {
			if h.Repo == nil || visiting[m] {
				continue
			}
			if combo, err := h.Repo.GetComboByName(m); err == nil && combo != nil && combo.Models != "" {
				subModels := combo.ModelNames()
				if len(subModels) == 0 {
					_ = json.Unmarshal([]byte(combo.Models), &subModels)
				}
				if len(subModels) > 0 {
					normalizeWebComboSeats(combo.Kind, subModels)
					if visiting == nil {
						visiting = make(map[string]bool, 4)
					}
					visiting[m] = true
					expanded := h.expandComboModels(ctx, subModels, visiting, depth+1)
					delete(visiting, m)
					out = append(out, expanded...)
					continue
				}
			}
			if aliasTarget, err := h.Repo.GetModelAlias(m); err == nil && aliasTarget != "" && strings.Contains(aliasTarget, "/") {
				m = aliasTarget
			} else {
				continue
			}
		}
		if len(out) == 0 || out[len(out)-1] != m {
			out = append(out, m)
		}
	}
	return out
}

// flattenComboModels recursively expands combo-name entries into concrete
// "provider/model" leaves, keeping order and deduping consecutive identical
// leaves so a nested combo can't create pointless rotation slots. Guards
// against cyclic combo references by skipping recursive cycles. Inner-combo
// strategies are not applied here; the top-level combo's strategy governs
// the flattened list.
func (h *ChatHandler) flattenComboModels(ctx context.Context, models []string) ([]string, error) {
	seen := make(map[string]bool)
	expanded := h.expandComboModels(ctx, models, seen, 0)
	if len(expanded) == 0 {
		return nil, fmt.Errorf("combo has no valid leaf models")
	}
	return expanded, nil
}

// stripModelContextMarker strips trailing [1m] marker that Claude Code appends for 1M context beta.
// Port of decolua/9router PR #3691 (open-sse/utils/modelMarkers.js).
// Claude Code sends model: "claude-opus-5[1m]" — the marker is client-side annotation, not a real model.
// It must be stripped before combo/alias/provider lookup, while anthropic-beta header still carries the capability.
func stripModelContextMarker(modelStr string) string {
	trimmed := strings.TrimSpace(modelStr)
	if len(trimmed) < 4 {
		return modelStr
	}
	// Case-insensitive check for trailing "[1m]"
	suffix := trimmed[len(trimmed)-4:]
	if strings.EqualFold(suffix, "[1m]") {
		// Only strip if it's a trailing marker, not bracket inside name
		return strings.TrimSpace(trimmed[:len(trimmed)-4])
	}
	return modelStr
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

	// 2. Check if it's a model alias (e.g., "gpt-4o" -> "openai/gpt-4o")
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

	// 3. Check if it's a combo name
	if h.Repo != nil {
		combo, err := h.Repo.GetComboByName(modelStr)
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
						strat, sticky, judge := h.resolveComboRouting(combo.Name, combo.Strategy)
						firstInfo.Strategy = strat
						firstInfo.StickyLimit = sticky
						firstInfo.JudgeModel = judge
						return firstInfo, nil
					}
				}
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
	return nil, fmt.Errorf("could not resolve model: %s", modelStr)
}

// codexOnlyModelSlug reports whether a bare model id is served only by the
// Codex backend (open-sse/services/model.js MODEL_PREFIX_PROVIDERS). These
// slugs exist on backend-api/codex/models but not on the OpenAI API, so a bare
// id from the Codex CLI's picker used to fall through to the generic gpt-*
// rule and 404 for anyone holding only a Codex OAuth account (#4405).
//
// The rules are checked in upstream's order and ahead of the generic fallback;
// plain gpt-4*, gpt-3.5* and gpt-4o* deliberately do not match.
func codexOnlyModelSlug(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	if lower == "" {
		return false
	}
	// codex-auto-review is the Codex CLI's virtual model. It carries no gpt
	// prefix, but it belongs to codex for the same reason (#4135).
	if lower == providers.CodexAutoReviewModel {
		return true
	}
	// gpt-5.<x> and gpt-6.<x>.
	if len(lower) > 7 && (strings.HasPrefix(lower, "gpt-5.") || strings.HasPrefix(lower, "gpt-6.")) {
		return true
	}
	// gpt-6-<variant>.
	if strings.HasPrefix(lower, "gpt-6-") {
		return true
	}
	return strings.HasPrefix(lower, "gpt-daybreak-") || strings.HasPrefix(lower, "gpt-reserve")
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
func (h *ChatHandler) resolveComboRouting(comboName string, fallbackStrategy string) (strategy string, stickyLimit int, judgeModel string) {
	strategy = fallbackStrategy
	if strategy == "" {
		strategy = "fallback"
	}
	stickyLimit = 1

	if h.Repo == nil {
		return strategy, stickyLimit, ""
	}

	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil {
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
