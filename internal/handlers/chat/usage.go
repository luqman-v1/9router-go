package chat

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/detection"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/usagetracker"
	"9router/proxy/internal/webhook"
)

// reqIDNonce returns 8 hex characters from crypto/rand. crypto/rand.Read never
// fails on the platforms this binary targets (Go 1.24+ guarantee), and a call
// that could not read would rather repeat a suffix than fail usage logging.
func reqIDNonce() string {
	var b [4]byte
	_, _ = crand.Read(b[:])
	return hex.EncodeToString(b[:])
}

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
	omit := logOmissionFromContext(ctx)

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

	// The repair runs before the evidence is derived, and the counter it fills
	// is tagged by hand rather than left to the derivation: a filled input
	// arrives as a positive count, which the derivation would otherwise read as
	// reported (#1758).
	repairedInput := repairTrailingInput(usage, requestBody)
	evidence := deriveUsageEvidence(usage, requestBody, respContent)
	if repairedInput {
		evidence.Input = usageFieldEvidence{Source: usageEstimated, Method: "body_estimate"}
	}

	// A total computed from a repaired input is derived, not reported: the
	// provider never stated it, and a caller reading the row must be able to
	// tell. The evidence carries that beside the number.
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
	// Per-request spam capture (#2661): the capture middleware stamped the
	// real client IP on the request; the row rides the bundle's transaction,
	// so the ledger and the ranking always agree.
	bundleSpam := spamCaptureFromContext(ctx, clientKey, "success", http.StatusOK)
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
		// #2716: the tags the budget gate measured this request under, so the
		// next one reads its spend from the rows its own turns wrote.
		Tags: tagLedgerAttribution(ctx),
		// #2712: the client's per-run cost tag, stored verbatim on the row
		// so GET /api/usage/by-run returns this call under its run.
		SessionTag: handlerutil.GetRunTag(ctx),
		// #2661: the capture row built above, written inside the same tx.
		Spam: bundleSpam,
	}
	// The agent-session aggregate (#2710): the session identity rides the ctx
	// the chat handlers built, and the counters upsert inside the bundle's
	// transaction, so they always move with the usage row.
	bundle.Session = &db.AgentSessionUpsert{
		ClientKey:       clientKey,
		ClientSessionID: handlerutil.GetSessionID(ctx),
		Provider:        info.Provider,
		Model:           info.Model,
		ConnectionID:    info.ConnectionID,
		Cost:            cost,
		Success:         true,
		Tokens: db.AgentSessionTokens{
			Input:         int64(usage.PromptTokens),
			Output:        int64(usage.CompletionTokens),
			CacheRead:     int64(cachedTokens),
			CacheCreation: int64(cacheCreationTokens),
			Reasoning:     int64(usage.ReasoningTokens()),
		},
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

	// Session budget attribution (#2721): the served turn's settled cost
	// lands on the session's process-local counter — the measured number the
	// gate read — while the hold released at turn end kept the in-flight
	// window honest. A turn the pricing table cannot price contributes
	// nothing, the same zero the ledger row records.
	if caller := middleware.AuthenticatedApiKeyFromContext(ctx); caller != nil && caller.MaxBudgetPerSession > 0 {
		if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" {
			budget.ChargeSession(caller.Key, sessionID, int64(math.Round(cost*1_000_000)))
		}
	}

	// Request-completion webhook (issue #2665): aggregates only, fired
	// fire-and-forget. The caller key travels in its masked form and the
	// emitter's masker may replace it with "[masked]" unless the operator
	// opted out. The settings row is this request's own holder, so the gate
	// costs no read of its own.
	if s := h.settingsForRequest(ctx); s != nil && s.WebhookEnabled && s.WebhookEvents.Usage {
		callerID := ""
		if caller := middleware.AuthenticatedApiKeyFromContext(ctx); caller != nil {
			callerID = caller.ID
		}
		webhook.Notify("usage", map[string]any{
			"event":            "usage",
			"name":             "request_completed",
			"provider":         info.Provider,
			"model":            info.Model,
			"endpoint":         info.Endpoint,
			"apiKeyId":         callerID,
			"apiKey":           clientKey,
			"promptTokens":     usage.PromptTokens,
			"completionTokens": usage.CompletionTokens,
			"totalTokens":      totalTokens,
			"costMicros":       cost * 1_000_000,
			"latencyMs":        latencyMs,
			"status":           "success",
		})
	}

	now := time.Now().UTC()
	// The crypto/rand suffix keeps concurrent turns to one model (the normal
	// agent-loop pattern) off the same id: UnixMilli+model collided, and the
	// requestDetails insert is ON CONFLICT(id) DO NOTHING, so the loser's row
	// was silently dropped (#2826).
	reqID := fmt.Sprintf("%d-%s-%s", now.UnixMilli(), info.Model, reqIDNonce())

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
			RTKCategoryCounts:      info.RTKCategoryCounts,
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
	// A body the caller asked to omit is never captured into the row — the
	// extraction is skipped, not run and redacted. The response capture above
	// stays: deriveUsageEvidence reads it for the accounting metadata the
	// usageHistory row stores, and only the detail row's body field drops it.
	var reqMsgs []loggedMessage
	if !omit.omitRequest {
		reqMsgs = extractMessagesForLogging(openaiReq.Messages)
	}
	var loopWarning string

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
	// The header may only narrow the operator's mode — shouldLogRequestDetail
	// still decides whether this row exists — so the row keeps its accounting
	// fields and each omitted body is replaced by the marker the dashboard's
	// payload view shows.
	if omit.omitRequest {
		row.Request.Messages = []loggedMessage{{Content: omitMarker}}
	}
	if omit.omitResponse {
		row.Response.Content = omitMarker
	}
	if len(findings) > 0 {
		row.Anomalies = findings
		loopWarning = findings[0].Message
	}
	if rec := FallbackAttemptRecorderFrom(ctx); rec != nil {
		if attempts := rec.Snapshot(); len(attempts) > 0 {
			row.Attempts = attempts
		}
		if decision := rec.RouteDecision(info, "success", http.StatusOK, latencyMs); len(decision) > 0 {
			row.Decision = decision
		}
	}
	// The settings read decides the row's fate: the mask runs only when a row
	// will actually be written, so "off"/"errors_only" on a success pays no
	// scan for a payload that is never stored. Tail sampling narrows the same
	// decision on a success: a fast trace survives only by the sample rate.
	// The row goes to disk, so a credential the client pasted is masked out
	// of it before the write.
	logDetail := h.shouldLogRequestDetail(ctx, false) && h.keepSampledTrace(ctx, latencyMs)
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
		bundle.DetailID, bundle.DetailData = reqID, reqData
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
		RequestID:        reqID,
	}, h.Repo)
}
