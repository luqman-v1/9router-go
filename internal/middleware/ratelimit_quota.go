package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/observ"
)

// The limiter's spend side: the lifetime token quota and the per-period budget
// are hard ceilings checked before admission, and the admitted path reports the
// headroom left on every armed axis with the same header vocabulary the
// refusals use. The TPM reservation and its settle hook live here too: they are
// the accounting half of the same charge, so the code that takes the tokens and
// the code that reconciles them stay together.

// quotaCheck refuses a key whose lifetime token budget is spent. It returns
// true when the request was written a 429 and the handler must stop.
//
// A failed quota read allows the request: a storage blip must not lock a key
// out of a service it has always been able to call, which mirrors how a failed
// allowlist read degrades to "allow all". The quota is a spend ceiling, not an
// access grant, so failing open costs at most a delayed enforcement.
func quotaCheck(w http.ResponseWriter, r *http.Request, apiKey *models.APIKey, limits Limits, usage TokenUsageReader) bool {
	if limits.TokenQuota <= 0 || usage == nil || apiKey.Key == "" {
		return false
	}
	used, err := usage.GetApiKeyTokenUsage(apiKey.Key)
	if err != nil {
		log.Warn("rate limit", "token quota read failed, allowing", "key", apiKey.ID, "error", err)
		return false
	}
	if used < limits.TokenQuota {
		return false
	}
	log.Warn("rate limit", "token quota exhausted", "key", apiKey.ID, "used", used, "quota", limits.TokenQuota)
	observ.IncRateLimitReject("token_quota", apiKey.ID)
	rejectQuotaExhausted(w, used, limits.TokenQuota)
	return true
}

// budgetCheck refuses a key that has spent its per-period budget (F-2).
// It returns true when the request was written a 402 and the handler must
// stop.
//
// The spend read is skipped entirely for a key with no budget armed, so an
// install that has not configured one pays nothing per request. A failed read
// fails open for the same reason quotaCheck does: a storage blip must not
// lock a key out of a service it has always been able to call.
//
// A key that is over its alert threshold but under a soft ceiling is served
// with a warning header rather than refused, so a client can see the budget
// closing without being cut off mid-session.
func budgetCheck(w http.ResponseWriter, r *http.Request, apiKey *models.APIKey, limits Limits) bool {
	if !limits.Budget.Armed() || apiKey == nil || apiKey.Key == "" {
		return false
	}
	reader := rlFromRequest(r)
	if reader == nil {
		return false
	}
	d := budget.Check(r.Context(), reader.budgetReader(), apiKey.Key, limits.Budget, time.Now())
	// Trust-inbox producer (issue #2664): the bell needs the pressure state
	// whatever the gate does with this request, so it mirrors the decision
	// before the refuse short-circuit below.
	recordQuotaTrustEvents(reader.budgetReader(), apiKey, d)
	if d.Alerting && !d.Refuse {
		w.Header().Set("X-Budget-Status", "approaching")
		notifyBudgetWebhook(apiKey, limits, "budget_approaching", d)
	}
	if !d.Refuse {
		return false
	}
	log.Warn("rate limit", "budget exhausted", "key", apiKey.ID, "axis", d.Axis,
		"spendMicros", d.Spend.Micros, "spendTokens", d.Spend.Tokens)
	notifyBudgetWebhook(apiKey, limits, "budget_exhausted", d)
	observ.IncRateLimitReject("budget_"+d.Axis, apiKey.ID)
	rejectBudgetExhausted(w, d)
	return true
}

// RejectKeyBudgetExhausted answers a key that has spent its period budget.
// The unexported shape serves the middleware's own gate; the export exists so
// the reservation hold's re-check (#2720) can write the identical refusal
// when a hold consumed the room the middleware's earlier read saw.
func RejectKeyBudgetExhausted(w http.ResponseWriter, d budget.Decision) {
	rejectBudgetExhausted(w, d)
}

// rlFromRequest recovers the limiter that is running this middleware. The
// closure in RequireRateLimit holds it, but the helper is called from a
// sibling function rather than from inside that closure, so it travels on the
// request context instead.
type rlCtxKey struct{}

// withRateLimiter records the limiter on the request context.
func withRateLimiter(r *http.Request, rl *RateLimiter) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), rlCtxKey{}, rl))
}

// rlFromRequest returns the limiter recorded by withRateLimiter, or nil.
func rlFromRequest(r *http.Request) *RateLimiter {
	if r == nil {
		return nil
	}
	rl, _ := r.Context().Value(rlCtxKey{}).(*RateLimiter)
	return rl
}

