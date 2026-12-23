// Package promptcache is a thread-safe, memory-bounded LRU cache for identical
// prompt responses.
//
// Bounded in BYTES, not just in entries. The entry count alone is not a memory
// bound: with a 512 KiB per-response cap, 1000 entries can hold 512 MB, and a
// production deployment reached 194 MB of retained response bodies — 92% of the
// process heap — while serving a 0.5% hit rate. The byte budget is what makes
// the footprint predictable on the small host this gateway is expected to run
// on.
package promptcache

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"hash"
	"sync"
	"time"
)

// Entry stores the cached response for an identical prompt request.
type Entry struct {
	Key         string
	Model       string
	ContentType string
	StatusCode  int
	Body        []byte
	IsStream    bool
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// Cache is a thread-safe, memory-bounded LRU cache for prompt responses.
type Cache struct {
	mu            sync.RWMutex
	capacity      int
	maxBytes      int64
	maxEntryBytes int64
	bytes         int64
	ttl           time.Duration
	items         map[string]*list.Element
	evict         *list.List
	hits          uint64
	misses        uint64
	lastSweep     time.Time
}

// DefaultMaxBytes caps how much response data the cache may retain.
//
// Sized for the smallest host this proxy is expected to run on (~1 GB): the
// cache is an optimisation for repeated prompts, so it must not be able to crowd
// out the process it lives in. A deployment with a 0.5% hit rate keeps paying
// this cost for nothing, which is the argument for keeping it small.
const DefaultMaxBytes int64 = 16 << 20 // 16 MiB

// DefaultMaxEntryBytes caps a single cached response.
//
// A response larger than this is unlikely to repeat verbatim, so storing it
// mostly buys the memory growth this budget exists to prevent. The writer that
// buffers responses reads this limit so the two cannot disagree.
const DefaultMaxEntryBytes int64 = 512 << 10 // 512 KiB

// sweepInterval bounds how often Set walks the list looking for expired
// entries. Sweeping on every write would add a 1000-node walk to every request;
// once a minute keeps an expired entry from lingering indefinitely on an idle
// server without measuring on the hot path.
const sweepInterval = time.Minute

// Config configures the prompt cache.
type Config struct {
	Enabled       bool          `json:"enabled"`
	Capacity      int           `json:"capacity"`
	TTL           time.Duration `json:"ttl"`
	MaxBytes      int64         `json:"maxBytes"`
	MaxEntryBytes int64         `json:"maxEntryBytes"`
}

// DefaultConfig returns safe, low-overhead defaults.
func DefaultConfig() Config {
	return Config{
		Enabled:       true,
		Capacity:      500,
		TTL:           15 * time.Minute,
		MaxBytes:      DefaultMaxBytes,
		MaxEntryBytes: DefaultMaxEntryBytes,
	}
}

// New creates a cache with the given entry capacity and TTL, using the default
// byte budget. Callers that need explicit limits use NewWithConfig.
func New(capacity int, ttl time.Duration) *Cache {
	return NewWithConfig(Config{Capacity: capacity, TTL: ttl})
}

// NewWithConfig creates a cache from an explicit config, filling in defaults for
// any limit left unset.
func NewWithConfig(cfg Config) *Cache {
	if cfg.Capacity <= 0 {
		cfg.Capacity = 500
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 15 * time.Minute
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}
	if cfg.MaxEntryBytes <= 0 {
		cfg.MaxEntryBytes = DefaultMaxEntryBytes
	}
	// A per-entry cap above the total budget would let one response evict the
	// whole cache; clamp it so the two limits cannot contradict each other.
	if cfg.MaxEntryBytes > cfg.MaxBytes {
		cfg.MaxEntryBytes = cfg.MaxBytes
	}
	return &Cache{
		capacity:      cfg.Capacity,
		maxBytes:      cfg.MaxBytes,
		maxEntryBytes: cfg.MaxEntryBytes,
		ttl:           cfg.TTL,
		items:         make(map[string]*list.Element),
		evict:         list.New(),
		lastSweep:     time.Now(),
	}
}

// MaxEntryBytes reports the largest response this cache will store. The writer
// that buffers responses uses it as its own cap.
func (c *Cache) MaxEntryBytes() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.maxEntryBytesLocked()
}

func (c *Cache) maxEntryBytesLocked() int64 {
	if c.maxEntryBytes <= 0 {
		return DefaultMaxEntryBytes
	}
	return c.maxEntryBytes
}

