package providers

// Token limits: the context window and the maximum output tokens a model
// declares, and the fallback chain that answers them. They are a lookup over
// the static tables plus a substring table, so they sit apart from the
// capability shape they accompany.

import (
	"strings"
	"sync"
	"unique"
)

var (
	tokenLimitsCacheMu  sync.RWMutex
	tokenLimitsCache    = make(map[unique.Handle[string]][2]int)
	tokenLimitsCacheMax = 20000
)

// GetModelTokenLimits returns the context window and maximum output tokens for a model.
func GetModelTokenLimits(model string) (contextWindow int, maxOutput int) {
	key := unique.Make(model)
	tokenLimitsCacheMu.RLock()
	if cached, ok := tokenLimitsCache[key]; ok {
		tokenLimitsCacheMu.RUnlock()
		return cached[0], cached[1]
	}
	tokenLimitsCacheMu.RUnlock()
	res := lookupModelTokenLimits(model)
	tokenLimitsCacheMu.Lock()
	if len(tokenLimitsCache) >= tokenLimitsCacheMax {
		tokenLimitsCache = make(map[unique.Handle[string]][2]int, tokenLimitsCacheMax)
	}
	tokenLimitsCache[key] = res
	tokenLimitsCacheMu.Unlock()
	return res[0], res[1]
}

// providerCapabilityKeys returns the published provider id first, then its
// canonical id. The static capability tables are keyed by canonical ids, but
// /v1/models publishes short aliases (`oc`, `cf`, ...), so an alias-only lookup
// silently skipped the provider's own limits and inherited a generic guess.
func providerCapabilityKeys(provider string) []string {
	keys := []string{provider}
	if canonical := ResolveAlias(provider); canonical != "" && canonical != provider {
		keys = append(keys, canonical)
	}
	return keys
}

// RegisterProviderTokenLimits publishes per-provider token limits resolved at
// runtime (a live catalogue), into the same table the static gateway
// declarations use, so GetCapabilitiesDetailForModel step 2 — ahead of the
// models.dev catalog and the substring floor — answers MiniMax's own numbers
// for a model the registry snapshot predates. Entries are process-wide:
// a limit MiniMax states for an id is a property of the model on that lane,
// not of the credential that happened to resolve it first.
func RegisterProviderTokenLimits(provider string, limits map[string][2]int) {
	if len(limits) == 0 {
		return
	}
	providerTokenLimitsMu.Lock()
	defer providerTokenLimitsMu.Unlock()
	key := strings.ToLower(provider)
	byModel, ok := providerTokenLimits[key]
	if !ok {
		byModel = make(map[string][2]int, len(limits))
		providerTokenLimits[key] = byModel
	}
	for model, lim := range limits {
		byModel[model] = lim
	}
}

// lookupProviderTokenLimits returns the limits a provider declares for a model,
// or (0, 0) when it declares none. It tries the published id and its canonical
// id so an alias sees the same provider-qualified declaration.
//
// A limit the provider declared in a live /models feed is read first: it is the
// same source of truth the static rows carry, fresher, and it is what the
// model will actually accept (AGENTS.md §3.E). The static rows are never
// overwritten by it — the feed result lives in its own table.
func lookupProviderTokenLimits(provider, model string) (contextWindow, maxOutput int) {
	base := model
	if _, after, found := strings.CutLast(model, "/"); found {
		base = after
	}
	if limits, ok := lookupLiveProviderTokenLimits(provider, model, base); ok {
		return limits[0], limits[1]
	}
	providerTokenLimitsMu.RLock()
	defer providerTokenLimitsMu.RUnlock()
	for _, key := range providerCapabilityKeys(provider) {
		byModel, ok := providerTokenLimits[strings.ToLower(key)]
		if !ok {
			continue
		}
		if limits, found := byModel[base]; found {
			return limits[0], limits[1]
		}
		if limits, found := byModel[model]; found {
			return limits[0], limits[1]
		}
	}
	return 0, 0
}

// Live-declared per-provider token limits.
//
// The OmniRoute context-window reconciler (src/lib/contextWindowResolver.ts)
// pins the window each model's provider declares by /models discovery ahead of
// the catalog, "so the real window wins". This table is that pin, Go-native:
// it is republished from the current feed each time discovery runs, so it
// self-heals (a model the feed no longer lists loses its entry on the next
// pass) without any stored state to reconcile.
//
// It is a separate table from providerTokenLimits on purpose: that one carries
// this repo's own static declarations (codebuddy-intl, minimax), which a
// replace-the-provider write would destroy.
var (
	liveProviderTokenLimitsMu sync.RWMutex
	liveProviderTokenLimits   = map[string]map[string][2]int{}
)