// rejectBudgetExhausted answers a key that has spent its period budget.
//
// 402 rather than 403: the lifetime token quota is an access decision, while
// this one is a payment-adjacent one — the request is well-formed and the key
// is valid, it simply has no budget left to spend. Retry-After names the
// period reset, which for a total budget is absent because waiting never
// helps there.
func rejectBudgetExhausted(w http.ResponseWriter, d budget.Decision) {
	if !d.ResetAt.IsZero() {
		secs := int(time.Until(d.ResetAt).Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	if d.Axis == "cost" {
		w.Header().Set("X-Budget-Limit", budget.FormatMicros(d.Limits.LimitMicros))
		w.Header().Set("X-Budget-Spent", budget.FormatMicros(d.Spend.Micros))
		handlerutil.WriteJSONError(w, http.StatusPaymentRequired,
			fmt.Sprintf("Budget exhausted for this API key ($%s of $%s this %s period).",
				budget.FormatMicros(d.Spend.Micros), budget.FormatMicros(d.Limits.LimitMicros), d.Limits.Period))
		return
	}
	w.Header().Set("X-Budget-Limit", strconv.FormatInt(d.Limits.LimitTokens, 10))
	w.Header().Set("X-Budget-Spent", strconv.FormatInt(d.Spend.Tokens, 10))
	handlerutil.WriteJSONError(w, http.StatusPaymentRequired,
		fmt.Sprintf("Token budget exhausted for this API key (%d of %d this %s period).",
			d.Spend.Tokens, d.Limits.LimitTokens, d.Limits.Period))
}

// RejectTagBudgetExhausted answers a request whose tag has spent its ceiling
// (issue #2716). The shape is the key budget's 402 — Retry-After from the
// window reset, the spend headers, the billing error envelope — because a
// client already parsing one budget refusal reads both; the message names the
// tag so a cost center's caller knows which ceiling stopped the request.
// Tags carry a cost ceiling only, so there is no token-axis branch here.
func RejectTagBudgetExhausted(w http.ResponseWriter, d budget.Decision, tag string) {
	if !d.ResetAt.IsZero() {
		secs := int(time.Until(d.ResetAt).Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	w.Header().Set("X-Budget-Limit", budget.FormatMicros(d.Limits.LimitMicros))
	w.Header().Set("X-Budget-Spent", budget.FormatMicros(d.Spend.Micros))
	handlerutil.WriteJSONError(w, http.StatusPaymentRequired,
		fmt.Sprintf("Budget exhausted for tag %q ($%s of $%s this %s period).",
			tag, budget.FormatMicros(d.Spend.Micros), budget.FormatMicros(d.Limits.LimitMicros), d.Limits.Period))
}

// RejectModelBudgetExhausted answers a request whose model has spent its
// ceiling (issue #2718). The shape is the tag budget's 402 — Retry-After from
// the window reset, the spend headers, the billing error envelope — because a
// client already parsing one budget refusal reads both; the message names the
// model so a caller knows which ceiling stopped the request. Models carry a
// cost ceiling only, so there is no token-axis branch here.
func RejectModelBudgetExhausted(w http.ResponseWriter, d budget.Decision, model string) {
	if !d.ResetAt.IsZero() {
		secs := int(time.Until(d.ResetAt).Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	w.Header().Set("X-Budget-Limit", budget.FormatMicros(d.Limits.LimitMicros))
	w.Header().Set("X-Budget-Spent", budget.FormatMicros(d.Spend.Micros))
	handlerutil.WriteJSONError(w, http.StatusPaymentRequired,
		fmt.Sprintf("Budget exhausted for model %q ($%s of $%s this %s period).",
			model, budget.FormatMicros(d.Spend.Micros), budget.FormatMicros(d.Limits.LimitMicros), d.Limits.Period))
}

// RejectSessionBudgetExhausted answers a request whose session has spent its
// per-session ceiling (issue #2721). The shape is the key budget's 402 — the
// spend headers and the billing error envelope — because a client already
// parsing one budget refusal reads both; the message names the session so a
// runaway agent's operator can tell which loop was stopped. A session window
// has no reset time: it ends when the agent ends it, so there is no
// Retry-After to send.
func RejectSessionBudgetExhausted(w http.ResponseWriter, sessionID string, spentMicros, limitMicros int64) {
	w.Header().Set("X-Budget-Limit", budget.FormatMicros(limitMicros))
	w.Header().Set("X-Budget-Spent", budget.FormatMicros(spentMicros))
	handlerutil.WriteJSONError(w, http.StatusPaymentRequired,
		fmt.Sprintf("Budget exhausted for session %q ($%s of $%s).",
			sessionID, budget.FormatMicros(spentMicros), budget.FormatMicros(limitMicros)))
}

// RejectSessionIterationsExhausted answers a request whose session has spent
// its iteration ceiling (issue #2721). The status is 429 with the
// insufficient_quota type — the session's allowance is spent, the same
// semantic the lifetime token quota's refusal carries — and errclass
// classifies that type as request-scoped, so a combo failover reading the
// refusal never cools a provider for the session's own cap.
func RejectSessionIterationsExhausted(w http.ResponseWriter, sessionID string, used, limit int) {
	w.Header().Set("X-Session-Iteration-Limit", strconv.Itoa(limit))
	w.Header().Set("X-Session-Iteration-Used", strconv.Itoa(used))
	handlerutil.WriteJSONErrorType(w, http.StatusTooManyRequests, "insufficient_quota", "insufficient_quota",
		fmt.Sprintf("Iteration budget exhausted for session %q (%d/%d calls).", sessionID, used, limit))
}

// RejectSessionIDRequired answers a request whose key demands a session id
// (issue #2721, LiteLLM's require_trace_id). 400: the request is missing a
// required attribution field, not out of budget — the caps cannot be measured
// on a call that names no session.
func RejectSessionIDRequired(w http.ResponseWriter) {
	handlerutil.WriteJSONError(w, http.StatusBadRequest,
		"session id required: send metadata.session_id in the body or a session header (x-session-id)")
}

// rejectQuotaExhausted answers a key that has spent its lifetime token budget.
//
// The status is 429: the request is refused because the caller is over its
// allowance, which is what that code means. The error TYPE is what tells a
// client the difference — a rate limit clears by itself, a spent budget does
// not — so the type is insufficient_quota rather than rate_limit_error.
//
// No Retry-After: waiting does not refill a lifetime budget, only an operator
// raising it or resetting the spent mark does. The spend headers carry what
// the client needs to explain the refusal.
func rejectQuotaExhausted(w http.ResponseWriter, used, quota int) {
	w.Header().Set("X-Token-Quota-Limit", strconv.Itoa(quota))
	w.Header().Set("X-Token-Quota-Used", strconv.Itoa(used))
	handlerutil.WriteJSONErrorType(w, http.StatusTooManyRequests, "insufficient_quota", "insufficient_quota",
		fmt.Sprintf("Token quota exhausted for this API key (%d/%d).", used, quota))
}

// reservedCtxKey carries the TPM charge the limiter took for this request, and
// tokenSettlerKey the hook that reconciles it once the real usage is known.
type reservedCtxKey struct{}

type tokenSettlerKey struct{}

// withReservedTokens records the TPM reservation on the context so the metering
// path can settle it.
func withReservedTokens(ctx context.Context, reserved int) context.Context {
	return context.WithValue(ctx, reservedCtxKey{}, reserved)
}

// ReservedTokensFromContext returns the TPM reservation, or false when no TPM
// limit applied and therefore nothing was charged.
func ReservedTokensFromContext(ctx context.Context) (int, bool) {
	if ctx == nil {
		return 0, false
	}
	v, ok := ctx.Value(reservedCtxKey{}).(int)
	return v, ok
}

// WithTokenSettler installs the hook the metering path calls with the turn's
// real token count.
func WithTokenSettler(ctx context.Context, settle func(actual int)) context.Context {
	if ctx == nil || settle == nil {
		return ctx
	}
	return context.WithValue(ctx, tokenSettlerKey{}, settle)
}

// SettleTokenUsageFromContext reconciles the reservation against actual usage,
// if this request had one. A request that was never charged, or whose handler
// never reached the meter, simply has nothing to settle.
func SettleTokenUsageFromContext(ctx context.Context, actual int) {
	if ctx == nil {
		return
	}
	if settle, ok := ctx.Value(tokenSettlerKey{}).(func(int)); ok {
		settle(actual)
	}
}

// remainingAxis is one armed axis's headroom on the success path: its
// ceiling and what the key has left after the admitted request.
type remainingAxis struct {
	// Name is the axis header suffix ("RPM", "TPM", ...) and matches the
	// rejection path's X-RateLimit-Limit-<Name> spelling, so one client
	// parser reads both responses.
	Name      string
	Limit     int
	Remaining int
}

// remainingQuota is the full headroom view writeRemainingRateLimitHeaders
// renders. Reset is the epoch second when the tightest armed request
// window next frees a slot; 0 means no request window is armed.
type remainingQuota struct {
	axes  []remainingAxis
	reset int64
}

// RemainingQuota reads the limiter's live state for one key and reports
// what the key has left on every armed axis, after the request that is
// being admitted.
//
// It exists so the success path can answer "how much headroom do I
// have" without waiting for the 429 that ends the guessing. The numbers
// are read, not estimated: the request windows count the stamps the
// admit path already recorded (so the in-flight request is included),
// and the token bucket performs the same lazy refill checkTPM performs,
// so the value is the bucket's current truth rather than a second
// accounting layer.
//
// A key with no armed axis returns an empty quota and never takes the
// lock: the common case on a fresh install pays nothing for the
// feature.
func (rl *RateLimiter) RemainingQuota(keyID string, limits Limits) remainingQuota {
	spans := spansFor(limits.RPM, limits.RPH, limits.RPD, rl.window)
	if len(spans) == 0 && limits.TPM <= 0 && limits.Concurrency <= 0 {
		return remainingQuota{}
	}

	now := time.Now()
	quota := remainingQuota{}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if list, exists := rl.windows[keyID]; exists {
		for _, span := range spans {
			cutoff := now.Add(-span.length)
			used, oldest := 0, time.Time{}
			for _, t := range list.stamps {
				if !t.After(cutoff) {
					continue
				}
				used++
				if oldest.IsZero() || t.Before(oldest) {
					oldest = t
				}
			}
			remaining := span.limit - used
			if remaining < 0 {
				// A key admitted while its window was already at the
				// ceiling (the concurrency-queue path) reports zero,
				// never an underflow a client would read as a bug.
				remaining = 0
			}
			quota.axes = append(quota.axes, remainingAxis{
				Name:      strings.ToUpper(span.axis),
				Limit:     span.limit,
				Remaining: remaining,
			})
			if !oldest.IsZero() {
				if frees := oldest.Add(span.length).Unix(); quota.reset == 0 || frees < quota.reset {
					quota.reset = frees
				}
			}
		}
	}

	if limits.TPM > 0 {
		bucket, exists := rl.tokens[keyID]
		if exists {
			// The same refill checkTPM applies before it answers, so the
			// header shows the available tokens as of now.
			elapsed := now.Sub(bucket.lastRefill).Seconds()
			if elapsed > 0 {
				refillRate := float64(limits.TPM) / rl.window.Seconds()
				bucket.tokens += elapsed * refillRate
				if bucket.tokens > float64(limits.TPM) {
					bucket.tokens = float64(limits.TPM)
				}
				bucket.lastRefill = now
			}
			available := int(bucket.tokens)
			if available < 0 {
				available = 0
			}
			quota.axes = append(quota.axes, remainingAxis{
				Name:      "TPM",
				Limit:     limits.TPM,
				Remaining: available,
			})
		}
	}

	if limits.Concurrency > 0 {
		inFlight := 0
		if counter, exists := rl.active[keyID]; exists && counter != nil {
			inFlight = int(atomic.LoadInt32(counter))
		}
		remaining := limits.Concurrency - inFlight
		if remaining < 0 {
			remaining = 0
		}
		quota.axes = append(quota.axes, remainingAxis{
			Name:      "Concurrency",
			Limit:     limits.Concurrency,
			Remaining: remaining,
		})
	}

	return quota
}

// writeRemainingRateLimitHeaders renders one quota onto a response,
// before the handler starts writing it. The names match
// rejectRateLimited's vocabulary exactly: a client parses one spelling
// on both the 200 and the 429 path, with the remaining counts actually
// meaning something on the former.
func writeRemainingRateLimitHeaders(w http.ResponseWriter, quota remainingQuota) {
	if len(quota.axes) == 0 {
		return
	}
	for _, axis := range quota.axes {
		w.Header().Set("X-RateLimit-Limit-"+axis.Name, strconv.Itoa(axis.Limit))
		w.Header().Set("X-RateLimit-Remaining-"+axis.Name, strconv.Itoa(axis.Remaining))
		if axis.Name == "RPM" {
			// The RFC-draft standard names carry RPM, the axis every
			// generic client reads, exactly as the rejection path does.
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(axis.Limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(axis.Remaining))
		}
	}
	if quota.reset > 0 {
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(quota.reset, 10))
	}
}
