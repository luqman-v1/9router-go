package chat

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// keysString returns a comma-separated list of map keys.
func keysString(m map[string]bool) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), ",")
}

// upstreamErrorBody renders the terminal error a combo answers with when no
// member could serve the turn.
//
// The message is encoded by json.Marshal, never interpolated into a template:
// an upstream failure routinely carries characters that are illegal raw inside
// a JSON string — a URL that failed to parse embeds itself in quotes, a Windows
// path carries backslashes — and a format string emits them verbatim. The
// result is a body no client can parse: the first quote in the error text
// closes the string early and the following backslash becomes a bare token,
// which is what a JavaScript client reports as
// `JSON Parse error: Unrecognized token '\'`.
func upstreamErrorBody(message string) []byte {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    http.StatusBadGateway,
		},
	})
	if err != nil {
		return []byte(`{"error":{"message":"upstream error","type":"upstream_error","code":502}}`)
	}
	return body
}

// preOutputQuotaBody words the terminal billing-quota refusal with the
// upstream's structured code, so the account earns the quota cooldown
// instead of a generic rate-limit lock.
func preOutputQuotaBody(code, message string) []byte {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    code,
			"code":    code,
		},
	})
	if err != nil {
		return upstreamErrorBody(message)
	}
	return body
}

// comboLastTried tracks the index of the last entry a pass over models can
// still send a request for. The loop skips entries that do not resolve, a
// provider whose model is locked, and a provider whose every connection is
// excluded, cooling down or parked — none of which is knowable from
// len(models)-1. Keying the per-candidate timeout and the zero-content probe to
// that index cut off the one remaining attempt whenever the stored tail was
// skipped (#776).
//
// The answer also changes while the pass runs: a retryable failure locks a
// connection and adds it to excludeIDs, so an entry that was sendable when the
// pass started may be unreachable by the time the loop reaches it. Erring late
// is the failure — it arms the timer on the entry that really is last — so the
// index is recomputed whenever the exclusion set grows rather than once before
// the loop.
type comboLastTried struct {
	h      *ChatHandler
	ctx    context.Context
	models []string
	seen   []string
	idx    int
	valid  bool
}

// newComboLastTried returns a tracker for one pass over models. The ctx is
// the request's, so the sendable walk shares its connection-list memo.
func newComboLastTried(ctx context.Context, h *ChatHandler, models []string) *comboLastTried {
	return &comboLastTried{h: h, ctx: ctx, models: models, idx: -1}
}

// index reports the last sendable entry for the pass's current exclusions,
// recomputing only when they have changed since the last call.
func (t *comboLastTried) index(excludeIDs []string) int {
	if t.valid && slices.Equal(t.seen, excludeIDs) {
		return t.idx
	}
	t.seen = slices.Clone(excludeIDs)
	t.idx = t.lastSendableComboIndex(t.seen)
	t.valid = true
	return t.idx
}

// lastSendableComboIndex returns the index of the last entry a request could
// still be sent for under excludeIDs, or -1 when none can be.
func (t *comboLastTried) lastSendableComboIndex(excludeIDs []string) int {
	cache := make(map[string][]*models.ProviderConnection, len(t.models))
	for i := len(t.models) - 1; i >= 0; i-- {
		modelInfo := t.h.resolveModelEntry(t.ctx, t.models[i])
		if modelInfo == nil {
			continue
		}
		if t.h.comboEntrySendable(t.ctx, modelInfo, excludeIDs, cache) {
			return i
		}
	}
	return -1
}

