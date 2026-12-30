package chat

import (
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

const proxyCooldownEntries = 2048

const deadProxyCooldown = 5 * time.Minute

// openCodeProxyMaxCooldown is the ceiling for an OpenCode free-tier refusal
// parked against one proxy.
//
// It is deliberately its own ceiling rather than a change to maxCooldownFor,
// which caps ACCOUNT cooldowns and is shared by every provider: raising it
// there would hold rate-limited accounts out of rotation for hours on providers
// whose windows are seconds. The 2h maxResetCooldown clamp was left in place
// for accounts by e27ca52d, which recorded the mismatch — OpenCode's real
// free-tier reset is ~21.5h — as cross-provider policy rather than an OpenCode
// fix. This is that fix, scoped to the egress dimension where it belongs: it
// parks a proxy, not an account, so no other provider's behaviour changes.
//
// Six hours covers the observed refusal window with margin while staying well
// inside the ~21.5h reset, so a proxy parked by a transient burst returns the
// same day instead of being written off until tomorrow.
const openCodeProxyMaxCooldown = 6 * time.Hour

func proxyCooldownCeiling(provider string) time.Duration {
	switch provider {
	case "opencode", "opencode-go", "opencode-zen":
		return openCodeProxyMaxCooldown
	}
	return maxResetCooldown
}

func hasProxyCooldownSupport(provider string) bool {
	switch provider {
	case "opencode", "opencode-go", "opencode-zen":
		return true
	}
	return false
}

type proxyCooldownEntry struct {
	until time.Time
}

var (
	proxyCooldownsMu sync.Mutex
	proxyCooldowns   = make(map[string]proxyCooldownEntry, proxyCooldownEntries)
	poolCooldowns    = make(map[string]proxyCooldownEntry, proxyCooldownEntries)
)

// proxyCooldownKey is the map key. The separator cannot appear in a provider id
// or a URL, so two different pairs cannot collide.
//
// The provider is normalised to its canonical id first: an operator may reach
// the same upstream as "opencode", "opencode-go" or "opencode-zen", and those
// must share one cooldown entry rather than holding three parallel windows that
// each let a refused proxy back into rotation.
func proxyCooldownKey(provider, proxyURL string) string {
	return canonicalProxyProvider(provider) + "\x00" + proxyURL
}

func canonicalProxyProvider(provider string) string {
	switch provider {
	case "opencode", "opencode-go", "opencode-zen":
		return "opencode"
	}
	return provider
}

func proxyCoolingDown(provider, proxyURL string, now time.Time) bool {
	if proxyURL == "" {
		return false
	}
	proxyCooldownsMu.Lock()
	defer proxyCooldownsMu.Unlock()
	e, ok := proxyCooldowns[proxyCooldownKey(provider, proxyURL)]
	if !ok {
		return false
	}
	if !now.Before(e.until) {
		delete(proxyCooldowns, proxyCooldownKey(provider, proxyURL))
		return false
	}
	return true
}

// parkProxyCooling records that provider refused proxyURL until now.Add(d).
//
// It extends an existing window rather than shortening it, so concurrent
// refusals cannot race the deadline backwards. A non-positive d is ignored: an
// upstream that names no window must not park an egress at all.
func parkProxyCooling(provider, proxyURL string, d time.Duration, now time.Time) {
	if proxyURL == "" || d <= 0 {
		return
	}
	key := proxyCooldownKey(provider, proxyURL)
	until := now.Add(d)

	proxyCooldownsMu.Lock()
	defer proxyCooldownsMu.Unlock()

	if e, ok := proxyCooldowns[key]; ok && e.until.After(until) {
		return
	}
	if len(proxyCooldowns) >= proxyCooldownEntries {
		pruneProxyCooldownsLocked(now)
		// Pruning found nothing expired, so the map is full of live windows.
		// Evicting the soonest-expiring entry is the least harmful choice: it
		// costs at most one extra attempt on the egress that was closest to
		// being usable again, and forgetting a cooldown can never send a
		// request to an egress that was never refused.
		if len(proxyCooldowns) >= proxyCooldownEntries {
			var oldestKey string
			var oldest time.Time
			for k, e := range proxyCooldowns {
				if oldestKey == "" || e.until.Before(oldest) {
					oldestKey, oldest = k, e.until
				}
			}
			if oldestKey != "" {
				delete(proxyCooldowns, oldestKey)
			}
		}
	}
	proxyCooldowns[key] = proxyCooldownEntry{until: until}
}

func pruneProxyCooldownsLocked(now time.Time) {
	for k, e := range proxyCooldowns {
		if !now.Before(e.until) {
			delete(proxyCooldowns, k)
		}
	}
}

func resetProxyCooldownsForTest() {
	proxyCooldownsMu.Lock()
	defer proxyCooldownsMu.Unlock()
	proxyCooldowns = make(map[string]proxyCooldownEntry, proxyCooldownEntries)
	poolCooldowns = make(map[string]proxyCooldownEntry, proxyCooldownEntries)
}

// ResetProxyCooldownsForTesting clears the provider/proxy cooldowns.
//
// Exported for the integration suite, which boots the real router in another
// package and therefore cannot reach the unexported seam.
func ResetProxyCooldownsForTesting() { resetProxyCooldownsForTest() }

func redactProxyURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	at := strings.LastIndex(raw, "@")
	if at < 0 {
		return raw
	}
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 0 || at < schemeEnd {
		return raw
	}
	return raw[:schemeEnd+3] + "***" + raw[at:]
}

