package chat

import (
	json "encoding/json/v2"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
)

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
	dailyUsageMemoData    map[string]any
	dailyUsageMemoAt      time.Time
)

// dailyUsageMemoTTL bounds how long the memo may answer before the row is
// re-read. A var so tests can compress it.
var dailyUsageMemoTTL = time.Second

// readDailyUsageForUpdate returns the daily row to merge increments into: from
// the memo when it is fresh, from the database otherwise. Callers hold
// dailyUsageMu.
func (h *ChatHandler) readDailyUsageForUpdate(dateKey string) map[string]any {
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
		return make(map[string]any)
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
func (h *ChatHandler) writeDailyUsageForUpdate(dateKey string, data map[string]any) {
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

	data["requests"] = getJSONInt(data, "requests") + 1
	data["promptTokens"] = getJSONInt(data, "promptTokens") + promptTokens
	data["completionTokens"] = getJSONInt(data, "completionTokens") + completionTokens
	data["cachedTokens"] = getJSONInt(data, "cachedTokens") + cachedTokens
	data["cost"] = getJSONFloat(data, "cost") + cost

	data["totalPromptTokens"] = getJSONInt(data, "totalPromptTokens") + promptTokens
	data["totalCompletionTokens"] = getJSONInt(data, "totalCompletionTokens") + completionTokens
	data["totalRequests"] = getJSONInt(data, "totalRequests") + 1

	// byProvider
	byProvider := getJSONMap(data, "byProvider")
	pp := getJSONMap(byProvider, provider)
	pp["requests"] = getJSONInt(pp, "requests") + 1
	pp["promptTokens"] = getJSONInt(pp, "promptTokens") + promptTokens
	pp["completionTokens"] = getJSONInt(pp, "completionTokens") + completionTokens
	pp["cachedTokens"] = getJSONInt(pp, "cachedTokens") + cachedTokens
	pp["cost"] = getJSONFloat(pp, "cost") + cost
	byProvider[provider] = pp
	data["byProvider"] = byProvider

	// byModel
	modelKey := model + "|" + provider
	byModel := getJSONMap(data, "byModel")
	mm := getJSONMap(byModel, modelKey)
	mm["requests"] = getJSONInt(mm, "requests") + 1
	mm["promptTokens"] = getJSONInt(mm, "promptTokens") + promptTokens
	mm["completionTokens"] = getJSONInt(mm, "completionTokens") + completionTokens
	mm["cachedTokens"] = getJSONInt(mm, "cachedTokens") + cachedTokens
	mm["cost"] = getJSONFloat(mm, "cost") + cost
	if mm["rawModel"] == nil {
		mm["rawModel"] = model
	}
	if mm["provider"] == nil {
		mm["provider"] = provider
	}
	byModel[modelKey] = mm
	data["byModel"] = byModel

	// byApiKey
	apiKeyVal := maskAPIKey(apiKey)
	if apiKeyVal == "" {
		apiKeyVal = "local-no-key"
	}
	akKey := apiKeyVal + "|" + model + "|" + provider
	byApiKey := getJSONMap(data, "byApiKey")
	ak := getJSONMap(byApiKey, akKey)
	ak["requests"] = getJSONInt(ak, "requests") + 1
	ak["promptTokens"] = getJSONInt(ak, "promptTokens") + promptTokens
	ak["completionTokens"] = getJSONInt(ak, "completionTokens") + completionTokens
	ak["cachedTokens"] = getJSONInt(ak, "cachedTokens") + cachedTokens
	ak["cost"] = getJSONFloat(ak, "cost") + cost
	ak["rawModel"] = model
	ak["provider"] = provider
	ak["apiKey"] = apiKeyVal
	byApiKey[akKey] = ak
	data["byApiKey"] = byApiKey

	// byEndpoint
	epKey := endpoint + "|" + model + "|" + provider
	byEndpoint := getJSONMap(data, "byEndpoint")
	ep := getJSONMap(byEndpoint, epKey)
	ep["requests"] = getJSONInt(ep, "requests") + 1
	ep["promptTokens"] = getJSONInt(ep, "promptTokens") + promptTokens
	ep["completionTokens"] = getJSONInt(ep, "completionTokens") + completionTokens
	ep["cachedTokens"] = getJSONInt(ep, "cachedTokens") + cachedTokens
	ep["cost"] = getJSONFloat(ep, "cost") + cost
	if ep["endpoint"] == nil {
		ep["endpoint"] = endpoint
	}
	if ep["rawModel"] == nil {
		ep["rawModel"] = model
	}
	if ep["provider"] == nil {
		ep["provider"] = provider
	}
	byEndpoint[epKey] = ep
	data["byEndpoint"] = byEndpoint

	// byAccount
	if connectionID != "" {
		byAccount := getJSONMap(data, "byAccount")
		acc := getJSONMap(byAccount, connectionID)
		acc["requests"] = getJSONInt(acc, "requests") + 1
		acc["promptTokens"] = getJSONInt(acc, "promptTokens") + promptTokens
		acc["completionTokens"] = getJSONInt(acc, "completionTokens") + completionTokens
		acc["cachedTokens"] = getJSONInt(acc, "cachedTokens") + cachedTokens
		acc["cost"] = getJSONFloat(acc, "cost") + cost
		if acc["rawModel"] == nil {
			acc["rawModel"] = model
		}
		if acc["provider"] == nil {
			acc["provider"] = provider
		}
		byAccount[connectionID] = acc
		data["byAccount"] = byAccount
	}

	// providers (legacy nested format)
	providers := getJSONMap(data, "providers")
	pd := getJSONMap(providers, provider)
	pd["promptTokens"] = getJSONInt(pd, "promptTokens") + promptTokens
	pd["completionTokens"] = getJSONInt(pd, "completionTokens") + completionTokens
	pd["requests"] = getJSONInt(pd, "requests") + 1

	models := getJSONMap(pd, "models")
	md := getJSONMap(models, model)
	md["promptTokens"] = getJSONInt(md, "promptTokens") + promptTokens
	md["completionTokens"] = getJSONInt(md, "completionTokens") + completionTokens
	md["requests"] = getJSONInt(md, "requests") + 1
	models[model] = md
	pd["models"] = models
	providers[provider] = pd
	data["providers"] = providers

	h.writeDailyUsageForUpdate(dateKey, data)
}

// parseDailyData parses an existing daily JSON string into a mutable map.
func parseDailyData(raw string) map[string]any {
	if raw == "" {
		return make(map[string]any)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return make(map[string]any)
	}
	return m
}

// getJSONInt extracts an int from a JSON map. Straight from a parse the value is
// float64; an increment this same code wrote back into the memo's map is an int,
// and the memo keeps that map across requests where a re-parse per request used
// to normalise every value back to float64. Reading only float64 here froze
// every counter at its first increment, so both are read.
func getJSONInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

func getJSONFloat(m map[string]any, key string) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}

// getJSONMap extracts or creates a nested map from a JSON map.
func getJSONMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if sub, ok := v.(map[string]any); ok {
			return sub
		}
	}
	return make(map[string]any)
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
	data["requests"] = getJSONInt(data, "requests") + 1
	data["totalRequests"] = getJSONInt(data, "totalRequests") + 1
	data["errors"] = getJSONInt(data, "errors") + 1

	byProvider := getJSONMap(data, "byProvider")
	pp := getJSONMap(byProvider, provider)
	pp["requests"] = getJSONInt(pp, "requests") + 1
	pp["errors"] = getJSONInt(pp, "errors") + 1
	byProvider[provider] = pp
	data["byProvider"] = byProvider

	modelKey := model + "|" + provider
	byModel := getJSONMap(data, "byModel")
	mm := getJSONMap(byModel, modelKey)
	mm["requests"] = getJSONInt(mm, "requests") + 1
	mm["errors"] = getJSONInt(mm, "errors") + 1
	if mm["rawModel"] == nil {
		mm["rawModel"] = model
	}
	if mm["provider"] == nil {
		mm["provider"] = provider
	}
	byModel[modelKey] = mm
	data["byModel"] = byModel

	h.writeDailyUsageForUpdate(dateKey, data)
}