// comboEntrySendable reports whether a pass could still send a request for one
// combo entry under excludeIDs. It mirrors the three skips the loop performs
// before forwarding: a provider with no active connection, a provider whose
// model is locked, and a provider whose every connection is excluded or
// cooling down. A provider that needs no credentials is always sendable, the
// same way the loop synthesizes its connection instead of selecting one.
//
// The connection query is memoised per pass: the predicate runs for every entry
// on every exclusion change, and re-querying a provider's rows each time would
// put the database back in the hot loop this tracker exists to keep it out of.
func (h *ChatHandler) comboEntrySendable(ctx context.Context, modelInfo *ModelInfo, excludeIDs []string, cache map[string][]*models.ProviderConnection) bool {
	if !handlerutil.IsProbeContext(ctx) && !modelBreakerAllowed(modelInfo.Provider, modelInfo.Model) {
		return false
	}
	if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
		return true
	}
	if h.Repo == nil {
		return true
	}
	conns, ok := cache[modelInfo.Provider]
	if !ok {
		var err error
		conns, err = h.Repo.ProviderConnectionsForRequest(ctx, modelInfo.Provider, true)
		if err != nil {
			// An unreadable table is not evidence that the entry cannot run:
			// let the loop find out, which keeps this predicate from turning a
			// transient database error into a shorter combo.
			conns = nil
		}
		if len(conns) == 0 {
			if fallbackProvider, has := CredentialFallbacks[modelInfo.Provider]; has {
				conns, _ = h.Repo.ProviderConnectionsForRequest(ctx, fallbackProvider, true)
			}
		}
		cache[modelInfo.Provider] = conns
	}
	if len(conns) == 0 {
		// No connection at all: the loop's getBestConnectionWithContext fails
		// and it moves on, so this entry cannot be the last one tried.
		return false
	}
	excluded := make(map[string]bool, len(excludeIDs))
	for _, id := range excludeIDs {
		excluded[id] = true
	}
	now := time.Now()
	for _, c := range conns {
		if c == nil || excluded[c.ID] {
			continue
		}
		if h.connectionModelBlocked(c, modelInfo.Provider, modelInfo.Model) {
			continue
		}
		// A reauth park or an account ban is never bypassed, even flagged.
		if _, binding := bindingParkBlocked(c, now); binding {
			continue
		}
		if until, ok := accountParkBlocked(c, now); ok && until.After(now) {
			continue
		}
		return true
	}
	return false
}

// entryExcludes returns the connections one combo entry must not select: the
// pass-wide exclusions plus the connections this entry already tried. The
// tried set stays per entry on purpose — a connection that rejected this
// model may serve the next one, and on a single-account provider excluding it
// for the whole pass would starve every later entry (see the 410 note in the
// chat loop). Clip forces a copy so excludeIDs is never written through.
func entryExcludes(excludeIDs, tried []string) []string {
	if len(tried) == 0 {
		return excludeIDs
	}
	return append(slices.Clip(excludeIDs), tried...)
}

// comboLockRetryable classifies a retryable upstream error in a combo loop and
// locks the failed connection+model so the exponential backoff persists across
// requests. The combo path iterates tryForwardWithConnection directly and used
// to skip this entirely — so a 429 never set a lock, every request re-tried all
// combo models on the same account, and Google rate-limited it forever. The
// connection is also appended to excludeIDs so the remaining combo models in
// this request skip it instead of re-hitting the same quota bucket.
// isLocalQueueRefusal reports a refusal our own admission control produced. It
// says nothing about the account or the model, so cooling either on it parks a
// healthy connection because our queue was busy.
//
// The verdict comes from UpstreamError.Local, which only admitAntigravity sets.
// Reading it out of the body would let an upstream that echoes a queue_full
// payload dodge its own cooldown.
func isLocalQueueRefusal(ue *upstreamError) bool {
	return ue != nil && ue.Local
}