// RegisterLiveProviderTokenLimits publishes a live catalogue's per-model
// limits for a provider, replacing whatever the previous pass published for it.
// The model id is the provider's own spelling, so a feed that qualifies ids
// (`qwen/qwen4-max`) resolves against the same key the caps chain is addressed
// with.
func RegisterLiveProviderTokenLimits(provider string, limits map[string][2]int) {
	key := strings.ToLower(strings.TrimSpace(provider))
	if key == "" {
		return
	}
	liveProviderTokenLimitsMu.Lock()
	defer liveProviderTokenLimitsMu.Unlock()
	if len(limits) == 0 {
		delete(liveProviderTokenLimits, key)
		return
	}
	byModel := make(map[string][2]int, len(limits))
	for model, lim := range limits {
		byModel[model] = lim
	}
	liveProviderTokenLimits[key] = byModel
}

// lookupLiveProviderTokenLimits reads the live table, trying the qualified and
// the bare spelling under the provider id and its canonical id.
func lookupLiveProviderTokenLimits(provider, model, base string) ([2]int, bool) {
	liveProviderTokenLimitsMu.RLock()
	defer liveProviderTokenLimitsMu.RUnlock()
	for _, key := range providerCapabilityKeys(provider) {
		byModel, ok := liveProviderTokenLimits[strings.ToLower(key)]
		if !ok {
			continue
		}
		if limits, found := byModel[model]; found {
			return limits, true
		}
		if limits, found := byModel[base]; found {
			return limits, true
		}
	}
	return [2]int{}, false
}

// ClearLiveProviderTokenLimits empties the live table (for tests and for a
// provider whose credential was deleted).
func ClearLiveProviderTokenLimits() {
	liveProviderTokenLimitsMu.Lock()
	liveProviderTokenLimits = map[string]map[string][2]int{}
	liveProviderTokenLimitsMu.Unlock()
	InvalidateCapabilitiesCache()
}

// lookupCanonicalStaticLimits copies only the token limits from the canonical
// provider's static capability entry when the published alias has none. It must
// not copy thinking shape or modalities: those stay keyed by the published id,
// which is what the thinking-level fixtures assert.
func lookupCanonicalStaticLimits(provider, model string) (contextWindow, maxOutput int) {
	canonical := ResolveAlias(provider)
	if canonical == "" || canonical == provider {
		return 0, 0
	}
	pCaps, ok := providerCapabilities[canonical]
	if !ok {
		return 0, 0
	}
	baseModel := model
	if _, after, found := strings.CutLast(model, "/"); found {
		baseModel = after
	}
	if c, found := pCaps[model]; found {
		return c.ContextWindow, c.MaxOutput
	}
	if c, found := pCaps[baseModel]; found {
		return c.ContextWindow, c.MaxOutput
	}
	return 0, 0
}

func lookupModelTokenLimits(model string) [2]int {
	m := strings.ToLower(model)

	switch {
	case strings.Contains(m, "gpt-5.4-mini") || strings.Contains(m, "gpt-5.4-nano"):
		return [2]int{400000, 128000}
	case strings.Contains(m, "gpt-5.4") || strings.Contains(m, "gpt-5.5") || strings.Contains(m, "gpt-5.6") || strings.Contains(m, "gpt-6"):
		return [2]int{1050000, 128000}
	case strings.Contains(m, "deepseek-v4.1-flash") || strings.Contains(m, "deepseek-v4-flash"):
		return [2]int{1000000, 128000}
	case strings.Contains(m, "gemini-1.5") || strings.Contains(m, "gemini-2.0") || strings.Contains(m, "gemini-2.5") || strings.Contains(m, "gemini-3") || strings.Contains(m, "gemini-4") || strings.Contains(m, "gemini-argon") || strings.Contains(m, "gemini-helium") || strings.Contains(m, "glm-5.3-flash"):
		return [2]int{1048576, 65536}
	case strings.Contains(m, "grok-4.7"):
		return [2]int{500000, 500000}
	case strings.Contains(m, "grok-4.5") || strings.Contains(m, "grok-4.6"):
		return [2]int{524288, 32768}
	case strings.Contains(m, "claude-3") || strings.Contains(m, "claude-sonnet") || strings.Contains(m, "claude-opus") || strings.Contains(m, "claude-haiku"):
		return [2]int{200000, 8192}
	case strings.Contains(m, "gpt-4o") || strings.Contains(m, "gpt-4-turbo") || strings.Contains(m, "gpt-4.1") || strings.Contains(m, "gpt-5"):
		return [2]int{128000, 16384}
	case strings.Contains(m, "solar-pro") || strings.Contains(m, "longcat"):
		return [2]int{200000, 32000}
	case strings.Contains(m, "o1") || strings.Contains(m, "o3"):
		return [2]int{200000, 100000}
	case strings.Contains(m, "deepseek") || strings.Contains(m, "qwen") || strings.Contains(m, "glm") || strings.Contains(m, "kimi"):
		return [2]int{131072, 8192}
	// MiMo V2.5/V2.6 declare 1M/128k upstream (*mimo*v2.5*, *mimo*v2.6*); the
	// generic `*mimo*` row stays at 262144/131072, so only the numbered
	// families belong here.
	case strings.Contains(m, "mimo-v2.6") || strings.Contains(m, "mimo-v2.5"):
		return [2]int{1048576, 131072}
	default:
		return [2]int{128000, 4096}
	}
}