// HashRequest calculates a deterministic SHA-256 hash for the given request
// payload.
//
// The WHOLE raw body takes part, not a field list: any field that changes the
// bytes the model sees (response_format, stop, n, seed, penalties, logit_bias,
// …) must separate cache entries, and a hand-maintained field list is how
// response_format and stop went missing (#2825). Hashing raw bytes also keeps
// the digest independent of Go map iteration: decoding into a map and
// re-encoding produced two different byte streams — and therefore two
// different hashes — for the SAME input about 15% of the time. Raw bytes
// preserve the client's key order, which is stable for a given client.
func HashRequest(model string, body, steer []byte, namespace string) (string, bool) {
	st := hashStates.Get().(*hashState)
	defer putHashState(st)
	// Clear the reused capture buffer: a body without a messages field must not
	// inherit the previous call's bytes, or an unhashable body would pass.
	st.raw.Messages = st.raw.Messages[:0]
	if err := json.Unmarshal(body, &st.raw); err != nil {
		return "", false
	}
	// A request with no messages cannot be meaningfully cached, and hashing an
	// empty payload would let every malformed body collide onto one entry.
	//
	// An absent field and an explicitly empty array are both rejected: jsontext
	// preserves the raw bytes, so `[]` decodes to a two-byte value that a plain
	// length check would accept.
	if len(st.raw.Messages) == 0 || string(st.raw.Messages) == "[]" || string(st.raw.Messages) == "null" {
		return "", false
	}
	h := st.h
	h.Reset()
	st.prefix = append(st.prefix[:0], model...)
	st.prefix = append(st.prefix, 0)
	h.Write(st.prefix)
	h.Write(body)
	h.Write(zeroSep)
	// The provider-routing steer, only when present: two requests that differ
	// only in it can be served by different providers, so one exact key would
	// replay a provider's answer to the client that excluded it. A steer-less
	// request adds no steer segment at all.
	if len(steer) > 0 {
		st.prefix = append(st.prefix[:0], steerLabel...)
		st.prefix = append(st.prefix, 0)
		st.prefix = append(st.prefix, steer...)
		st.prefix = append(st.prefix, 0)
		h.Write(st.prefix)
	}
	// The X-9Router-Cache namespace, same rule: it segments entries per caller
	// (#2825), and a namespace-less request adds no namespace segment.
	if namespace != "" {
		st.prefix = append(st.prefix[:0], namespaceLabel...)
		st.prefix = append(st.prefix, 0)
		st.prefix = append(st.prefix, namespace...)
		st.prefix = append(st.prefix, 0)
		h.Write(st.prefix)
	}
	return hex.EncodeToString(h.Sum(st.sum[:0])), true
}

// maxPooledScratchBytes bounds the buffers a hashState may hold while parked
// in hashStates. A client-controlled model string, steer or prompt can grow
// these buffers arbitrarily, and §4.G bounds everything that grows: a buffer
// past the cap is released on the way back into the pool, so retention per
// parked state never exceeds this order of bytes.
const maxPooledScratchBytes = 256 << 10

var (
	// Segment labels shared by every call; written to the digest but never
	// mutated, so one copy serves all concurrent callers.
	zeroSep        = []byte{0}
	steerLabel     = []byte("steer")
	namespaceLabel = []byte("namespace")
)

// hashState carries the scratch state one HashRequest call needs: the decode
// target whose jsontext.Value buffer is reused across calls (encoding/json/v2
// truncates and reuses the backing array), the digest, and the small buffer
// that ferries the model/steer/namespace segments into the digest. A steady
// stream of requests then pays no allocation for any of these; without the
// reuse, every call copied the whole messages array out of the body only to
// check whether it was empty.
type hashState struct {
	raw struct {
		Messages jsontext.Value `json:"messages"`
	}
	h      hash.Hash
	prefix []byte
	sum    [sha256.Size]byte
}

var hashStates = sync.Pool{New: func() any {
	return &hashState{h: sha256.New()}
}}

func putHashState(st *hashState) {
	// Release oversized buffers instead of parking them: a client-controlled
	// prompt, model string or steer can grow these arbitrarily, and §4.G
	// bounds what the pool retains. The parked state itself — the digest and
	// two slice headers — is a few hundred bytes.
	if cap(st.raw.Messages) > maxPooledScratchBytes {
		st.raw.Messages = nil
	}
	if cap(st.prefix) > maxPooledScratchBytes {
		st.prefix = nil
	}
	hashStates.Put(st)
}