// isComboGatewayFault reports whether a retryable failure names the endpoint
// that answered rather than the credential in front of it. A 502/503/504 from
// one model says that route is unhealthy at this instant; it does not prove
// that the account behind it cannot serve a sibling model, because the combo's
// members frequently share one provider and one connection. Locking the model
// and this entry's connection (recordModelCooldown + `tried`) is enough; an
// account-wide park here made a single failing model answer 503 for every
// later member on the same account.
//
// Local refusals and the classified pre-output 502s keep their existing
// pass-scoped exclusion: the first says our own queue was busy, the second says
// the stream died before the first token, and neither is a sibling-model
// verdict.
func isComboGatewayFault(ue *upstreamError) bool {
	if ue == nil || ue.Local || isClassifiedEmptyContentError(ue) {
		return false
	}
	switch ue.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// emptyContentErrorCodes are the structured `error.code` values an upstream
// uses to say it produced no output before the first token: an empty
// completion, a stream that closed early, or a readiness probe that timed
// out. Ported from OmniRoute `332e93b95`
// (open-sse/services/combo/emptyContentRetry.ts + comboPredicates.ts), which
// keeps these shapes out of the connection-cooldown path: the credential was
// never given a verdict, so cooling it parks a healthy account.
const (
	emptyContentErrorCode      = "empty_content"
	streamReadinessTimeoutCode = "STREAM_READINESS_TIMEOUT"
	streamEarlyEOFCode         = "STREAM_EARLY_EOF"
)

// isClassifiedEmptyContentError reports whether ue is a pre-output upstream
// fault the cooldown path must not read as an account verdict. The code comes
// from the upstream's own structured envelope, never from prose: a body that
// only quotes the phrase is request text and keeps its normal classification.
func isClassifiedEmptyContentError(ue *upstreamError) bool {
	if ue == nil || ue.Local || ue.StatusCode != http.StatusBadGateway {
		return false
	}
	switch structuredErrorCode(ue.Body) {
	case emptyContentErrorCode, streamReadinessTimeoutCode, streamEarlyEOFCode:
		return true
	}
	return false
}

// structuredErrorCode reads `error.code` (or a top-level `code`) from an
// upstream envelope. An absent or non-string code is empty, so a body without
// one never matches a classification.
func structuredErrorCode(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var envelope struct {
		Error struct {
			Code jsontext.Value `json:"code"`
		} `json:"error"`
		Code jsontext.Value `json:"code"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	for _, raw := range []jsontext.Value{envelope.Error.Code, envelope.Code} {
		var code string
		if len(raw) > 0 && json.Unmarshal(raw, &code) == nil {
			return code
		}
	}
	return ""
}

// comboSkipClassifiedEmptyContent keeps a classified pre-output fault out of
// the combo cooldown path: the connection stays selectable for the rest of the
// pass and the next entry is tried, the same shape as the local-queue refusal
// below. It reports whether the caller must skip its lock step.
func (h *ChatHandler) comboSkipClassifiedEmptyContent(ctx context.Context, excludeIDs *[]string, connID, provider, model string, ue *upstreamError) bool {
	if !isClassifiedEmptyContentError(ue) {
		return false
	}
	*excludeIDs = append(*excludeIDs, connID)
	log.Warn("combo", "classified empty content, not locking the account",
		"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
	return true
}

// skipClassifiedEmptyContent is the single-provider half of the same contract:
// a classified pre-output 502 leaves the account in rotation instead of cooling
// it. The connection is still excluded for the rest of this turn.
func (h *ChatHandler) skipClassifiedEmptyContent(ctx context.Context, excludeIDs *[]string, connID, provider, model string, ue *upstreamError) bool {
	if !isClassifiedEmptyContentError(ue) {
		return false
	}
	*excludeIDs = append(*excludeIDs, connID)
	log.Warn("fallback", "classified empty content, not locking the account",
		"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
	return true
}

func (h *ChatHandler) comboLockRetryable(ctx context.Context, excludeIDs *[]string, connID, provider, model string, ue *upstreamError) {
	if h.quarantineAntigravityTOS(ctx, provider, connID, ue) {
		*excludeIDs = append(*excludeIDs, connID)
		return
	}
	if handlerutil.IsProbeContext(ctx) {
		*excludeIDs = append(*excludeIDs, connID)
		return
	}
	if connID == "" {
		return
	}
	// Same contract as the single-provider failover loop: an OpenCode free-tier
	// refusal is an egress verdict, not an account or model fault. Cooling
	// either would park a healthy account (and, for the 429 usage-limit shape,
	// hide it behind a quota it does not own), so the connection is only
	// excluded for the rest of this pass and the next combo entry is tried.
	if isOpencodeFreeTierRefusal(provider, ue) {
		*excludeIDs = append(*excludeIDs, connID)
		log.Warn("combo", "opencode free-tier refusal, not locking the account",
			"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
		return
	}
	// A conversation another account opened is refused by the CONVERSATION, not
	// by the credential: this account still serves every other conversation.
	// The refusal arrives as a 403, so the generic rule below parked a healthy
	// account for two minutes, once per refused turn.
	if isConversationOwnedRefusal(ue) {
		*excludeIDs = append(*excludeIDs, connID)
		log.Warn("combo", "conversation owned by another account, not locking the account",
			"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
		return
	}
	// Per-model breaker refusal is scoped to (provider, model), not the
	// credential: leave excludeIDs and account cooldown untouched so sibling
	// models on the same provider keep using this healthy connection.
	if isModelBreakerRefusal(ue) {
		log.Warn("combo", "model breaker open, keeping account for sibling models",
			"provider", provider, "model", model, "conn", connID)
		return
	}
	// Our own queue was full: exclude the connection for this pass and try the
	// next entry, but leave its cooldown and backoff alone.
	if isLocalQueueRefusal(ue) {
		*excludeIDs = append(*excludeIDs, connID)
		log.Warn("combo", "local queue full, not locking the account",
			"provider", provider, "model", model, "conn", connID)
		return
	}
	// A classified pre-output 502 (empty completion, early EOF, readiness
	// timeout) is not a verdict on the credential: exclude the connection for
	// this pass and leave its cooldown and backoff alone.
	if h.comboSkipClassifiedEmptyContent(ctx, excludeIDs, connID, provider, model, ue) {
		return
	}
	// A request-scoped Claude failure (transport reset, model-level 429,
	// entitlement refusal) belongs to this request: rotating accounts or
	// cooling the credential would evict a healthy connection. A shared-quota
	// rejection keeps the exact unified reset, uncapped by the generic
	// 30-minute clamp (upstream classifyClaudeError, decolua/9router 85e9243f).
	var claudeResetMs int
	if provider == "claude" {
		if claudeErr := classifyClaudeError(ue.StatusCode, extractErrorText(ue.Body), ue.Header); claudeErr != nil {
			if claudeErr.RequestScoped {
				*excludeIDs = append(*excludeIDs, connID)
				log.Warn("combo", "request-scoped claude failure, not locking the account",
					"provider", provider, "model", model, "conn", connID,
					"status", ue.StatusCode, "scope", claudeErr.ErrorScope)
				return
			}
			if claudeErr.CooldownMs > 0 {
				claudeResetMs = claudeErr.CooldownMs
			}
		}
	}
	currentLevel := h.Repo.GetConnectionBackoffLevel(ctx, connID)
	cls := providers.ClassifyErrorForProvider(ue.StatusCode, extractErrorText(ue.Body), currentLevel, provider, ue.Body)
	// Upstream parity (checkFallbackError): request-scoped 4xx (400/404/405/
	// 409/422/...) must not lock the account — the bug is in the request, not
	// the credential. Only lock when ShouldFallback is set.
	if !cls.ShouldFallback || cls.CooldownMs <= 0 {
		return
	}
	cooldownSec := retryableCooldownSec(ue.StatusCode, time.Duration(cls.CooldownMs)*time.Millisecond, ue, provider)
	if claudeResetMs > 0 {
		cooldownSec = ceilSeconds(time.Duration(claudeResetMs) * time.Millisecond)
	}
	lockKey := canonicalLockModel(provider, model)
	// ignoreRateLimit skips the per-model locks too: on a custom endpoint a
	// model-scoped 429 is the same upstream window as an account one, and a
	// lock written here would block the next request the toggle promised to
	// keep serving. Within this request the connection is still excluded
	// below, so the turn does not re-dial the same exhausted account.
	skipParks := h.connectionIgnoresRateLimitByID(connID)
	if !skipParks {
		if err := h.Repo.LockConnectionModel(ctx, connID, lockKey, cooldownSec, cls.NewBackoffLevel); err != nil {
			log.Warn("combo", "lock failed", "conn", connID, "provider", provider, "model", lockKey, "error", err)
		}
		if lockKey != model {
			_ = h.Repo.LockConnectionModel(ctx, connID, model, cooldownSec, cls.NewBackoffLevel)
		}
	}
	// Account-scoped cooldown alongside the per-model locks, so the selector
	// can skip this account before spending a request (upstream applyErrorState).
	// Only lock if error is account-scoped, not model-scoped (e.g. 401 auth
	// issues, or a rule that declared itself model-scoped such as an NVIDIA
	// NIM degraded cluster), so unrelated models stay available.
	//
	// ignoreRateLimit keeps the park off entirely: the operator flagged this
	// connection to keep serving while rate limited, so a 429 here only
	// excludes it for the rest of this pass and the next request tries it
	// again.
	if cls.ModelScoped || isModelScopedError(ue.StatusCode, extractErrorText(ue.Body), model, ue.Body) {
		if recErr := h.Repo.RecordConnectionScopedError(ctx, connID, model, "chat", ue.StatusCode, extractErrorText(ue.Body), cls.NewBackoffLevel); recErr != nil {
			log.Warn("combo", "record connection error failed", "conn", connID, "error", recErr)
		}
	} else if skipParks {
		if recErr := h.Repo.RecordConnectionScopedError(ctx, connID, model, "chat", ue.StatusCode, extractErrorText(ue.Body), cls.NewBackoffLevel); recErr != nil {
			log.Warn("combo", "record connection error failed", "conn", connID, "error", recErr)
		}
		log.Info("combo", "ignoring rate-limit park on flagged connection",
			"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
	} else {
		until := time.Now().UTC().Add(time.Duration(cooldownSec) * time.Second)
		if err := h.Repo.LockConnectionRateLimit(ctx, connID, until, cls.NewBackoffLevel, ue.StatusCode, extractErrorText(ue.Body)); err != nil {
			log.Warn("combo", "rate limit lock failed", "conn", connID, "error", err)
		}
	}
	*excludeIDs = append(*excludeIDs, connID)
	log.Warn("combo", "locked on retryable error", "provider", provider, "model", model, "lockKey", lockKey, "conn", connID, "status", ue.StatusCode, "cooldown_s", cooldownSec)
}
