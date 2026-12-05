package chat

import (
	json "encoding/json/v2"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
)

// dailyUsageRow is the stored daily aggregate. It replaces the map[string]any the
// aggregate used to be built from, decoded from and marshaled to on every
// request: a map round-trip for this row measured 8,326 B and 122 allocations to
// parse and 1,770 B and 62 allocations to marshal, on the request path, for a
// row whose shape never changes.
//
// The members and their presence are pinned by TestDailyUsageRowKeepsTheStoredShape,
// which captured them from the map-based implementation. The counters at the top
// are always written, zero included, because the map literal wrote them that way
// and the dashboard reads them either way; "errors" belongs to the error path and
// carries omitzero.
//
// NOTE: json/v2's omitempty does NOT drop a zero int — it keeps the member,
// unlike encoding/json v1 — so an optional numeric member must carry omitzero.
// The optional members here are strings, where omitempty does apply.
type dailyUsageRow struct {
	// memoMarker is written only by the memo's tests, to prove a returned row was
	// the cached one. Unexported fields are never marshaled, so it cannot reach
	// the stored row.
	memoMarker           bool
	Requests             int                                `json:"requests"`
	PromptTokens         int                                `json:"promptTokens"`
	CompletionTokens     int                                `json:"completionTokens"`
	CachedTokens         int                                `json:"cachedTokens"`
	Cost                 float64                            `json:"cost"`
	TotalPromptTokens    int                                `json:"totalPromptTokens"`
	TotalCompletionToken int                                `json:"totalCompletionTokens"`
	TotalRequests        int                                `json:"totalRequests"`
	Errors               int                                `json:"errors,omitzero"`
	ByProvider           map[string]dailyUsageBucket        `json:"byProvider"`
	ByModel              map[string]dailyUsageModelBucket   `json:"byModel"`
	ByApiKey             map[string]dailyUsageApiKeyBucket  `json:"byApiKey"`
	ByEndpoint           map[string]dailyUsageBucket        `json:"byEndpoint"`
	ByAccount            map[string]dailyUsageBucket        `json:"byAccount"`
	Providers            map[string]dailyUsageProviderBlock `json:"providers"`
}

// dailyUsageBucket is the per-endpoint, per-account and per-provider entry: the
// four counters, present at zero, plus the labels the first write filled in.
type dailyUsageBucket struct {
	Requests         int     `json:"requests"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	CachedTokens     int     `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	Errors           int     `json:"errors,omitzero"`
	Endpoint         string  `json:"endpoint,omitempty"`
	RawModel         string  `json:"rawModel,omitempty"`
	Provider         string  `json:"provider,omitempty"`
}

// dailyUsageModelBucket is the byModel entry, which carries the same labels as a
// bucket and is the one the error path also writes.
type dailyUsageModelBucket struct {
	Requests         int     `json:"requests"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	CachedTokens     int     `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	Errors           int     `json:"errors,omitzero"`
	RawModel         string  `json:"rawModel,omitempty"`
	Provider         string  `json:"provider,omitempty"`
}

// dailyUsageApiKeyBucket is the byApiKey entry: the counters plus the three
// labels the resolver needs, always written.
type dailyUsageApiKeyBucket struct {
	Requests         int     `json:"requests"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	CachedTokens     int     `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	RawModel         string  `json:"rawModel"`
	Provider         string  `json:"provider"`
	APIKey           string  `json:"apiKey"`
}

// dailyUsageProviderBlock is the legacy nested format the dashboard still reads:
// per-provider totals with a per-model breakdown inside.
type dailyUsageProviderBlock struct {
	PromptTokens     int                        `json:"promptTokens"`
	CompletionTokens int                        `json:"completionTokens"`
	Requests         int                        `json:"requests"`
	Models           map[string]dailyUsageModel `json:"models"`
}

type dailyUsageModel struct {
	PromptTokens     int `json:"promptTokens"`
	CompletionTokens int `json:"completionTokens"`
	Requests         int `json:"requests"`
}

var dailyUsageMu sync.Mutex