// Get retrieves an unexpired entry by its hash key.
func (c *Cache) Get(key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		c.misses++
		return nil, false
	}
	entry := elem.Value.(*Entry)
	if time.Now().After(entry.ExpiresAt) {
		c.evictElement(elem)
		c.misses++
		return nil, false
	}
	c.evict.MoveToFront(elem)
	c.hits++
	return entry, true
}

// Set adds or updates an entry in the cache.
//
// A body larger than the per-entry cap is rejected rather than stored: one huge
// response would otherwise evict every useful entry to make room for data that
// is unlikely to repeat.
func (c *Cache) Set(key string, model, contentType string, statusCode int, body []byte, isStream bool) {
	if key == "" || len(body) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	size := int64(len(body))
	if size > c.maxEntryBytesLocked() {
		return
	}
	now := time.Now()
	c.sweepExpiredLocked(now)
	// Update existing
	if elem, ok := c.items[key]; ok {
		c.evict.MoveToFront(elem)
		entry := elem.Value.(*Entry)
		c.bytes += size - int64(len(entry.Body))
		entry.Model = model
		entry.ContentType = contentType
		entry.StatusCode = statusCode
		entry.Body = body
		entry.IsStream = isStream
		entry.CreatedAt = now
		entry.ExpiresAt = now.Add(c.ttl)
		c.enforceBudgetLocked()
		return
	}
	entry := &Entry{
		Key:         key,
		Model:       model,
		ContentType: contentType,
		StatusCode:  statusCode,
		Body:        body,
		IsStream:    isStream,
		CreatedAt:   now,
		ExpiresAt:   now.Add(c.ttl),
	}
	elem := c.evict.PushFront(entry)
	c.items[key] = elem
	c.bytes += size
	c.enforceBudgetLocked()
}

// enforceBudgetLocked evicts least-recently-used entries until both the entry
// count and the byte budget fit. Must be called with the lock held.
func (c *Cache) enforceBudgetLocked() {
	for c.evict.Len() > c.capacity || c.bytes > c.maxBytes {
		// Guard against evicting past an empty list: the byte total can only
		// exceed the budget while something is stored, so this cannot spin.
		if c.evict.Len() == 0 {
			c.bytes = 0
			return
		}
		c.evictOldest()
	}
}

// sweepExpiredLocked drops entries past their TTL by walking the whole list.
//
// A tail-first walk that stops at the first live entry strands expired entries
// that a recent Get moved toward the front: Get refreshes recency but not
// ExpiresAt, so expiry order and recency order disagree. The full walk keeps
// the O(n) cost bounded by sweepInterval, so it still never runs per write.
// Elements are collected first and removed after; list.Remove is safe to call
// on elements captured during a Front/Next walk.
func (c *Cache) sweepExpiredLocked(now time.Time) {
	if now.Sub(c.lastSweep) < sweepInterval {
		return
	}
	c.lastSweep = now
	var expired []*list.Element
	for elem := c.evict.Front(); elem != nil; elem = elem.Next() {
		if entry := elem.Value.(*Entry); !now.Before(entry.ExpiresAt) {
			expired = append(expired, elem)
		}
	}
	for _, elem := range expired {
		c.evictElement(elem)
	}
}

// Clear flushes all entries from the cache.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[string]*list.Element)
	c.evict.Init()
	c.bytes = 0
}

// Stats returns the current cache metrics.
func (c *Cache) Stats() (len int, hits, misses uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.evict.Len(), c.hits, c.misses
}

// StatsDetail returns the metrics the dashboard reports, including the byte
// footprint. Without the byte count an operator cannot tell a cache holding a
// few small entries from one holding the process's whole heap.
func (c *Cache) StatsDetail() (entries int, bytes int64, maxBytes int64, hits, misses uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.evict.Len(), c.bytes, c.maxBytes, c.hits, c.misses
}

func (c *Cache) evictOldest() {
	elem := c.evict.Back()
	if elem != nil {
		c.evictElement(elem)
	}
}

func (c *Cache) evictElement(elem *list.Element) {
	c.evict.Remove(elem)
	entry := elem.Value.(*Entry)
	delete(c.items, entry.Key)
	c.bytes -= int64(len(entry.Body))
	if c.bytes < 0 {
		c.bytes = 0
	}
}
