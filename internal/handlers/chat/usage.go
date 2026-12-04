package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/detection"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/usagetracker"
)

// shouldLogRequestDetail reports whether a request detail row may be written.
// The settings row is the request's own holder, so the check costs no read of
// its own on the request path.
func (h *ChatHandler) shouldLogRequestDetail(ctx context.Context, isError bool) bool {
	if h == nil || h.Repo == nil {
		return true
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil {
		return true
	}
	if settings.ObservabilityMode == "off" {
		return false
	}
	if settings.ObservabilityMode == "errors_only" && !isError {
		return false
	}
	return true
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

const maxPersistedErrorLen = 512

// LogFailure persists a bounded, credential-free diagnostic for a failed or
// aborted request. It intentionally does not touch usageHistory/daily totals.
//
// ctx is the request context, and it is not optional: the abort verdict is
// taken from it, so a call site that passes a nil context records a client
// abort as an ordinary 502 while the response says 499. The same context and
// the same classifier decide both, so the row and the response agree.
func (h *ChatHandler) LogFailure(
	ctx context.Context,
	info *UsageLogInfo,
	usage *translator.OpenAIUsage,
	err error,
	latencyMs int64,
	requestBody []byte,
	metrics *streamMetrics,
) {
	if info == nil || h.Repo == nil || err == nil {
		return
	}
	if usage == nil {
		usage = &translator.OpenAIUsage{}
	}
	now := time.Now().UTC()
	reqID := fmt.Sprintf("%d-%s", now.UnixMilli(), info.Model)
	tokens := map[string]int{
		"prompt_tokens":               usage.PromptTokens,
		"completion_tokens":           usage.CompletionTokens,
		"cached_tokens":               usage.GetCachedTokens(),
		"cache_creation_input_tokens": usage.CacheCreationInputTokens,
	}
	addCacheCreationSplit(tokens, usage)
	if info.SavedTokens > 0 {
		tokens["original_input_tokens"] = info.OriginalInputTokens
		tokens["compressed_input_tokens"] = info.OriginalInputTokens - info.SavedTokens
		tokens["saved_tokens"] = info.SavedTokens
		tokens["saved_percent"] = info.SavedPercent
	}
	statusCode := http.StatusBadGateway
	var upstreamErr *upstreamError
	if errors.As(err, &upstreamErr) && upstreamErr.StatusCode > 0 {
		statusCode = upstreamErr.StatusCode
	}
	if isClientCanceled(ctx, err) {
		statusCode = StatusClientClosedRequest
	}
	message := extractErrorText([]byte(err.Error()))
	if message == "" {
		var upstreamErr *upstreamError
		if errors.As(err, &upstreamErr) {
			message = extractErrorText(upstreamErr.Body)
		}
	}
	if message == "" {
		message = "request failed"
	}
	message = sanitizeDetailError(message)
	var responseContent string
	if metrics != nil {
		responseContent = metrics.ResponseBuf.String()
		if len(responseContent) > constants.MaxResponseContentLen {
			responseContent = truncateDetailText(responseContent, constants.MaxResponseContentLen, "...[truncated]")
		}
	}
	startedAt := info.StartedAt
	if startedAt.IsZero() {
		startedAt = now.Add(-time.Duration(latencyMs) * time.Millisecond)
	}

	status := "error"
	if isClientCanceled(ctx, err) || statusCode == StatusClientClosedRequest {
		status = "canceled"
	}

	var openaiReq translator.OpenAIRequest
	_ = json.Unmarshal(requestBody, &openaiReq)
	tools := detection.ExtractToolCallsFromOpenAIMessages(openaiReq.Messages)
	findings := detection.DetectLoops(tools, message)
	var loopWarning string

	failurePayload := map[string]any{
		"id":             reqID,
		"provider":       info.Provider,
		"model":          info.Model,
		"requestedModel": info.RequestedModel,
		"connectionId":   info.ConnectionID,
		"connName":       info.ConnName,
		"connEmail":      info.ConnEmail,
		"account":        info.AccountLabel(),
		"apiKey":         maskAPIKey(info.APIKey),
		"combo":          info.ComboName,
		"protocol":       info.Protocol,
		"cacheSource":    info.CacheSource,
		"status":         status,
		"timestamp":      now.Format("2006-01-02T15:04:05.000Z"),
		"startedAt":      startedAt.Format("2006-01-02T15:04:05.000Z"),
		"endedAt":        now.Format("2006-01-02T15:04:05.000Z"),
		"latency": map[string]int64{
			"ttft":  metricsTTFT(metrics),
			"total": latencyMs,
		},
		"tokens":   tokens,
		"request":  map[string]any{"messages": extractMessagesForLogging(openaiReq.Messages)},
		"response": map[string]any{"error": message, "status": statusCode, "content": responseContent},
	}
	if len(findings) > 0 {
		failurePayload["anomalies"] = findings
		loopWarning = findings[0].Message
	}

	if rec := FallbackAttemptRecorderFrom(ctx); rec != nil {
		if attempts := rec.Snapshot(); len(attempts) > 0 {
			failurePayload["attempts"] = attempts
		}
	}
	// The settings read decides whether a row is written at all, so the mask
	// runs only then: observability "off" pays no scan for a payload that is
	// never stored. A failed request is the one an operator re-reads most, and
	// its row goes to disk like any other — mask the pasted credentials out of
	// it before the marshal.
	logDetail := h.shouldLogRequestDetail(ctx, true)
	if logDetail {
		failurePayload = redactStoredSecrets(failurePayload)
	}

	reqData, marshalErr := json.Marshal(failurePayload)
	if marshalErr != nil {
		return
	}

	isProxyBlocked := upstreamErr != nil && strings.Contains(string(upstreamErr.Body), `"proxy_error"`)

	failureRepo := h.Repo
	failureID, failureProvider := reqID, info.Provider
	failureModel, failureConn := info.Model, info.ConnectionID
	failureData := string(reqData)
	failureAPIKey, failureEndpoint := info.APIKey, info.Endpoint

	enqueueUsageWrite(func() {
		if logDetail {
			if insertErr := failureRepo.InsertRequestDetail(
				failureID,
				failureProvider,
				failureModel,
				failureConn,
				"error",
				failureData,
			); insertErr != nil {
				log.Error("usage", "insert failed request detail failed", "error", insertErr)
			}
		}
		if !isProxyBlocked {
			h.upsertDailyUsageError(failureProvider, failureModel, failureEndpoint, failureConn, failureAPIKey, status)
		}
	})

	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp:        now.Format(time.RFC3339),
		Model:            info.Model,
		Provider:         info.Provider,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		CachedTokens:     usage.GetCachedTokens(),
		Status:           status,
		RequestedModel:   info.RequestedModel,
		ComboName:        info.ComboName,
		LatencyMs:        latencyMs,
		LoopWarning:      loopWarning,
	}, h.Repo)

	observ.RecordRequest(info.Provider, info.Model, info.Endpoint, statusCode)
	observ.RecordDuration(info.Provider, info.Model, time.Duration(latencyMs)*time.Millisecond)
}