// dailyUsageMemo caches the parsed daily aggregate for the date this process is
// writing, guarded by the mutex that already serializes the per-request update.
// Reading the row and decoding its JSON cost 23MB of the request path in the
// measured rig (17.5MB of it the single row read), once per request, for a row
// that this process's own writes are what change.
//
// It is a cache, not the source of truth: every write goes through to the
// database, a write failure drops the memo so the next request re-reads instead
// of merging onto a row the database never accepted, and the entry expires
// after dailyUsageMemoTTL so a second process writing the same day still
// converges. That widens the read-modify-write window a concurrent writer can
// lose from one read latency to the TTL; the retention rollup never writes a
// day that already has a row, so the live day is the only one this touches.
var (
	dailyUsageMemoRepo *db.Repo
	// dailyUsageMemoDateKey and the rest are valid only for dailyUsageMemoRepo.
	// A row cached while reading one database must never be served for another:
	// a process that opens a second database (a test's fresh file, a tenant swap,
	// a reopen after a restore) would otherwise inherit the first one's totals.
	dailyUsageMemoDateKey string
	dailyUsageMemoData    *dailyUsageRow
	dailyUsageMemoAt      time.Time
)

// dailyUsageMemoTTL bounds how long the memo may answer before the row is
// re-read. A var so tests can compress it.
var dailyUsageMemoTTL = time.Second

// readDailyUsageForUpdate returns the daily row to merge increments into: from
// the memo when it is fresh, from the database otherwise. Callers hold
// dailyUsageMu.
func (h *ChatHandler) readDailyUsageForUpdate(dateKey string) *dailyUsageRow {
	if dailyUsageMemoRepo == h.Repo && dailyUsageMemoData != nil &&
		dailyUsageMemoDateKey == dateKey &&
		time.Since(dailyUsageMemoAt) < dailyUsageMemoTTL {
		return dailyUsageMemoData
	}
	existing, err := h.Repo.GetUsageDaily(dateKey)
	if err != nil {
		// An unreadable row starts the merge empty, exactly as the uncached
		// path did with the "" the error handed it, and it is not memoized: a
		// transient read failure must not cache an empty day.
		return &dailyUsageRow{}
	}
	memo := parseDailyData(existing)
	dailyUsageMemoRepo = h.Repo
	dailyUsageMemoDateKey = dateKey
	dailyUsageMemoData = memo
	dailyUsageMemoAt = time.Now()
	return memo
}

// writeDailyUsageForUpdate writes the merged row and re-seats the memo on it.
// A failed write drops the memo. Callers hold dailyUsageMu.
func (h *ChatHandler) writeDailyUsageForUpdate(dateKey string, data *dailyUsageRow) {
	dataJSON, err := json.Marshal(data)
	if err != nil {
		log.Error("usage", "marshal daily usage failed", "error", err)
		return
	}
	if err := h.Repo.UpsertUsageDaily(dateKey, string(dataJSON)); err != nil {
		log.Error("usage", "upsert daily usage failed", "error", err)
		dropDailyUsageMemo()
		return
	}
	dailyUsageMemoRepo = h.Repo
	dailyUsageMemoDateKey = dateKey
	dailyUsageMemoData = data
	dailyUsageMemoAt = time.Now()
}

// dropDailyUsageMemo forces the next read to hit the database. Tests call it to
// isolate one case from the memo a previous case left behind.
func dropDailyUsageMemo() {
	dailyUsageMemoRepo = nil
	dailyUsageMemoDateKey = ""
	dailyUsageMemoData = nil
	dailyUsageMemoAt = time.Time{}
}

