package handlers

import (
	"fmt"
	"maps"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
)

const (
	// usageCacheTTL bounds how long an untouched entry is served. The dashboard
	// stops polling when the tab is hidden, so without this a window left open
	// through a quiet spell would pin a stale aggregate.
	usageCacheTTL = 5 * time.Minute
	// usageCacheMaxEntries bounds memory. The dashboard has one user-selected
	// window at a time; a bespoke client may cycle through many. Entries are
	// dropped wholesale at the cap rather than evicted one by one — the working
	// set is tiny and a miss is merely the old cost.
	usageCacheMaxEntries = 32
)

type windowShape struct {
	// anchoredStart is set for a window whose start is fixed, such as `today`.
	// Every poll in that period shares the one instant, so the entry is keyed on
	// it and simply advanced.
	anchoredStart string
	// width is the span of a sliding window such as `24h` or `<n>h`. Its start
	// moves on every request, so the entry is keyed on the width instead.
	//
	// Keying on the start here was measured at 347 ms per poll against a 372 ms
	// cold read — the cache missed every time, which is the same as having no
	// cache at all.
	width time.Duration
}

func anchoredShape(start time.Time) windowShape {
	return windowShape{anchoredStart: start.UTC().Format(time.RFC3339)}
}

func slidingShape(width time.Duration) windowShape {
	return windowShape{width: width}
}

func (s windowShape) key() string {
	switch {
	case s.anchoredStart != "":
		return "anchored:" + s.anchoredStart
	case s.width > 0:
		return "sliding:" + s.width.String()
	default:
		return ""
	}
}

type rawTotals struct {
	requests         int
	errors           int
	promptTokens     int64
	completionTokens int64
	cachedTokens     int64
	cost             float64
	lastUsed         string
}

func (t *rawTotals) add(row db.UsageHistoryRow, promptTok, complTok, cachedTok int64) {
	if row.Status == "canceled" {
		return
	}
	t.requests++
	if row.Status != "ok" && row.Status != "success" && row.Status != "" {
		t.errors++
	}
	t.promptTokens += promptTok
	t.completionTokens += complTok
	t.cachedTokens += cachedTok
	t.cost += row.Cost
	if row.Timestamp > t.lastUsed {
		t.lastUsed = row.Timestamp
	}
}

type rawMeta struct {
	rawModel     string
	provider     string
	connectionID string
	apiKey       string
	endpoint     string
}

type rawAggregate struct {
	byProvider map[string]*rawTotals
	byModel    map[string]*rawTotals
	byAccount  map[string]*rawTotals
	byAPIKey   map[string]*rawTotals
	byEndpoint map[string]*rawTotals

	providerMeta map[string]rawMeta
	modelMeta    map[string]rawMeta
	accountMeta  map[string]rawMeta
	apiKeyMeta   map[string]rawMeta
	endpointMeta map[string]rawMeta
}

func newRawAggregate() *rawAggregate {
	return &rawAggregate{
		byProvider:   map[string]*rawTotals{},
		byModel:      map[string]*rawTotals{},
		byAccount:    map[string]*rawTotals{},
		byAPIKey:     map[string]*rawTotals{},
		byEndpoint:   map[string]*rawTotals{},
		providerMeta: map[string]rawMeta{},
		modelMeta:    map[string]rawMeta{},
		accountMeta:  map[string]rawMeta{},
		apiKeyMeta:   map[string]rawMeta{},
		endpointMeta: map[string]rawMeta{},
	}
}

func bucket(m map[string]*rawTotals, key string) *rawTotals {
	t, ok := m[key]
	if !ok {
		t = &rawTotals{}
		m[key] = t
	}
	return t
}

func accountKey(model, provider, connectionID string) string {
	return model + "\x00" + provider + "\x00" + connectionID
}

func apiKeyBucketKey(apiKey string) string {
	if apiKey == "" || apiKey == "***" {
		return "local-no-key"
	}
	return apiKey
}