// parkRefusedProxy records a provider's refusal of the egress a request just
// used.
//
// The wait is the one the upstream named, not a router invention: Retry-After
// is now plumbed end to end (e27ca52d) and the classifier prefers it over its
// own estimate. It is clamped by the provider's ceiling so a hostile or
// nonsensical value cannot park an egress indefinitely.
//
// With no usable window the proxy is left alone. A refusal with no stated
// duration says nothing about how long the egress is closed, and inventing one
// would remove a proxy from rotation on a guess.
func parkRefusedProxy(provider string, connData *ConnectionData, ue *upstreamError) {
	if connData == nil || !hasProxyCooldownSupport(provider) {
		return
	}
	proxyURL := connData.ResolvedProxyURL
	if proxyURL == "" {
		return
	}
	wait, ok := retryAfterWait(ue)
	if !ok {
		return
	}
	wait = min(wait, proxyCooldownCeiling(provider))

	now := time.Now()
	parkProxyCooling(provider, proxyURL, wait, now)
	log.Warn("proxy", "proxy parked for provider after refusal",
		"provider", provider, "proxy", redactProxyURL(proxyURL),
		"pool", connData.ProxyPoolID, "cooldown", wait)
}

func poolCoolingDown(provider, poolID string, now time.Time) bool {
	if poolID == "" {
		return false
	}
	key := proxyCooldownKey(provider, poolID)
	proxyCooldownsMu.Lock()
	defer proxyCooldownsMu.Unlock()
	e, ok := poolCooldowns[key]
	if !ok {
		return false
	}
	if !now.Before(e.until) {
		delete(poolCooldowns, key)
		return false
	}
	return true
}

func syncPoolCooldown(provider string, pool *db.ProxyPool, now time.Time) {
	if pool == nil || pool.ID == "" || len(pool.URLs) == 0 || !hasProxyCooldownSupport(provider) {
		return
	}
	proxyCooldownsMu.Lock()
	defer proxyCooldownsMu.Unlock()

	var earliest time.Time
	for _, u := range pool.URLs {
		e, ok := proxyCooldowns[proxyCooldownKey(provider, u)]
		if !ok || !now.Before(e.until) {
			return
		}
		if earliest.IsZero() || e.until.Before(earliest) {
			earliest = e.until
		}
	}
	if earliest.IsZero() {
		return
	}

	key := proxyCooldownKey(provider, pool.ID)
	if len(poolCooldowns) >= proxyCooldownEntries {
		for k, e := range poolCooldowns {
			if !now.Before(e.until) {
				delete(poolCooldowns, k)
			}
		}
		if len(poolCooldowns) >= proxyCooldownEntries {
			var oldestKey string
			var oldest time.Time
			for k, e := range poolCooldowns {
				if oldestKey == "" || e.until.Before(oldest) {
					oldestKey, oldest = k, e.until
				}
			}
			if oldestKey != "" {
				delete(poolCooldowns, oldestKey)
			}
		}
	}
	poolCooldowns[key] = proxyCooldownEntry{until: earliest}
}

func parkRefusedProxyWithPool(provider string, connData *ConnectionData, pool *db.ProxyPool, ue *upstreamError) {
	if connData == nil || !hasProxyCooldownSupport(provider) || connData.ResolvedProxyURL == "" {
		return
	}
	if _, ok := retryAfterWait(ue); ok {
		parkRefusedProxy(provider, connData, ue)
	} else {
		// Free-tier refusal with no Retry-After header: apply a conservative
		// short cooldown so immediate subsequent requests prefer healthy pools.
		now := time.Now()
		parkProxyCooling(provider, connData.ResolvedProxyURL, deadProxyCooldown, now)
		log.Warn("proxy", "proxy parked for provider after refusal (default window)",
			"provider", provider, "proxy", redactProxyURL(connData.ResolvedProxyURL),
			"pool", connData.ProxyPoolID, "cooldown", deadProxyCooldown)
	}
	syncPoolCooldown(provider, pool, time.Now())
}

func parkDeadProxyWithPool(provider string, connData *ConnectionData, pool *db.ProxyPool) {
	if connData == nil || !hasProxyCooldownSupport(provider) || connData.ResolvedProxyURL == "" {
		return
	}
	now := time.Now()
	parkProxyCooling(provider, connData.ResolvedProxyURL, deadProxyCooldown, now)
	syncPoolCooldown(provider, pool, now)
	log.Warn("proxy", "proxy parked after transport failure",
		"provider", provider, "proxy", redactProxyURL(connData.ResolvedProxyURL),
		"pool", connData.ProxyPoolID, "cooldown", deadProxyCooldown)
}
