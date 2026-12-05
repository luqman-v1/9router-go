package chat

import (
	"9router/proxy/internal/handlerutil"
	"context"
	"net/http"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// deprecationRecordTTL bounds how long a deprecation is cached in memory after
// a write, so a burst of requests at one dead model does not hammer the kv
// table with identical upserts.
//
// The dashboard reads the database, never this cache, so the TTL only governs
// write volume: a value dropped early is re-derived from the next 410.
const deprecationRecordTTL = time.Minute

// cooldownRecordTTL bounds how long a cooldown is cached in memory after a
// write, so a burst of failures at one model does not hammer the kv table with
// identical cooldown upserts within a single request window.
const cooldownRecordTTL = time.Minute

// recordModelDeprecation files what a 410 told us about a model, so the
// dashboard can badge it and an operator can see which combo entries point at
// a dead target.
//
// The connection is locked first: a dead model fails the same way on every
// account of that provider, so cooling the account down is what stops the next
// request from spending a real upstream call to rediscover the same 410. That
// lock is deliberately NOT the account cooldown LockConnectionRateLimit sets —
// the credential is healthy, and locking it would shrink the pool for requests
// to models that still work.
func (h *ChatHandler) recordModelDeprecation(ctx context.Context, provider, model, connID string, ue *upstreamError) {
	if handlerutil.IsProbeContext(ctx) {
		return
	}
	if h.Repo == nil || provider == "" || model == "" {
		return
	}
	if !providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
		return
	}
	detail := providers.ParseModelDeprecation(ue.Body)
	dep := providers.ModelDeprecation{
		Provider:   provider,
		Model:      model,
		Status:     providers.DeprecationGone,
		Message:    detail.Message,
		Successor:  detail.Successor,
		DetectedAt: time.Now().UTC().Format(time.RFC3339),
	}

	if connID != "" {
		lockKey := canonicalLockModel(provider, model)
		if err := h.Repo.LockConnectionModel(ctx, connID, lockKey, modelDeprecationCooldownSec, 0); err != nil {
			log.Warn("deprecation", "model lock failed", "conn", connID, "provider", provider, "model", model, "error", err)
		}
		if lockKey != model {
			_ = h.Repo.LockConnectionModel(ctx, connID, model, modelDeprecationCooldownSec, 0)
		}
	}

	if !h.deprecationDue(provider, model) {
		return
	}
	if err := h.Repo.RecordModelDeprecation(dep); err != nil {
		log.Warn("deprecation", "record failed", "provider", provider, "model", model, "error", err)
		return
	}
	h.markDeprecationWritten(provider, model)
	log.Info("deprecation", "model retired upstream", "provider", provider, "model", model, "successor", dep.Successor)
}

// recordModelCooldown files a transient cooldown for a model after a live
// failure, so the dashboard can badge it as temporarily unavailable instead of
// permanently retired.
//
// Failures are counted per business request (via the per-context
// FallbackAttemptRecorder), not per connection attempt: one request that walks
// three failed accounts records one cooldown, not three. The condition is
// written in positive form (staticcheck QF1001): record a cooldown when the
// error is a gateway fault (500–504), a 404, or a model-scoped 429.
func (h *ChatHandler) recordModelCooldown(ctx context.Context, provider, model, connID string, ue *upstreamError) {
	if handlerutil.IsProbeContext(ctx) {
		return
	}
	if h.Repo == nil || provider == "" || model == "" || ue == nil {
		return
	}
	// A refusal this gateway produced itself never exercised the account: the
	// credential is fine, the gateway stopped waiting or refused to dial. Cooling
	// it would park a healthy connection for something no upstream said, which
	// is the same reason UpstreamError.Local exists for a full local queue.
	if ue.Local {
		return
	}
	// A classified pre-output 502 (empty completion, early EOF, readiness
	// timeout) is not a verdict on the model either: the upstream produced
	// nothing before the first token, so the model stays available and the
	// account stays in rotation (OmniRoute `332e93b95`).
	if isClassifiedEmptyContentError(ue) {
		return
	}

	isGatewayFault := ue.StatusCode >= 500 && ue.StatusCode <= 504
	errorText := extractErrorText(ue.Body)
	shouldRecord := ue.StatusCode == http.StatusNotFound ||
		(ue.StatusCode == http.StatusTooManyRequests && isModelScopedError(ue.StatusCode, errorText, model, ue.Body)) ||
		isGatewayFault
	if !shouldRecord {
		return
	}

	// Always park the failed connection for the cooldown window so this request
	// fails over to the next account/model. One request that walks three failed
	// accounts parks all three — that is the failover working as intended.
	// ignoreRateLimit skips the park: the operator rides out rate-limit
	// windows on this connection, so the lock would only block the next
	// request. (The model cooldown badge below is still written, so the
	// dashboard keeps showing the upstream condition.)
	if connID != "" && !h.connectionIgnoresRateLimitByID(connID) {
		lockKey := canonicalLockModel(provider, model)
		cooldownSec := providers.ModelCooldownSec
		if err := h.Repo.LockConnectionModel(ctx, connID, lockKey, cooldownSec, 0); err != nil {
			log.Warn("cooldown", "model lock failed", "conn", connID, "provider", provider, "model", model, "error", err)
		}
		if lockKey != model {
			_ = h.Repo.LockConnectionModel(ctx, connID, model, cooldownSec, 0)
		}
	}

	// Count model failures per business request, not per connection attempt:
	// the TTL cache dedups repeated failures at the same model within one
	// request window, so one request that walks three failed accounts writes a
	// single cooldown badge, not three.
	if !h.cooldownDue(provider, model) {
		return
	}
	if err := h.Repo.RecordModelCooldown(provider, model); err != nil {
		log.Warn("cooldown", "record failed", "provider", provider, "model", model, "error", err)
		return
	}
	h.markCooldownWritten(provider, model)
	log.Info("cooldown", "model cooling down", "provider", provider, "model", model, "for", providers.ModelCooldownSec, "seconds")
}

