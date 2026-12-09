package executor

import (
	"sync"
	"time"
)

// deepSeekTokenCache memoizes userToken -> access token. Upstream keys the same
// pair and expires the entry after an hour; a token is also dropped on any auth
// failure so a rejected credential is never handed out twice.
type deepSeekTokenCache struct {
	mu    sync.RWMutex
	items map[string]deepSeekTokenEntry
}

type deepSeekTokenEntry struct {
	accessToken string
	expiresAt   time.Time
}

// maxDeepSeekCachedTokens bounds the cache the way upstream's CACHE_MAX_SIZE
// does, so a burst of one-off credentials cannot grow it without limit.
const maxDeepSeekCachedTokens = 100

var deepSeekTokens = &deepSeekTokenCache{items: make(map[string]deepSeekTokenEntry)}

// get returns a cached, unexpired access token.
func (c *deepSeekTokenCache) get(userToken string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.items[userToken]
	if !ok || !time.Now().Before(entry.expiresAt) {
		return "", false
	}
	return entry.accessToken, true
}

// put stores an access token for one TTL, evicting the oldest entry first so a
// bounded eviction never costs the caller a round trip.
func (c *deepSeekTokenCache) put(userToken, accessToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.items[userToken]; !exists && len(c.items) >= maxDeepSeekCachedTokens {
		c.evictOldestLocked()
	}
	c.items[userToken] = deepSeekTokenEntry{
		accessToken: accessToken,
		expiresAt:   time.Now().Add(deepSeekAccessTokenTTL),
	}
}

// drop removes one cached token. Called on an auth failure so the next attempt
// re-exchanges the userToken instead of replaying a credential the upstream has
// already rejected.
func (c *deepSeekTokenCache) drop(userToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.items, userToken)
}

func (c *deepSeekTokenCache) evictOldestLocked() {
	var oldestKey string
	var oldestExpiry time.Time
	for key, entry := range c.items {
		if oldestKey == "" || entry.expiresAt.Before(oldestExpiry) {
			oldestKey, oldestExpiry = key, entry.expiresAt
		}
	}
	if oldestKey != "" {
		delete(c.items, oldestKey)
	}
}

// deepSeekEnvelope is chat.deepseek.com's response shape. Every call answers
