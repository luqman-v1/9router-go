package providers

import (
	"slices"
	"strings"
	"sync"
	"unique"
)

var (
	capsCacheMu sync.RWMutex
	capsCache   = make(map[unique.Handle[string]]Capabilities)
)

// capsCacheMax bounds capsCache the way tokenLimitsCacheMax bounds its
// sibling: the cache is keyed by provider+model strings from client-controlled
// request paths, so a scanner sending distinct ids must not grow it unbounded.
const capsCacheMax = 20000

// storeCapsCache inserts res under key, resetting the map wholesale at the
// cap (the same guard caps_token_limits.go keeps on tokenLimitsCache).
func storeCapsCache(key unique.Handle[string], res Capabilities) {
	capsCacheMu.Lock()
	if len(capsCache) >= capsCacheMax {
		capsCache = make(map[unique.Handle[string]]Capabilities, capsCacheMax)
	}
	capsCache[key] = res
	capsCacheMu.Unlock()
}

var (
	customCapsMu sync.RWMutex
	customCaps   = map[string]Capabilities{}
)

// InvalidateCapabilitiesCache resets the cached model capabilities.
func InvalidateCapabilitiesCache() {
	capsCacheMu.Lock()
	capsCache = make(map[unique.Handle[string]]Capabilities)
	capsCacheMu.Unlock()
	tokenLimitsCacheMu.Lock()
	tokenLimitsCache = make(map[unique.Handle[string]][2]int)
	tokenLimitsCacheMu.Unlock()
}

// SetCustomModelCaps registers caps for a custom model (provider/model).
//
// A model id the provider's static registry catalog already owns is refused
// here: the catalog is what the gateway advertises for a known model (context
// window, max output, modality flags), and a custom row saved under the same id
// must not replace those numbers. The refusal lives at this one writer so that
// every publisher obeys it — GET /v1/models and /api/models/caps both call this
// — instead of each route remembering to filter its own input first. The map is
// process-wide, so publishing on the wrong route used to change every later
// capability read for the lifetime of the process.
func SetCustomModelCaps(provider, model string, caps Capabilities) {
	if staticCatalogOwnsModel(provider, model) {
		return
	}
	key := provider + "||" + model
	customCapsMu.Lock()
	customCaps[key] = caps
	// also store base model variant
	base := model
	if _, after, ok := strings.CutLast(model, "/"); ok {
		base = after
	}
	if base != model {
		customCaps[provider+"||"+base] = caps
	}
	customCapsMu.Unlock()
	// Invalidate cache so new caps are picked up
	InvalidateCapabilitiesCache()
}

// staticCatalogOwnsModel reports whether the static registry catalog for
// provider already lists model. GetProviderModels resolves provider aliases
// itself ("ocz" finds the opencode-zen catalog), and a provider-qualified id
// ("ocz/mimo-v2.6-flash-free") is matched by its bare id as well, mirroring the
// two keys SetCustomModelCaps writes. A provider node prefix has no static
// catalog, so nothing published under one is refused.
func staticCatalogOwnsModel(provider, model string) bool {
	ids := GetProviderModels(provider)
	if len(ids) == 0 {
		return false
	}
	if _, base, ok := strings.CutLast(model, "/"); ok {
		return slices.Contains(ids, model) || slices.Contains(ids, base)
	}
	return slices.Contains(ids, model)
}

// GetCustomModelCaps returns custom caps if present.
func GetCustomModelCaps(provider, model string) (Capabilities, bool) {
	key := provider + "||" + model
	customCapsMu.RLock()
	caps, ok := customCaps[key]
	customCapsMu.RUnlock()
	if ok {
		return caps, true
	}
	// try base model
	if _, after, ok := strings.CutLast(model, "/"); ok {
		base := after
		customCapsMu.RLock()
		caps, ok = customCaps[provider+"||"+base]
		customCapsMu.RUnlock()
		return caps, ok
	}
	return Capabilities{}, false
}

// ClearCustomModelCaps clears all custom caps (for tests).
func ClearCustomModelCaps() {
	customCapsMu.Lock()
	customCaps = map[string]Capabilities{}
	customCapsMu.Unlock()
	InvalidateCapabilitiesCache()
}

// jailbreakNameMarkers are the tokens a model id carries when the model is
// sold as uncensored. They are matched as a hyphen/underscore-delimited
// segment, not a substring: "unrestricted" inside "unrestrictedly-fast" is a
// false positive, and a bare "jail" is not a marker at all.
var jailbreakNameMarkers = []string{
	"uncensored",
	"unrestricted",
	"unfiltered",
	"jailbreak",
	"jailbroken",
	"nsfw",
	"nofilter",
}

// jailbreakNamePairs are two-token markers: the id spells them as two
// hyphen-delimited segments ("no-filter"), so a single-segment comparison
// never sees them. Both segments must be adjacent and in order.
var jailbreakNamePairs = [][2]string{
	{"no", "filter"},
	{"no", "moderation"},
	{"no", "limits"},
}

// IsJailbreakModel reports whether a model id names itself uncensored.
//
// This is the fallback half of the Jailbreak capability: an operator who never
// opened the Add Custom Model dialog still gets the chip lit on a model whose
// id already says what it is. The explicit flag wins either way — the caller
// ORs the two — so a model marked by hand is never un-marked by a name that
// happens to contain none of these tokens.
//
// A thinking suffix ("(high)") is stripped first, because a level marker is
// not a name segment and "claude-x(high)" must not be read as a match.
func IsJailbreakModel(model string) bool {
	clean := model
	if paren := strings.IndexByte(clean, '('); paren != -1 {
		clean = strings.TrimSpace(clean[:paren])
	}
	// The bare id is what a marker would be attached to: "vendor/model-jailbreak"
	// carries it after the slash, and the vendor half is not part of the name.
	if _, after, ok := strings.CutLast(clean, "/"); ok {
		clean = after
	}
	lower := strings.ToLower(clean)
	segments := strings.FieldsFunc(lower, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == ' '
	})
	for _, seg := range segments {
		for _, marker := range jailbreakNameMarkers {
			if seg == marker {
				return true
			}
		}
	}
	for _, pair := range jailbreakNamePairs {
		for i := 0; i+1 < len(segments); i++ {
			if segments[i] == pair[0] && segments[i+1] == pair[1] {
				return true
			}
		}
	}
	return false
}