// modelDeprecationCooldownSec is how long a connection stays out of rotation
// for one provider/model pair after upstream declared the model gone. It is
// long enough that a client retrying the same dead model does not keep paying
// for the upstream call, and short enough that the pair is re-probed daily in
// case the provider restores it.
const modelDeprecationCooldownSec = 24 * 60 * 60

// deprecationDue reports whether enough time has passed since this
// provider/model pair was last written.
func (h *ChatHandler) deprecationDue(provider, model string) bool {
	h.deprecationMu.Lock()
	defer h.deprecationMu.Unlock()
	key := providers.DeprecationKey(provider, model)
	writtenAt, seen := h.deprecationCache[key]
	return !seen || time.Since(writtenAt) >= deprecationRecordTTL
}

// markDeprecationWritten stamps the write so the next 410 inside the TTL skips
// the database.
func (h *ChatHandler) markDeprecationWritten(provider, model string) {
	h.deprecationMu.Lock()
	defer h.deprecationMu.Unlock()
	if h.deprecationCache == nil {
		h.deprecationCache = make(map[string]time.Time)
	}
	h.deprecationCache[providers.DeprecationKey(provider, model)] = time.Now()
}

// cooldownDue reports whether enough time has passed since this
// provider/model pair was last cooled down.
func (h *ChatHandler) cooldownDue(provider, model string) bool {
	h.deprecationMu.Lock()
	defer h.deprecationMu.Unlock()
	key := providers.DeprecationKey(provider, model)
	writtenAt, seen := h.cooldownCache[key]
	return !seen || time.Since(writtenAt) >= cooldownRecordTTL
}

// markCooldownWritten stamps the write so the next failure inside the TTL skips
// the database.
func (h *ChatHandler) markCooldownWritten(provider, model string) {
	h.deprecationMu.Lock()
	defer h.deprecationMu.Unlock()
	if h.cooldownCache == nil {
		h.cooldownCache = make(map[string]time.Time)
	}
	h.cooldownCache[providers.DeprecationKey(provider, model)] = time.Now()
}

// clearModelDeprecation forgets a recorded deprecation after the model served a
// request: a provider that brings a model back must stop showing a stale
// badge on the next dashboard load.
func (h *ChatHandler) clearModelDeprecation(provider, model string) {
	if h.Repo == nil || provider == "" || model == "" {
		return
	}
	dep, err := h.Repo.GetModelDeprecation(provider, model)
	if err != nil {
		// Nothing recorded (or unreadable): there is no badge to retract.
		return
	}
	if err := h.Repo.ClearModelDeprecationFiling(provider, model, dep); err != nil {
		log.Warn("deprecation", "clear failed", "provider", provider, "model", model, "error", err)
		return
	}
	log.Info("deprecation", "model serving again, badge cleared", "provider", provider, "model", model, "was", string(dep.Status))
}