func metricsTTFT(metrics *streamMetrics) int64 {
	if metrics == nil {
		return 0
	}
	return metrics.TTFT
}

func sanitizeDetailError(message string) string {
	return truncateDetailText(message, maxPersistedErrorLen, "...[truncated]")
}

// truncateDetailText bounds text stored in a request-detail row.
//
// The cut is by byte, so it can land inside a multi-byte rune and leave a
// fragment that is no longer valid UTF-8. encoding/json/v2 — the marshaler
// used for these rows — rejects such a string outright instead of replacing
// the bad bytes as encoding/json v1 did, so one CJK or emoji character
// straddling the limit used to fail the whole marshal and silently drop the
// row, the daily aggregate and the recent-requests entry with it.
//
// Invalid bytes are scrubbed on the untruncated path too: a value that
// arrived already malformed is just as fatal to the marshal as one this
// function damaged. The ContainsFunc guard keeps that path free — measured
// at 0 allocs/op — by returning the original string when nothing needs
// fixing. The truncated path allocates once for the concatenated result,
// which is what the bare s[:max] + suffix did as well.
func truncateDetailText(s string, max int, suffix string) string {
	if len(s) > max {
		if !strings.ContainsFunc(s[:max], isInvalidRune) {
			return s[:max] + suffix
		}
		return strings.ToValidUTF8(s[:max], "") + suffix
	}
	if !strings.ContainsFunc(s, isInvalidRune) {
		return s
	}
	return strings.ToValidUTF8(s, "")
}