// upsertDailyUsage reads the existing daily aggregate, merges new tokens, and upserts.
func (h *ChatHandler) upsertDailyUsage(provider, model, endpoint, connectionID, apiKey string, promptTokens, completionTokens, cachedTokens int, cost float64) {
	dailyUsageMu.Lock()
	defer dailyUsageMu.Unlock()

	dateKey := time.Now().UTC().Format("2006-01-02")
	data := h.readDailyUsageForUpdate(dateKey)

	data.Requests++ // byApiKey
	data.PromptTokens += promptTokens
	data.CompletionTokens += completionTokens
	data.CachedTokens += cachedTokens
	data.Cost += cost

	data.TotalPromptTokens += promptTokens
	data.TotalCompletionToken += completionTokens
	data.TotalRequests++

	// byProvider
	if data.ByProvider == nil {
		data.ByProvider = make(map[string]dailyUsageBucket)
	}
	pp := data.ByProvider[provider]
	pp.Requests++ // byApiKey
	pp.PromptTokens += promptTokens
	pp.CompletionTokens += completionTokens
	pp.CachedTokens += cachedTokens
	pp.Cost += cost
	data.ByProvider[provider] = pp

	// byModel
	modelKey := model + "|" + provider
	if data.ByModel == nil {
		data.ByModel = make(map[string]dailyUsageModelBucket)
	}
	mm := data.ByModel[modelKey]
	mm.Requests++ // byApiKey
	mm.PromptTokens += promptTokens
	mm.CompletionTokens += completionTokens
	mm.CachedTokens += cachedTokens
	mm.Cost += cost
	if mm.RawModel == "" {
		mm.RawModel = model
	}
	if mm.Provider == "" {
		mm.Provider = provider
	}
	data.ByModel[modelKey] = mm

	// byApiKey
	apiKeyVal := maskAPIKey(apiKey)
	if apiKeyVal == "" {
		apiKeyVal = "local-no-key"
	}
	akKey := apiKeyVal + "|" + model + "|" + provider
	if data.ByApiKey == nil {
		data.ByApiKey = make(map[string]dailyUsageApiKeyBucket)
	}
	ak := data.ByApiKey[akKey]
	ak.Requests++ // byApiKey
	ak.PromptTokens += promptTokens
	ak.CompletionTokens += completionTokens
	ak.CachedTokens += cachedTokens
	ak.Cost += cost
	ak.RawModel = model
	ak.Provider = provider
	ak.APIKey = apiKeyVal
	data.ByApiKey[akKey] = ak

	// byEndpoint
	epKey := endpoint + "|" + model + "|" + provider
	if data.ByEndpoint == nil {
		data.ByEndpoint = make(map[string]dailyUsageBucket)
	}
	ep := data.ByEndpoint[epKey]
	ep.Requests++ // byApiKey
	ep.PromptTokens += promptTokens
	ep.CompletionTokens += completionTokens
	ep.CachedTokens += cachedTokens
	ep.Cost += cost
	if ep.Endpoint == "" {
		ep.Endpoint = endpoint
	}
	if ep.RawModel == "" {
		ep.RawModel = model
	}
	if ep.Provider == "" {
		ep.Provider = provider
	}
	data.ByEndpoint[epKey] = ep

	// byAccount
	if connectionID != "" {
		if data.ByAccount == nil {
			data.ByAccount = make(map[string]dailyUsageBucket)
		}
		acc := data.ByAccount[connectionID]
		acc.Requests++ // byApiKey
		acc.PromptTokens += promptTokens
		acc.CompletionTokens += completionTokens
		acc.CachedTokens += cachedTokens
		acc.Cost += cost
		if acc.RawModel == "" {
			acc.RawModel = model
		}
		if acc.Provider == "" {
			acc.Provider = provider
		}
		data.ByAccount[connectionID] = acc
	}

	// providers (legacy nested format)
	if data.Providers == nil {
		data.Providers = make(map[string]dailyUsageProviderBlock)
	}
	pd := data.Providers[provider]
	pd.PromptTokens += promptTokens
	pd.CompletionTokens += completionTokens
	pd.Requests++
	if pd.Models == nil {
		pd.Models = make(map[string]dailyUsageModel)
	}
	md := pd.Models[model]
	md.PromptTokens += promptTokens
	md.CompletionTokens += completionTokens
	md.Requests++
	pd.Models[model] = md
	data.Providers[provider] = pd

	h.writeDailyUsageForUpdate(dateKey, data)
}