// foldRow folds one history row into the aggregate.
//
// Rows must arrive in ascending timestamp order. Float addition is not
// associative, so summing in a different order than the uncached handler did
// would drift the cost total in its last digits — a parity break users would
// read as a billing error.
func (a *rawAggregate) foldRow(row db.UsageHistoryRow) {
	promptTok, complTok := translator.ResolveTokensCounts([]byte(row.Tokens), row.PromptTokens, row.CompletionTokens)
	cachedTok := int64(translator.CachedTokensFromJSON([]byte(row.Tokens)))

	if row.Provider != "" {
		key := row.Provider
		bucket(a.byProvider, key).add(row, promptTok, complTok, cachedTok)
		a.providerMeta[key] = rawMeta{provider: row.Provider}
	}

	modelKey := row.Model
	if row.Provider != "" {
		modelKey = row.Model + " (" + row.Provider + ")"
	}
	bucket(a.byModel, modelKey).add(row, promptTok, complTok, cachedTok)
	a.modelMeta[modelKey] = rawMeta{rawModel: row.Model, provider: row.Provider}

	if row.ConnectionID != "" {
		key := accountKey(row.Model, row.Provider, row.ConnectionID)
		bucket(a.byAccount, key).add(row, promptTok, complTok, cachedTok)
		a.accountMeta[key] = rawMeta{
			rawModel:     row.Model,
			provider:     row.Provider,
			connectionID: row.ConnectionID,
		}
	}

	keyKey := apiKeyBucketKey(row.APIKey) + "|" + row.Model + "|" + row.Provider
	bucket(a.byAPIKey, keyKey).add(row, promptTok, complTok, cachedTok)
	a.apiKeyMeta[keyKey] = rawMeta{
		rawModel: row.Model,
		provider: row.Provider,
		apiKey:   apiKeyBucketKey(row.APIKey),
	}

	if row.Endpoint != "" {
		epKey := row.Endpoint + "|" + row.Model + "|" + row.Provider
		bucket(a.byEndpoint, epKey).add(row, promptTok, complTok, cachedTok)
		a.endpointMeta[epKey] = rawMeta{
			endpoint: row.Endpoint,
			rawModel: row.Model,
			provider: row.Provider,
		}
	}
}

func (a *rawAggregate) unfoldRow(row db.UsageHistoryRow) {
	promptTok, complTok := translator.ResolveTokensCounts([]byte(row.Tokens), row.PromptTokens, row.CompletionTokens)
	cachedTok := int64(translator.CachedTokensFromJSON([]byte(row.Tokens)))

	if row.Provider != "" {
		t := bucket(a.byProvider, row.Provider)
		subtractFrom(t, row, promptTok, complTok, cachedTok)
		if t.requests <= 0 {
			delete(a.byProvider, row.Provider)
			delete(a.providerMeta, row.Provider)
		} else if t.lastUsed == row.Timestamp {
			// The bucket keeps no per-row record, so the true newest timestamp
			// after this removal is not known here. Clearing it is honest —
			// "not recorded" rather than a value that may no longer exist — and
			// the next fold restores it.
			t.lastUsed = ""
		}
	}

	modelKey := row.Model
	if row.Provider != "" {
		modelKey = row.Model + " (" + row.Provider + ")"
	}
	t := bucket(a.byModel, modelKey)
	subtractFrom(t, row, promptTok, complTok, cachedTok)
	if t.requests <= 0 {
		delete(a.byModel, modelKey)
		delete(a.modelMeta, modelKey)
	} else if t.lastUsed == row.Timestamp {
		t.lastUsed = ""
	}

	if row.ConnectionID != "" {
		key := accountKey(row.Model, row.Provider, row.ConnectionID)
		t := bucket(a.byAccount, key)
		subtractFrom(t, row, promptTok, complTok, cachedTok)
		if t.requests <= 0 {
			delete(a.byAccount, key)
			delete(a.accountMeta, key)
		} else if t.lastUsed == row.Timestamp {
			t.lastUsed = ""
		}
	}

	keyKey := apiKeyBucketKey(row.APIKey) + "|" + row.Model + "|" + row.Provider
	t = bucket(a.byAPIKey, keyKey)
	subtractFrom(t, row, promptTok, complTok, cachedTok)
	if t.requests <= 0 {
		delete(a.byAPIKey, keyKey)
		delete(a.apiKeyMeta, keyKey)
	}

	if row.Endpoint != "" {
		epKey := row.Endpoint + "|" + row.Model + "|" + row.Provider
		t = bucket(a.byEndpoint, epKey)
		subtractFrom(t, row, promptTok, complTok, cachedTok)
		if t.requests <= 0 {
			delete(a.byEndpoint, epKey)
			delete(a.endpointMeta, epKey)
		} else if t.lastUsed == row.Timestamp {
			t.lastUsed = ""
		}
	}
}

func subtractFrom(t *rawTotals, row db.UsageHistoryRow, promptTok, complTok, cachedTok int64) {
	if row.Status == "canceled" {
		return
	}
	t.requests--
	if row.Status != "ok" && row.Status != "success" && row.Status != "" {
		t.errors--
	}
	t.promptTokens -= promptTok
	t.completionTokens -= complTok
	t.cachedTokens -= cachedTok
	t.cost -= row.Cost
}

func (a *rawAggregate) subtractOutOfWindow(repo *db.Repo, oldCutoff, newCutoff string) error {
	if newCutoff <= oldCutoff {
		return nil
	}
	rows, err := repo.GetUsageHistoryBetween(oldCutoff, newCutoff)
	if err != nil {
		return err
	}
	// GetUsageHistoryBetween returns oldest-first; the subtraction is defined
	// newest-first.
	for i := len(rows) - 1; i >= 0; i-- {
		a.unfoldRow(rows[i])
	}
	return nil
}