// isInvalidRune reports whether r is a byte sequence Go could not decode.
func isInvalidRune(r rune) bool { return r == utf8.RuneError }

// LogUsage is the exported method to persist a usage record and update connection metadata.
func (h *ChatHandler) LogUsage(ctx context.Context, info *UsageLogInfo, usage *translator.OpenAIUsage, latencyMs int64, requestBody []byte, metrics *streamMetrics) {
	h.logUsage(ctx, info, usage, latencyMs, requestBody, metrics)
}

// logUsage persists a usage record and updates connection metadata.
// addCacheCreationSplit records Anthropic's per-window split of a cache write
// beside the total. An upstream that does not report it leaves both at zero, so
// a row that never carried the split stays distinguishable from a 5m-only write.
func addCacheCreationSplit(tokens map[string]int, usage *translator.OpenAIUsage) {
	if usage.CacheCreation5mInputTokens > 0 {
		tokens["cache_creation_5m_input_tokens"] = usage.CacheCreation5mInputTokens
	}
	if usage.CacheCreation1hInputTokens > 0 {
		tokens["cache_creation_1h_input_tokens"] = usage.CacheCreation1hInputTokens
	}
}

// cacheCreationSplitJSON renders the split as comma-free JSON members, or ""
// when the upstream never reported it. joinJSONTail adds the separators.
func cacheCreationSplitJSON(usage *translator.OpenAIUsage) string {
	var parts []string
	if usage.CacheCreation5mInputTokens > 0 {
		parts = append(parts, fmt.Sprintf(`"cache_creation_5m_input_tokens":%d`, usage.CacheCreation5mInputTokens))
	}
	if usage.CacheCreation1hInputTokens > 0 {
		parts = append(parts, fmt.Sprintf(`"cache_creation_1h_input_tokens":%d`, usage.CacheCreation1hInputTokens))
	}
	return strings.Join(parts, ",")
}

