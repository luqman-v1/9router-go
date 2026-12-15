package db

// CompressionModeStats holds per-mode compression statistics.
type CompressionModeStats struct {
	Count         int64   `json:"count"`
	TokensSaved   int64   `json:"tokensSaved"`
	AvgSavingsPct float64 `json:"avgSavingsPct"`
	Skipped       int64   `json:"skipped,omitempty"`
}

// CompressionProviderStats holds per-provider compression statistics.
type CompressionProviderStats struct {
	Count       int64 `json:"count"`
	TokensSaved int64 `json:"tokensSaved"`
}

// CompressionModelStats holds per-model compression statistics.
type CompressionModelStats struct {
	Count         int64   `json:"count"`
	TokensSaved   int64   `json:"tokensSaved"`
	AvgSavingsPct float64 `json:"avgSavingsPct"`
}

// CompressionHourBucket represents an hourly time bucket for trend charts.
type CompressionHourBucket struct {
	Hour        string `json:"hour"`
	Count       int64  `json:"count"`
	TokensSaved int64  `json:"tokensSaved"`
}

// CompressionTopSaver represents a top compression run for inspection.
type CompressionTopSaver struct {
	RequestID        string  `json:"requestId"`
	Timestamp        string  `json:"timestamp"`
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	Mode             string  `json:"mode"`
	OriginalTokens   int64   `json:"originalTokens"`
	CompressedTokens int64   `json:"compressedTokens"`
	TokensSaved      int64   `json:"tokensSaved"`
	SavingsPct       float64 `json:"savingsPct"`
	DurationMs       int64   `json:"durationMs"`
	EstimatedUsd     float64 `json:"estimatedUsd"`
}

// CompressionRealUsage aggregates upstream LLM token counts and dollar savings.
type CompressionRealUsage struct {
	RequestsWithReceipts int64            `json:"requestsWithReceipts"`
	PromptTokens         int64            `json:"promptTokens"`
	CompletionTokens     int64            `json:"completionTokens"`
	TotalTokens          int64            `json:"totalTokens"`
	CacheReadTokens      int64            `json:"cacheReadTokens"`
	CacheWriteTokens     int64            `json:"cacheWriteTokens"`
	EstimatedUsdSaved    float64          `json:"estimatedUsdSaved"`
	BySource             map[string]int64 `json:"bySource"`
}

// CompressionRTKCategoryStats holds one RTK filter's savings over a window.
type CompressionRTKCategoryStats struct {
	Count             int64 `json:"count"`
	TokensSaved       int64 `json:"tokensSaved"`
	CompressedOutputs int64 `json:"compressedOutputs"`
}

// CompressionAnalyticsSummary matches the OmniRoute summary payload.
type CompressionAnalyticsSummary struct {
	TotalRequests    int64                               `json:"totalRequests"`
	TotalTokensSaved int64                               `json:"totalTokensSaved"`
	AvgSavingsPct    float64                             `json:"avgSavingsPct"`
	AvgDurationMs    int64                               `json:"avgDurationMs"`
	ByMode           map[string]CompressionModeStats     `json:"byMode"`
	ByProvider       map[string]CompressionProviderStats `json:"byProvider"`
	ByModel          map[string]CompressionModelStats    `json:"byModel"`
	// Trend is the hourly series over the selected window. Named for what it
	// is rather than the length it had when the window was hardcoded to 24h:
	// the series now covers whatever the operator picked.
	Trend        []CompressionHourBucket `json:"trend"`
	TotalSkipped int64                   `json:"totalSkipped"`
	BySkipReason map[string]int64        `json:"bySkipReason,omitempty"`
	// Period is the window these numbers describe, echoed from the request so a
	// client can tell an empty window from one the server answered for a
	// different period.
	Period string `json:"period"`
	// TruncatedProviders and TruncatedModels report how many distinct values
	// were dropped from each breakdown to stay under maxBreakdownGroups. Zero
	// means the breakdown is complete.
	TruncatedProviders  int                   `json:"truncatedProviders"`
	TruncatedModels     int                   `json:"truncatedModels"`
	ValidationFallbacks int64                 `json:"validationFallbacks"`
	RealUsage           CompressionRealUsage  `json:"realUsage"`
	RoiTokensPerMs      float64               `json:"roiTokensPerMs"`
	TopSavers           []CompressionTopSaver `json:"topSavers"`
	// ByRTKCategory is the per-filter breakdown of RTK's savings over the
	// window: which filters compressed how many outputs for how many tokens.
	ByRTKCategory map[string]CompressionRTKCategoryStats `json:"byRtkCategory,omitempty"`
}

// CompressionAnalyticsRecord represents a single run to record in compressionAnalytics table.
type CompressionAnalyticsRecord struct {
	Timestamp              string
	Provider               string
	Model                  string
	Mode                   string
	OriginalTokens         int
	CompressedTokens       int
	TokensSaved            int
	DurationMs             int
	RequestID              string
	ActualPromptTokens     int
	ActualCompletionTokens int
	ActualTotalTokens      int
	ActualCacheReadTokens  int
	ActualCacheWriteTokens int
	EstimatedUsdSaved      float64
	SkipReason             string
	// RTKCategoryCounts is the per-filter breakdown of this run's savings as a
	// JSON object (filter id -> {count, tokensSaved, outputs}). Empty for a run
	// RTK did not compress. Stored as text, so both engines carry one shape.
	RTKCategoryCounts string
}

// maxBreakdownGroups caps how many providers or models one breakdown returns.
// A ledger that has seen thousands of model strings would otherwise produce a
// response no table renders and no operator reads. What is dropped is the
// smallest contributor, and the response reports how many were left out rather
// than presenting a truncated list as the whole one.
const maxBreakdownGroups = 50

// dropCount reports how many groups a capped breakdown left out: the distinct
// count minus the rows the LIMIT let through. A failed count returns 0 rather
// than a negative number, because "we could not tell" must not read as more.
func dropCount(total, kept int) int {
	if total <= kept {
		return 0
	}
	return total - kept
}
