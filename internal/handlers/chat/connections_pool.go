package chat

import (
	"context"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// excludedFrom reads the exclusion set callers pass as an optional variadic.
func excludedFrom(excludePools []map[string]bool) map[string]bool {
	if len(excludePools) == 0 {
		return nil
	}
	return excludePools[0]
}

// ResolveProviderProxyPoolID returns the provider-level pool one attempt should
// use. excludePools carries the pools already refused during this turn, so a
// rotated attempt never lands back on an egress that just failed.
//
// Callers inside the request path use resolveProviderProxyPoolID with the
// request context, so the settings row is read once per request; this wrapper
// is for callers that hold no context (dashboard probes, tests).
func (h *ChatHandler) ResolveProviderProxyPoolID(provider string, excludePools ...map[string]bool) string {
	id, _ := h.resolveProviderProxyPoolID(context.Background(), provider, excludedFrom(excludePools))
	return id
}

// resolveProviderProxyPoolID is ResolveProviderProxyPoolID with the sentinel:
// errNoUsablePool means the pool binding was dropped on purpose (direct
// attempt), not that the provider is unusable.
func (h *ChatHandler) resolveProviderProxyPoolID(ctx context.Context, provider string, excluded map[string]bool) (string, error) {
	return h.resolveProviderProxyPoolIDFrom(provider, excluded, h.settingsForRequest(ctx))
}

// resolveProviderProxyPoolIDFrom is resolveProviderProxyPoolID against an
// already-read settings row.
//
// The pool walk advances once per egress, and a bulk-imported pool is one
// row per proxy, so re-reading settings per step is 1+N statements over a
// pool that can hold hundreds of entries (AGENTS.md §4.A). The walk reads the
// row once and passes it down.
func (h *ChatHandler) resolveProviderProxyPoolIDFrom(
	provider string,
	excluded map[string]bool,
	settings *db.SettingsData,
) (string, error) {
	if settings == nil || settings.ProviderStrategies == nil {
		return "", nil
	}
	var singleID, rotate string
	for _, p := range providerStrategyKeys(provider) {
		if strat, ok := settings.ProviderStrategies[p]; ok {
			if singleID == "" && strat.ProxyPoolID != "" && strat.ProxyPoolID != "__none__" {
				singleID = strat.ProxyPoolID
			}
			if rotate == "" && db.IsProxyPoolRotation(strat.ProxyRotateStrategy) {
				rotate = strat.ProxyRotateStrategy
			}
		}
	}
	// Pool rotation is a NoAuth-provider feature: the provider card offers it
	// only inside its `isNoAuth` block, and there `rotateStrategy` holds a POOL
	// rotation. On a keyed provider the same key holds ACCOUNT rotation, so
	// honouring it by default would send that provider's egress through pools
	// its operator never configured. The exception is a live exclusion set: the
	// loop only fills it after an OpenCode free-tier refusal, and rotating to
	// the next egress is exactly the fix for that refusal.
	if rotate != "" && (providers.IsNoAuthProvider(provider) || len(excluded) > 0) {
		id, rotErr := h.rotatedActiveProxyPoolWithin(provider, rotate, excluded)
		if rotErr != nil {
			return "", rotErr
		}
		if id != "" {
			return id, nil
		}
	}
	if excluded[singleID] {
		return "", errNoUsablePool
	}
	return singleID, nil
}

// poolRotationCursors holds one round-robin cursor per provider. A single
// shared counter let one provider's traffic advance another's, so a provider
// with a different number of active pools skipped positions.
var poolRotationCursors sync.Map // map[string]*atomic.Uint64

// rotatedActiveProxyPool picks the next pool for a provider under a rotation
// strategy. The cursor is that provider's own round-robin position, so two
// providers rotating at once advance independently.
//
// A pool with no URL is excluded upstream: it cannot serve a request, and
// selecting it would hand a share of the traffic to a pool the resolver then
// refuses.
func (h *ChatHandler) rotatedActiveProxyPool(provider, strategy string, excludePools ...map[string]bool) string {
	id, _ := h.rotatedActiveProxyPoolWithin(provider, strategy, excludedFrom(excludePools))
	return id
}

// rotatedActiveProxyPoolWithin is rotatedActiveProxyPool with the exclusion set
// applied before the cursor moves: an excluded pool is never a candidate, so
// the rotation walks only egresses this turn has not tried yet.
func (h *ChatHandler) rotatedActiveProxyPoolWithin(provider, strategy string, excluded map[string]bool) (string, error) {
	if h.Repo == nil {
		return "", nil
	}
	allIDs := h.Repo.ActivePoolIDs()
	if len(allIDs) == 0 {
		return "", nil
	}

	hasCooling := hasProxyCooldownSupport(provider)
	now := time.Now()

	if strings.ToLower(strings.TrimSpace(strategy)) == "random" {
		usable := make([]string, 0, len(allIDs))
		fresh := make([]string, 0, len(allIDs))
		for _, id := range allIDs {
			if excluded[id] {
				continue
			}
			usable = append(usable, id)
			if !hasCooling || !poolCoolingDown(provider, id, now) {
				fresh = append(fresh, id)
			}
		}
		if len(usable) == 0 {
			return "", errNoUsablePool
		}
		if len(fresh) > 0 {
			return fresh[rand.IntN(len(fresh))], nil
		}
		return usable[rand.IntN(len(usable))], nil
	}

	// Keyed on the resolved alias so `oc` and `opencode` share one cursor: they
	// are the same provider and must advance together.
	//
	// Scan forward over the stable allIDs list from the cursor position rather
	// than indexing into a pre-filtered slice: removing an excluded or cooled
	// entry from a filtered slice shifts every subsequent index by -1 while the
	// cursor also advances by +1, skipping every second pool.
	raw, _ := poolRotationCursors.LoadOrStore(providers.ResolveAlias(provider), new(atomic.Uint64))
	cursor := raw.(*atomic.Uint64)
	n := uint64(len(allIDs))

	// Claim the starting position with Add(1)-1, never Load followed by a later
	// Store: Load/Store is a read-then-write, so two concurrent callers read the
	// same cursor and both hand back the pool that one of them should have
	// taken. Add(1)-1 gives every caller its own index, which is what makes the
	// rotation advance under concurrency at all.
	start := cursor.Add(1) - 1

	// Pass 1: pick the next unexcluded, non-cooling pool in exact 1-by-1 order.
	if hasCooling {
		for offset := uint64(0); offset < n; offset++ {
			id := allIDs[(start+offset)%n]
			if excluded[id] || poolCoolingDown(provider, id, now) {
				continue
			}
			advancePoolCursorPast(cursor, start+offset+1)
			return id, nil
		}
	}

	// Pass 2: either provider has no cooldown tracking or every unexcluded pool
	// is currently cooling — pick the next unexcluded pool in 1-by-1 order.
	for offset := uint64(0); offset < n; offset++ {
		id := allIDs[(start+offset)%n]
		if excluded[id] {
			continue
		}
		advancePoolCursorPast(cursor, start+offset+1)
		return id, nil
	}

	return "", errNoUsablePool
}

// advancePoolCursorPast records that every position below target has been
// considered, so the next request starts at the first pool this one did not
// look at rather than re-scanning a run of parked egresses.
//
// It only ever moves the cursor forward. The claim above already advanced it by
// one, and a slower caller whose scan landed earlier must not pull the cursor
// back over positions a faster caller has since consumed — that would hand the
// same pool out twice, which is the bug this exists to prevent.
func advancePoolCursorPast(cursor *atomic.Uint64, target uint64) {
	for {
		current := cursor.Load()
		if current >= target || cursor.CompareAndSwap(current, target) {
			return
		}
	}
}

// providerStrategyKeys lists the settings keys a provider's pool may be stored
// under, most specific first: the id as given, its dashboard alias, and the
// keys of the provider that shares its upstream account pool.
func providerStrategyKeys(provider string) []string {
	keys := []string{provider}
	seen := map[string]bool{provider: true}
	add := func(key string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	add(providers.GetProviderAlias(provider))
	if canon := providers.ResolveAlias(provider); canon != "" {
		add(canon)
		add(providers.GetProviderAlias(canon))
	}
	// cline and clinepass are one upstream account pool, and the dashboard
	// publishes cline as "cl" while clinepass keeps its own id, so both keys
	// must be reachable from either side.
	if counterpart := proxyPoolCounterpart(provider); counterpart != "" {
		add(counterpart)
		add(providers.GetProviderAlias(counterpart))
	}
	return keys
}

// connRotationStrategy resolves which connection-rotation strategy applies to a
// provider, for the code paths that rotate accounts.
//
// A NoAuth provider is the case that needs care: its card writes pool rotation
// to `rotateStrategy` and account rotation to `fallbackStrategy`, and both land
// in the same stored entry. Reading RotateStrategy there would let the operator
// rotate pools and silently start rotating connections too, so for those
// providers only `fallbackStrategy` is trusted. Keyed providers keep the
// original read, where `rotateStrategy` genuinely is the connection strategy.
func connRotationStrategy(settings *db.SettingsData, provider string) db.ProviderStrategy {
	strat := db.ProviderStrategy{}
	hasStrat := false
	if settings != nil && settings.ProviderStrategies != nil {
		if s, ok := settings.ProviderStrategies[provider]; ok {
			strat, hasStrat = s, true
		}
	}
	if providers.IsNoAuthProvider(provider) {
		strat.RotateStrategy = strat.ConnRotateStrategy
	}
	if settings != nil && (!hasStrat || strat.RotateStrategy == "") {
		if settings.FallbackStrategy != "" && settings.FallbackStrategy != "fill-first" {
			strat.RotateStrategy = settings.FallbackStrategy
			strat.StickyLimit = settings.StickyRoundRobinLimit
		}
	}
	return strat
}

// proxyPoolCounterpart returns the provider that shares a pool with this one
// upstream (cline and clinepass are the same upstream account pool), so an
// assignment made on one applies to the other.
func proxyPoolCounterpart(provider string) string {
	switch provider {
	case "cline":
		return "clinepass"
	case "clinepass":
		return "cline"
	}
	return ""
}

// applyProviderProxyPool binds a provider-level pool to a connection that has
// none of its own. An explicit per-connection binding wins unless that pool is
// in the turn's exclusion set: the bound egress just refused, so retrying it
// would loop. With every pool excluded the binding is dropped and the attempt
// goes direct (errNoUsablePool), which keeps the failover loop moving.
func (h *ChatHandler) applyProviderProxyPool(ctx context.Context, connData *ConnectionData, provider string, excludePools ...map[string]bool) {
	if connData == nil {
		return
	}
	excluded := excludedFrom(excludePools)
	if connData.ProxyPoolID != "" {
		if !excluded[connData.ProxyPoolID] {
			return
		}
		connData.ProxyPoolID = ""
	}
	if poolID, _ := h.resolveProviderProxyPoolID(ctx, provider, excluded); poolID != "" {
		connData.ProxyPoolID = poolID
	}
}
