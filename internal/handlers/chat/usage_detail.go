package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/detection"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/usagetracker"
	"9router/proxy/internal/webhook"
)

const maxPersistedErrorLen = 512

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
	omit := logOmissionFromContext(ctx)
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
	if message == "" && isClientCanceled(ctx, err) {
		message = "client canceled request"
	}
	if message == "" {
		message = "request failed"
	}
	message = sanitizeDetailError(message)
	// An omitted response (#2691) stores no response-derived text: the error
	// message is the upstream body's text as often as not. The status code
	// the row carries beside it stays, so the failure stays diagnosable.
	if omit.omitResponse {
		message = omitMarker
	}
	var responseContent string
	if metrics != nil && !omit.omitResponse {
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

	// Per-request omission (#2691), same narrowing as the success path: the
	// omitted request body is never captured, only marked.
	var reqMsgs []loggedMessage
	if !omit.omitRequest {
		reqMsgs = extractMessagesForLogging(openaiReq.Messages)
	} else {
		reqMsgs = []loggedMessage{{Content: omitMarker}}
	}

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
		"request":  map[string]any{"messages": reqMsgs},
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
		if decision := rec.RouteDecision(info, status, statusCode, latencyMs); len(decision) > 0 {
			failurePayload["routeDecision"] = decision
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

	// Per-request spam capture (#2661): a failed request is the one the abuse
	// view exists to rank, so the failure terminal writes its row beside the
	// detail insert — same off-path writer, same masked client key the
	// success path stores. No capture middleware stamp (internal callers,
	// fixtures) means no row.
	clientKey := ""
	if caller := middleware.AuthenticatedApiKeyFromContext(ctx); caller != nil {
		clientKey = maskAPIKey(caller.Key)
	}
	spamRow := spamCaptureFromContext(ctx, clientKey, status, statusCode)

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
		if spamRow != nil {
			if insertErr := failureRepo.InsertSpamRequest(*spamRow); insertErr != nil {
				log.Error("usage", "insert spam request failed", "error", insertErr)
			}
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
		RequestID:        reqID,
	}, h.Repo)

	observ.RecordRequest(info.Provider, info.Model, info.Endpoint, statusCode)
	observ.RecordDuration(info.Provider, info.Model, time.Duration(latencyMs)*time.Millisecond)

	// Provider-error webhook (issue #2665): the failure terminal mirrors the
	// success one, carrying the status the client saw and the sanitized,
	// bounded diagnostic message. Aggregates only, fire-and-forget.
	if s := h.settingsForRequest(ctx); s != nil && s.WebhookEnabled && s.WebhookEvents.Error {
		webhook.Notify("error", map[string]any{
			"event":      "error",
			"name":       "request_failed",
			"provider":   info.Provider,
			"model":      info.Model,
			"endpoint":   info.Endpoint,
			"statusCode": statusCode,
			"status":     status,
			"message":    message,
		})
	}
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

func isInvalidRune(r rune) bool { return r == utf8.RuneError }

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

func toolCallSignature(name, args string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(args)))
	return fmt.Sprintf("%s#%08x", name, h.Sum32())
}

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

func maskAPIKey(key string) string {
	return handlerutil.MaskAPIKey(key)
}