func (h *ChatHandler) logUsage(ctx context.Context, info *UsageLogInfo, usage *translator.OpenAIUsage, latencyMs int64, requestBody []byte, metrics *streamMetrics) {
	if usage == nil {
		usage = &translator.OpenAIUsage{}
	}

	var ttftMs int64
	var respContent string
	if metrics != nil {
		ttftMs = metrics.TTFT
		respContent = metrics.ResponseBuf.String()
		if len(respContent) > constants.MaxResponseContentLen {
			respContent = truncateDetailText(respContent, constants.MaxResponseContentLen, "...[truncated]")
		}
		metrics.OutputTokens = usage.CompletionTokens
	}

	evidence := estimateUsageEvidence(usage, requestBody, respContent)

	totalTokens := usage.PromptTokens + usage.CompletionTokens
	cachedTokens := usage.GetCachedTokens()
	cacheCreationTokens := usage.CacheCreationInputTokens

	// prompt_tokens is cache-inclusive, so the cached and cache-creation counts
	// are handed over too: the formula takes them out of the input rate and
	// charges them at their own, cheaper rate. The provider matters because
	// gateways can price the same model differently.
	cost := pricing.EstimateCost(info.Provider, info.Model, pricing.TokenCounts{
		PromptTokens:          usage.PromptTokens,
		CompletionTokens:      usage.CompletionTokens,
		CachedTokens:          cachedTokens,
		CacheCreationTokens:   cacheCreationTokens,
		CacheCreation1hTokens: usage.CacheCreation1hInputTokens,
		ReasoningTokens:       usage.ReasoningTokens(),
	})
	metaJSON := fmt.Sprintf(`{"provider":"%s","model":"%s","connectionId":"%s"}`, info.Provider, info.Model, info.ConnectionID)

	// Built only when an Info line will actually be emitted: at LOG_LEVEL=error
	// — the level most deployments run at — the slice, the two metric calls and
	// the formatted compression summary were all discarded by shouldLog.
	if log.InfoEnabled() {
		usageKVs := []any{
			"provider", info.Provider, "model", info.Model,
			"prompt", usage.PromptTokens, "completion", usage.CompletionTokens, "cached", cachedTokens,
			"cache_creation", cacheCreationTokens, "cache_creation_5m", usage.CacheCreation5mInputTokens,
			"cache_creation_1h", usage.CacheCreation1hInputTokens,
			"ttft_ms", ttftMs, "latency_ms", latencyMs, "cost", cost,
		}
		if metrics != nil {
			usageKVs = append(usageKVs, "tok_per_sec", metrics.TokPerSec(), "max_gap_ms", metrics.MaxGapMs)
		}
		if info.SavedTokens > 0 {
			usageKVs = append(usageKVs, "compressed", fmt.Sprintf("%d->%d (%d%% saved)", info.OriginalInputTokens, info.OriginalInputTokens-info.SavedTokens, info.SavedPercent))
		}
		log.Info("usage", "logged", append(usageKVs, info.ConnIdentityKV()...)...)
	}

	// Reconcile the limiter's TPM reservation against what the turn actually
	// cost. Without this the bucket is charged an estimate forever: a key whose
	// prompts are consistently under-estimated spends past the limit that
	// exists to bound exactly that.
	//
	// The reservation was taken before dispatch, from a body the gateway may
	// since have rewritten, so the real total is the only honest number to
	// settle against.
	middleware.SettleTokenUsageFromContext(ctx, totalTokens)

	// reasoning_tokens belongs here for the same reason as the cache figures:
	// the stored row is what the dashboard bills and charts from, so omitting
	// it makes every reasoning turn look cheaper than it was.
	tokensJSON := fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"cached_tokens":%d,"cache_creation_input_tokens":%d,"reasoning_tokens":%d%s}`,
		usage.PromptTokens, usage.CompletionTokens, totalTokens, cachedTokens, cacheCreationTokens,
		usage.ReasoningTokens(), joinJSONTail(cacheCreationSplitJSON(usage), usageEvidenceJSON(evidence)))
	// The caller is recorded beside the upstream credential (#365). A per-key
	// token budget is measured from what THAT client spent, and
	// usageHistory.apiKey holds the provider credential — which attributed every
	// request to a backend account and left the budget reading zero forever.
	clientKey := ""
	if caller := middleware.AuthenticatedApiKeyFromContext(ctx); caller != nil {
		clientKey = maskAPIKey(caller.Key)
	}
	// The three persistence units below leave the response goroutine: the row,
	// the detail payload and the daily aggregate are booked by the usage
	// writer in the order they are enqueued here. Everything the client or the
	// limiter can observe (metrics, TPM settlement, the recent-requests ring)
	// stays synchronous.
	repo := h.Repo
	usageProvider, usageModel := info.Provider, info.Model
	usageConnID, usageAPIKey, usageEndpoint := info.ConnectionID, info.APIKey, info.Endpoint
	usagePrompt, usageCompletion := usage.PromptTokens, usage.CompletionTokens
	usageTotal := totalTokens
	// The request's rows go into one bundle and one transaction. The detail row
	// is filled in below when detail logging is on; without it the bundle is a
	// history row alone, which is what a logs-off deployment writes anyway.
	// A pointer, not a value: the detail row below is filled in after this
	// enqueue, and the job must see it. Both writes stay in the same job, so the
	// bundle is fully built before the worker runs it.
	bundle := &db.UsageBundleWrite{
		Provider: usageProvider, Model: usageModel, ConnectionID: usageConnID,
		APIKey: maskAPIKey(usageAPIKey), Endpoint: usageEndpoint,
		PromptTokens: usagePrompt, CompletionTkns: usageCompletion,
		Cost: cost, Status: "success", TotalTokens: usageTotal,
		Meta: metaJSON, TokensJSON: tokensJSON, ClientKey: clientKey,
	}

	// Prometheus mirrors the row that was just inserted: a request is counted
	// once, labelled with the provider/model the usage row names, and never
	// with the caller's API key.
	observ.RecordUsage(
		info.Provider, info.Model, info.Endpoint, http.StatusOK,
		time.Duration(latencyMs)*time.Millisecond,
		usage.PromptTokens, usage.CompletionTokens,
		cost*1_000_000, ttftMs,
	)

	now := time.Now().UTC()
	reqID := fmt.Sprintf("%d-%s", now.UnixMilli(), info.Model)

	if h.Repo != nil && (info.SavedTokens > 0 || info.OriginalInputTokens > 0) {
		mode := resolveCompressionMode(h.TokenSaver)
		skipReason := ""
		if info.SavedTokens == 0 {
			skipReason = "no_savings"
		}
		compressionRec := db.CompressionAnalyticsRecord{
			Timestamp:              now.Format(time.RFC3339),
			Provider:               info.Provider,
			Model:                  info.Model,
			Mode:                   mode,
			OriginalTokens:         info.OriginalInputTokens,
			CompressedTokens:       info.OriginalInputTokens - info.SavedTokens,
			TokensSaved:            info.SavedTokens,
			DurationMs:             int(latencyMs),
			RequestID:              reqID,
			ActualPromptTokens:     usage.PromptTokens,
			ActualCompletionTokens: usage.CompletionTokens,
			ActualTotalTokens:      totalTokens,
			ActualCacheReadTokens:  cachedTokens,
			ActualCacheWriteTokens: cacheCreationTokens,
			SkipReason:             skipReason,
		}
		compressionRepo := h.Repo
		enqueueUsageWrite(func() {
			_ = compressionRepo.InsertCompressionAnalytics(context.Background(), compressionRec)
		})
	}
	var openaiReq translator.OpenAIRequest
	_ = json.Unmarshal(requestBody, &openaiReq)
	tools := detection.ExtractToolCallsFromOpenAIMessages(openaiReq.Messages)
	findings := detection.DetectLoops(tools, "")
	var loopWarning string
	reqMsgs := extractMessagesForLogging(openaiReq.Messages)

	// The five base keys are always stored, zero included; the rest stay zero
	// unless the upstream or the compressor reported them, which the omitzero
	// tags turn into absence — the same shape the map's conditional inserts gave.
	tokensMap := requestDetailTokens{
		PromptTokens:          usage.PromptTokens,
		CompletionTokens:      usage.CompletionTokens,
		CachedTokens:          cachedTokens,
		CacheCreationInTokens: cacheCreationTokens,
		ReasoningTokens:       usage.ReasoningTokens(),
	}
	tokensMap.CacheCreation5mIn = usage.CacheCreation5mInputTokens
	tokensMap.CacheCreation1hIn = usage.CacheCreation1hInputTokens
	if info.SavedTokens > 0 {
		tokensMap.OriginalInputTokens = info.OriginalInputTokens
		tokensMap.CompressedInputTokens = info.OriginalInputTokens - info.SavedTokens
		tokensMap.SavedTokens = info.SavedTokens
		tokensMap.SavedPercent = info.SavedPercent
	}

	startedAtUsage := info.StartedAt
	if startedAtUsage.IsZero() {
		startedAtUsage = now.Add(-time.Duration(latencyMs) * time.Millisecond)
	}

	row := requestDetailRow{
		ID:             reqID,
		Provider:       info.Provider,
		Model:          info.Model,
		RequestedModel: info.RequestedModel,
		ConnectionID:   info.ConnectionID,
		ConnName:       info.ConnName,
		ConnEmail:      info.ConnEmail,
		Account:        info.AccountLabel(),
		APIKey:         maskAPIKey(info.APIKey),
		Combo:          info.ComboName,
		Protocol:       info.Protocol,
		CacheSource:    info.CacheSource,
		Status:         "success",
		Timestamp:      now.Format("2006-01-02T15:04:05.000Z"),
		StartedAt:      startedAtUsage.Format("2006-01-02T15:04:05.000Z"),
		EndedAt:        now.Format("2006-01-02T15:04:05.000Z"),
		Latency:        requestDetailLatency{Ttft: ttftMs, Total: latencyMs},
		Tokens:         tokensMap,
		Cost:           cost,
		Response:       requestDetailResponse{Content: collapseOversizedDataURLForLog(respContent)},
	}
	row.Request.Messages = reqMsgs
	if len(findings) > 0 {
		row.Anomalies = findings
		loopWarning = findings[0].Message
	}
	if rec := FallbackAttemptRecorderFrom(ctx); rec != nil {
		if attempts := rec.Snapshot(); len(attempts) > 0 {
			row.Attempts = attempts
		}
	}
	// The settings read decides the row's fate: the mask runs only when a row
	// will actually be written, so "off"/"errors_only" on a success pays no
	// scan for a payload that is never stored. The row goes to disk, so a
	// credential the client pasted is masked out of it before the write.
	logDetail := h.shouldLogRequestDetail(ctx, false)
	reqData, err := json.Marshal(row)
	if err != nil {
		log.Error("usage", "marshal request detail failed", "error", err)
		return
	}
	if logDetail {
		if masked, changed := redactStoredDetailBytes(reqData); changed {
			reqData = masked
		}
	}
	// Only the write leaves.
	if logDetail {
		bundle.DetailID, bundle.DetailData = reqID, string(reqData)
	}

	// Enqueued here, after the detail fields are set: the async worker runs a
	// job inline when the writer is in synchronous mode (tests, and the
	// deploy-time switch), so a bundle enqueued earlier would land without the
	// detail row beside it.
	enqueueUsageWrite(func() {
		if repo == nil {
			return
		}
		if err := repo.WriteUsageBundle(*bundle); err != nil {
			log.Error("usage", "insert failed", "error", err)
		}
	})

	dailyProvider, dailyModel, dailyEndpoint := info.Provider, info.Model, info.Endpoint
	dailyConn, dailyAPIKey := info.ConnectionID, info.APIKey
	dailyPrompt, dailyCompletion, dailyCached := usage.PromptTokens, usage.CompletionTokens, cachedTokens
	enqueueUsageWrite(func() {
		h.upsertDailyUsage(dailyProvider, dailyModel, dailyEndpoint, dailyConn, dailyAPIKey, dailyPrompt, dailyCompletion, dailyCached, cost)
	})

	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp:        now.Format(time.RFC3339),
		Model:            info.Model,
		Provider:         info.Provider,
		RequestedModel:   info.RequestedModel,
		ComboName:        info.ComboName,
		LatencyMs:        latencyMs,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		CachedTokens:     cachedTokens,
		Status:           "ok",
		LoopWarning:      loopWarning,
	}, h.Repo)
}

// extractRequestMessages extracts truncated messages from the request body for logging.
func extractRequestMessages(body []byte) []loggedMessage {
	var req translator.OpenAIRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}
	return extractMessagesForLogging(req.Messages)
}

func extractMessagesForLogging(messages []translator.OpenAIMessage) []loggedMessage {
	if len(messages) == 0 {
		return nil
	}
	msgs := make([]loggedMessage, 0, len(messages))
	for _, m := range messages {
		content := extractContent(m.Content)
		content = truncateDetailText(content, constants.MaxMessageContentLen, "...")
		entry := loggedMessage{Role: m.Role, Content: content}
		if len(m.ToolCalls) > 0 {
			names := make([]string, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				names = append(names, toolCallSignature(tc.Function.Name, tc.Function.Arguments))
			}
			entry.ToolCalls = strings.Join(names, ",")
		}
		msgs = append(msgs, entry)
	}
	if len(msgs) > constants.MaxLoggedMessages {
		msgs = msgs[len(msgs)-constants.MaxLoggedMessages:]
	}
	return msgs
}

// toolCallSignature renders one tool call as "name#hash8" for request-detail logs.
// The full arguments can be large, secret-laden or schema-quirked, so the log
// keeps only the name (what the loop detector actually reports) plus a short
// hash of the arguments (enough to prove in the detail modal whether the
// flagged calls were really identical, which is the stuck-loop definition).
func toolCallSignature(name, args string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(args)))
	return fmt.Sprintf("%s#%08x", name, h.Sum32())
}

// extractContent handles content that is either a string or array of content blocks.
func extractContent(content any) string {
	// Compaction runs here, before the per-message truncation the caller
	// applies, because that truncation cuts by byte: an inline image reaching it
	// is cut to a corrupt half-image no viewer can read, and its real size and
	// identity are already gone by the time the stored row is redacted. The
	// reference takes the full value's place inside the shared budget below.
	content = compactOversizedImages(content)
	switch v := content.(type) {
	case string:
		return v
	case []any:
		// One shared budget for the whole array: constants.MaxMessageContentLen
		// is the cap the caller applies anyway. Every append is cut to what is
		// left of it, so neither many blocks nor one oversized block can grow
		// past it — building a preview the caller would throw away buys nothing.
		var b strings.Builder
		for _, block := range v {
			if b.Len() >= constants.MaxMessageContentLen {
				b.WriteString(" ...")
				break
			}
			m, ok := block.(map[string]any)
			if !ok {
				continue
			}
			// A Claude block carries its text under text/thinking/tool_use.input/
			// tool_result.content, never all under "text". Reading only "text"
			// logged every tool turn as an empty message, so the detail view
			// showed a 186k-token request as twenty empty rows and a lost tool
			// result could not be diagnosed from it.
			switch blockType(m) {
			case "tool_use":
				// Name only. The arguments are already logged by the entry
				// builder as `name#hash8` (toolCallSignature), and serialising
				// an arbitrary tool payload here would allocate in proportion to
				// a body the preview is about to discard.
				name, _ := m["name"].(string)
				writePreview(&b, "[tool_use "+truncateDetailText(name, 100, "...")+"]")
			case "tool_result":
				// A string is the shape a tool result actually has; anything
				// else gets a marker rather than a recursive walk of a payload
				// this preview would discard anyway.
				out, _ := m["content"].(string)
				writePreview(&b, "[tool_result "+truncateDetailText(out, 400, "...")+"]")
			case "thinking":
				// Checked assertion: a thinking block whose payload is null or
				// not a string used to panic the very request this log describes.
				thought, _ := m["thinking"].(string)
				writePreview(&b, "[thinking "+truncateDetailText(thought, 200, "...")+"]")
			}
			if preview := imageBlockPreview(m); preview != "" {
				writePreview(&b, preview)
			}
			if text, ok := m["text"].(string); ok {
				writePreview(&b, truncateDetailText(text, constants.MaxMessageContentLen, "..."))
			}
		}
		return b.String()
	default:
		return fmt.Sprintf("%v", content)
	}
}

