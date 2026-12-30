package chat

import (
	"container/list"
	"fmt"
	"sync"
	"time"

	"9router/proxy/internal/db"
)

const (
	// perModelDefaultLimit and perModelDefaultWindowMs are deliberately
	// generous for a busy agent client: an agent sends roughly one request per
	// turn and its turns are sequential, so normal traffic never notices the
	// limit while a tight retry loop hits it within a minute and fails over.
	perModelDefaultLimit    = 120
	perModelDefaultWindowMs = 60_000

	// perModelMaxBuckets caps the table. Beyond it the oldest touched bucket is
	// dropped, so a provider list that churns cannot grow memory without bound.
	perModelMaxBuckets = 5000

	perModelMaxLimit      = 10000
	perModelMinWindowMs   = 1000
	perModelMaxWindowMs   = 3_600_000
	perModelMaxTimestamps = 10000
)

type perModelBucketKey struct {
	provider string
	model    string
	scope    string
}

type perModelBucket struct {
	times     []time.Time
	touchedAt time.Time
	element   *list.Element
}

// PerModelRateLimiter is the process-wide table. Use the package instance.
type PerModelRateLimiter struct {
	mu      sync.Mutex
	buckets map[perModelBucketKey]*perModelBucket
	// lru orders buckets least-recently-touched first, so eviction at the cap
	// pops the front instead of scanning the whole table under the lock: the
	// scan measured 182 µs at the 5,000-bucket cap against ~0.3 µs for the
	// allow itself, and it ran on every request past the cap.
	lru *list.List
	now func() time.Time // swapped by tests
}

// NewPerModelRateLimiter returns an empty limiter on the wall clock.
func NewPerModelRateLimiter() *PerModelRateLimiter {
	return &PerModelRateLimiter{
		buckets: make(map[perModelBucketKey]*perModelBucket),
		lru:     list.New(),
		now:     time.Now,
	}
}

var perModelLimiter = NewPerModelRateLimiter()

// PerModelLimit is the resolved configuration for one provider+model.
type PerModelLimit struct {
	Enabled  bool
	Limit    int
	WindowMs int
}

// resolvePerModelRateLimit resolves the stored per-model cap block. Every field
// is optional; precedence is per-model override, then per-provider override,
// then the global value, then the defaults. `enabled: false` or `limit: 0`
// turns the limiter off for that scope, and the values are clamped so a typo
// cannot wedge chat.
//
// A nil block means "never configured", and that is OFF. This is net-new quota
// semantics with no upstream counterpart, so it may not change the behaviour of
// a deployment that never asked for it: the operator opts in by writing the
// block, the same way every other net-new switch here defaults off
// (CavemanEnabled, PonytailEnabled, ADHDEnabled, SystemPromptEnabled). Once the
// block exists the cap applies unless it is explicitly disabled.
func resolvePerModelRateLimit(cfg *db.PerModelRateLimitSettings, provider, model string) PerModelLimit {
	off := PerModelLimit{WindowMs: perModelDefaultWindowMs}
	if cfg == nil {
		return off
	}
	scoped := cfg.Overrides[provider+"/"+model]
	if scoped == nil {
		scoped = cfg.Overrides[provider]
	}

	enabled := cfg.Enabled
	limit := cfg.Limit
	windowMs := cfg.WindowMs
	if scoped != nil {
		if scoped.Enabled != nil {
			enabled = scoped.Enabled
		}
		if scoped.Limit > 0 {
			limit = scoped.Limit
		}
		if scoped.WindowMs > 0 {
			windowMs = scoped.WindowMs
		}
	}

	// Opt-in is explicit. A block the operator wrote without an enabled flag
	// is OFF for the same reason an absent block is: a half-written config
	// must not silently start refusing requests, and `enabled: true` is one
	// keystroke away.
	if enabled == nil || !*enabled {
		return off
	}
	// `enabled: false` is the single switch that disables a scope. A limit the
	// parser never saw, or one outside the clamp, falls back to the built-in
	// default rather than to "zero requests allowed": a half-written number
	// must not wedge chat.
	if limit <= 0 {
		limit = perModelDefaultLimit
	}
	if limit > perModelMaxLimit {
		limit = perModelMaxLimit
	}
	if windowMs < perModelMinWindowMs {
		windowMs = perModelDefaultWindowMs
	}
	if windowMs > perModelMaxWindowMs {
		windowMs = perModelMaxWindowMs
	}
	return PerModelLimit{Enabled: true, Limit: limit, WindowMs: windowMs}
}

func (l *PerModelRateLimiter) allow(provider, model, scope string, limit PerModelLimit) (bool, time.Duration) {
	if !limit.Enabled || limit.Limit <= 0 {
		return true, 0
	}
	key := perModelBucketKey{provider: provider, model: model, scope: scope}
	window := time.Duration(limit.WindowMs) * time.Millisecond

	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bucket := l.bucketFor(key, now)
	l.prune(bucket, now, window)

	if len(bucket.times) >= limit.Limit {
		// The client may retry once the oldest request in the window falls out.
		return false, bucket.times[0].Add(window).Sub(now)
	}
	if len(bucket.times) >= perModelMaxTimestamps {
		bucket.times = bucket.times[1:]
	}
	bucket.times = append(bucket.times, now)
	return true, 0
}

func (l *PerModelRateLimiter) bucketFor(key perModelBucketKey, now time.Time) *perModelBucket {
	if bucket, ok := l.buckets[key]; ok {
		bucket.touchedAt = now
		l.lru.MoveToBack(bucket.element)
		return bucket
	}
	if len(l.buckets) >= perModelMaxBuckets {
		l.evictOldest()
	}
	bucket := &perModelBucket{touchedAt: now}
	bucket.element = l.lru.PushBack(key)
	l.buckets[key] = bucket
	return bucket
}

func (l *PerModelRateLimiter) evictOldest() {
	front := l.lru.Front()
	if front == nil {
		return
	}
	victim, ok := front.Value.(perModelBucketKey)
	if !ok {
		return
	}
	l.lru.Remove(front)
	delete(l.buckets, victim)
}

func (l *PerModelRateLimiter) prune(bucket *perModelBucket, now time.Time, window time.Duration) {
	cutoff := now.Add(-window)
	i := 0
	for i < len(bucket.times) && !bucket.times[i].After(cutoff) {
		i++
	}
	if i == 0 {
		return
	}
	// Keep the (now empty) bucket in the map: the caller is about to record
	// this request into it, and a delete here would detach the bucket it then
	// appends to, so the count would start over on every request. Empty buckets
	// cost nothing and are evicted at the cap.
	bucket.times = bucket.times[i:]
}

func perModelScope(sessionID, apiKey string) string {
	if sessionID != "" {
		return "session:" + sessionID
	}
	if apiKey != "" {
		return "key:" + shortKeyHash(apiKey)
	}
	return "shared"
}

func shortKeyHash(apiKey string) string {
	var h uint32 = 5381
	for i := 0; i < len(apiKey); i++ {
		h = h*33 + uint32(apiKey[i])
	}
	return fmt.Sprintf("%08x", h)
}