type rawWindowEntry struct {
	agg *rawAggregate
	// watermark is the newest timestamp this aggregate has folded in. It is read
	// before the fold, so a row written during the fold is newer than it and is
	// re-read next time rather than skipped.
	watermark string
	// cutoff is the window's lower bound at the time of the last fold. A sliding
	// window's bound moves forward between polls, and the rows it left behind
	// are subtracted from the aggregate rather than folded again.
	cutoff    string
	fetchedAt time.Time
}

type rawWindowCache struct {
	mu      sync.Mutex
	entries map[string]*rawWindowEntry
}

var rawWindows rawWindowCache

func (c *rawWindowCache) getRawWindow(repo *db.Repo, window usagePeriod) (*rawAggregate, error) {
	key := window.shape.key()
	if key == "" {
		return nil, fmt.Errorf("raw window cache: window %q is not a raw-history window", window.shape.key())
	}
	now := time.Now()
	cutoff := window.since.UTC().Format(time.RFC3339)

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.entries == nil || len(c.entries) >= usageCacheMaxEntries {
		c.entries = make(map[string]*rawWindowEntry, usageCacheMaxEntries)
	}

	entry, ok := c.entries[key]
	if !ok || now.Sub(entry.fetchedAt) > usageCacheTTL {
		return c.rebuild(repo, key, cutoff, now)
	}

	watermark, err := repo.GetUsageHistoryWatermark()
	if err != nil {
		return nil, err
	}

	switch {
	case watermark == entry.watermark && cutoff == entry.cutoff:
		// Nothing was written and nothing aged out.
		entry.fetchedAt = now
		return snapshotOf(entry.agg), nil
	case watermark < entry.watermark:
		// The newest row moved backwards, which no append-only writer produces.
		// The database was swapped, restored or truncated, so the cached totals
		// may describe rows that no longer exist.
		return c.rebuild(repo, key, cutoff, now)
	case cutoff < entry.cutoff:
		// The window widened, so the cached aggregate is too narrow to advance.
		return c.rebuild(repo, key, cutoff, now)
	}

	if cutoff != entry.cutoff {
		if err := entry.agg.subtractOutOfWindow(repo, entry.cutoff, cutoff); err != nil {
			return nil, err
		}
		entry.cutoff = cutoff
	}

	from := entry.watermark
	if from < cutoff {
		from = cutoff
	}
	rows, err := repo.GetUsageHistoryBetween(from, watermark)
	if err != nil {
		return nil, err
	}
	// GetUsageHistoryBetween returns oldest-first, which is the fold order.
	for _, row := range rows {
		entry.agg.foldRow(row)
	}
	entry.watermark = watermark
	entry.fetchedAt = now
	return snapshotOf(entry.agg), nil
}

func (c *rawWindowCache) rebuild(repo *db.Repo, key, cutoff string, now time.Time) (*rawAggregate, error) {
	agg, err := c.rebuildAgg(repo, key, cutoff, now)
	if err != nil {
		return nil, err
	}
	return snapshotOf(agg), nil
}

func (c *rawWindowCache) rebuildAgg(repo *db.Repo, key, cutoff string, now time.Time) (*rawAggregate, error) {
	watermark, err := repo.GetUsageHistoryWatermark()
	if err != nil {
		return nil, err
	}
	rows, err := repo.GetUsageHistorySince(cutoff)
	if err != nil {
		return nil, err
	}

	agg := newRawAggregate()
	// GetUsageHistorySince returns newest-first; the fold is defined oldest-first.
	for i := len(rows) - 1; i >= 0; i-- {
		agg.foldRow(rows[i])
	}

	entry := &rawWindowEntry{agg: agg, watermark: watermark, cutoff: cutoff, fetchedAt: now}
	if watermark != "" && watermark <= cutoff {
		// Nothing in this window has been written yet. An empty watermark would
		// let the first delta re-read from the window start, which is correct but
		// wasteful; the cutoff is the honest answer.
		entry.watermark = cutoff
	}
	c.entries[key] = entry
	return agg, nil
}

func snapshotOf(a *rawAggregate) *rawAggregate {
	if a == nil {
		return nil
	}
	clone := &rawAggregate{
		byProvider:   copyBuckets(a.byProvider),
		byModel:      copyBuckets(a.byModel),
		byAccount:    copyBuckets(a.byAccount),
		byAPIKey:     copyBuckets(a.byAPIKey),
		byEndpoint:   copyBuckets(a.byEndpoint),
		providerMeta: maps.Clone(a.providerMeta),
		modelMeta:    maps.Clone(a.modelMeta),
		accountMeta:  maps.Clone(a.accountMeta),
		apiKeyMeta:   maps.Clone(a.apiKeyMeta),
		endpointMeta: maps.Clone(a.endpointMeta),
	}
	return clone
}

func copyBuckets(m map[string]*rawTotals) map[string]*rawTotals {
	out := make(map[string]*rawTotals, len(m))
	for k, v := range m {
		copied := *v
		out[k] = &copied
	}
	return out
}

func resetUsageWindowCache() {
	rawWindows.mu.Lock()
	rawWindows.entries = nil
	rawWindows.mu.Unlock()
}