// parseDailyData decodes an existing daily JSON string into the row. A row that
// cannot be decoded starts the merge empty, exactly as the uncached path did with
// the "" the error handed it: a damaged row must not lose the day's traffic, so
// the next write replaces it wholesale.
func parseDailyData(raw string) *dailyUsageRow {
	if raw == "" {
		return &dailyUsageRow{}
	}
	var row dailyUsageRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		return &dailyUsageRow{}
	}
	return &row
}

// resolveCompressionMode names the saver configuration that produced a saving,
// so the usage page's mode breakdown says which one did the work.
//
// The mode comes from the switches alone. It used to be seeded from
// savedTokens > 0, which attributed a saving from any stage to "rtk" —
// headroom-only compression was filed as RTK, and an operator could not tell
// which engine did the work.
//
// Headroom is a stage of its own rather than folded into "rtk": it is a separate
// switch, with its own engine, and an operator reading the breakdown needs to
// see it separately from the in-process savers that ran before it.
func resolveCompressionMode(ts *shared.TokenSaverConfig) string {
	hasRTK := false
	hasCaveman := false
	hasPonytail := false
	hasADHD := false
	hasHeadroom := false
	hasDedup := false
	hasCompact := false
	hasCleanup := false

	if ts != nil {
		hasRTK = ts.RTKEnabled()
		hasCaveman = ts.CavemanEnabled()
		hasPonytail = ts.PonytailEnabled()
		hasADHD = ts.ADHDEnabled()
		hasHeadroom = ts.HeadroomEnabled()
		hasDedup = ts.DedupEnabled()
		hasCompact = ts.CompactEnabled()
		hasCleanup = ts.SafeCleanupEnabled()
	}

	personaCount := 0
	if hasCaveman {
		personaCount++
	}
	if hasPonytail {
		personaCount++
	}
	if hasADHD {
		personaCount++
	}

	// "stacked" means more than one distinct stage acted on the same request:
	// RTK, dedup, headroom and the style prompts are all separate stages.
	stageCount := personaCount
	if hasRTK {
		stageCount++
	}
	if hasDedup {
		stageCount++
	}
	if hasCompact {
		stageCount++
	}
	if hasCleanup {
		stageCount++
	}
	if hasHeadroom {
		stageCount++
	}
	if stageCount > 1 {
		return "stacked"
	}
	if hasHeadroom {
		return "headroom"
	}
	if hasRTK {
		return "rtk"
	}
	if hasDedup {
		return "dedup"
	}
	if hasCompact {
		return "compact"
	}
	if hasCleanup {
		return "cleanup"
	}
	if hasCaveman {
		return "caveman"
	}
	if hasADHD {
		return "adhd"
	}
	if hasPonytail {
		return "ponytail"
	}
	// Nothing was switched on, so no stage ran. "none" rather than "rtk":
	// the old fallback claimed RTK compressed a request on an instance where
	// RTK was off, which is the one mode an operator would never question.
	return "none"
}

func (h *ChatHandler) upsertDailyUsageError(provider, model, endpoint, connectionID, apiKey, status string) {
	if status == "canceled" {
		return
	}
	dailyUsageMu.Lock()
	defer dailyUsageMu.Unlock()
	dateKey := time.Now().UTC().Format("2006-01-02")
	data := h.readDailyUsageForUpdate(dateKey)
	data.Requests++
	data.TotalRequests++
	data.Errors++

	if data.ByProvider == nil {
		data.ByProvider = make(map[string]dailyUsageBucket)
	}
	pp := data.ByProvider[provider]
	pp.Requests++
	pp.Errors++
	data.ByProvider[provider] = pp

	modelKey := model + "|" + provider
	if data.ByModel == nil {
		data.ByModel = make(map[string]dailyUsageModelBucket)
	}
	mm := data.ByModel[modelKey]
	mm.Requests++
	mm.Errors++
	if mm.RawModel == "" {
		mm.RawModel = model
	}
	if mm.Provider == "" {
		mm.Provider = provider
	}
	data.ByModel[modelKey] = mm

	h.writeDailyUsageForUpdate(dateKey, data)
}