// imageBlockPreview renders an inline media block as the compact reference
// compaction produced, or "" when the block carries no inline image.
// Without it the block loop appended nothing for image_url/file blocks, so an
// image was dropped from the stored row before redaction ever ran and the row
// kept no trace of it at all. A block at or under the limit renders nothing
// here and keeps its ordinary path.
func imageBlockPreview(m map[string]any) string {
	if inner, ok := m["image_url"].(map[string]any); ok {
		if ref, ok := inner["url"].(map[string]any); ok {
			if raw, err := json.Marshal(ref); err == nil {
				return string(raw)
			}
		}
	}
	if inner, ok := m["file"].(map[string]any); ok {
		if ref, ok := inner["file_data"].(map[string]any); ok {
			if raw, err := json.Marshal(ref); err == nil {
				return string(raw)
			}
		}
	}
	return ""
}

// writePreview appends one separator-prefixed fragment, cut to whatever is left
// of the shared budget. The cut happens before the copy, so a fragment the
// budget cannot hold is never built.
func writePreview(b *strings.Builder, fragment string) {
	remaining := constants.MaxMessageContentLen - b.Len()
	if remaining <= 0 {
		return
	}
	if b.Len() > 0 {
		b.WriteString(" ")
		remaining--
	}
	if len(fragment) > remaining {
		fragment = truncateDetailText(fragment, remaining, "")
	}
	b.WriteString(fragment)
}

// blockType names a content block by its own type field, falling back to the
// key that carries its payload for clients that omit it.
func blockType(m map[string]any) string {
	if t, ok := m["type"].(string); ok && t != "" {
		return t
	}
	switch {
	case m["input"] != nil:
		return "tool_use"
	case m["tool_use_id"] != nil:
		return "tool_result"
	case m["thinking"] != nil:
		return "thinking"
	}
	return ""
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

// maskAPIKey returns a masked version of an API key for storage. The canonical
// implementation lives in handlerutil so the usage-stats reader can derive the
// same mask from a stored row to recover the key's name.
func maskAPIKey(key string) string {
	return handlerutil.MaskAPIKey(key)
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
