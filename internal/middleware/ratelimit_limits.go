package middleware

// The effective limit set for one key: what the operator's global fallback,
// the key's plan and the key's own columns resolve to, and the precedence
// that decides between them.

import (
	"context"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/models"
	"9router/proxy/internal/policy"
)

func (rl *RateLimiter) EffectiveTPM(ctx context.Context, d Defaults, apiKey *models.APIKey) int {
	return limitsFor(ctx, apiKey, d, rl.planSource()).TPM
}

// Defaults supplies the operator's global fallback, read fresh per request so
// a settings change takes effect without a restart. It takes the request
// context so the read can share the request's one settings-row read instead of
// querying SQLite again.
type Defaults func(ctx context.Context) Limits

// Limits is the effective limit set for one key.
type Limits struct {
	RPM         int
	TPM         int
	Concurrency int
	// RPH and RPD bound requests per hour and per day. RPM alone cannot express
	// a reseller's daily tier without also capping the minute, and a daily
	// ceiling is the axis abuse actually trips: a key can sit far under its
	// minute cap all day and still drain the upstream account.
	RPH int
	RPD int
	// TokenQuota caps the key's cumulative prompt+completion tokens. It is
	// enforced before dispatch and is not a per-window rate: it only ever
	// decreases the key's remaining budget.
	TokenQuota int
	// QueueTimeout is how long a request may wait for a free concurrency slot
	// before it is refused instead of served.
	QueueTimeout time.Duration
	// Budget is the per-period spend ceiling. Zero-valued means no budget,
	// which is what every key without one resolves to.
	Budget budget.Limits
}

// limitsFor resolves the effective limits for a key.
//
// Precedence, least specific first: the operator's global default, the plan
// assigned to the key, then the key's own column. That ordering is what keeps
// a global default from quietly capping a key that was deliberately given a
// higher budget, and lets a plan cap many keys while a single key still
// escapes its plan without editing the plan for everyone on it.
//
// The plan layer comes from policy.Resolve, the one place that merge happens.
func limitsFor(ctx context.Context, apiKey *models.APIKey, d Defaults, plans policy.PlanSource) Limits {
	// A nil Defaults means the operator configured no global fallback, which
	// is the same as a fallback of zero. Every install without the settings
	// keys reaches here, so it must not be a nil call.
	var out Limits
	if d != nil {
		out = d(ctx)
	}
	// The plan tier arrives with the key's own overrides already folded in, so
	// this one value carries the whole precedence rule — global default, then
	// plan, then key — and the two sources can never be applied in the wrong
	// order by two call sites.
	pol := policy.Resolve(plans, apiKey)
	if pol.RPM > 0 {
		out.RPM = pol.RPM
	}
	if pol.TPM > 0 {
		out.TPM = pol.TPM
	}
	// The hourly and daily ceilings resolve exactly like RPM: plan first (which
	// already carries the key's own columns), then the operator default.
	if pol.RPH > 0 {
		out.RPH = pol.RPH
	}
	if pol.RPD > 0 {
		out.RPD = pol.RPD
	}
	if pol.Concurrency > 0 {
		out.Concurrency = pol.Concurrency
	}
	// The quota is a lifetime budget, so it is never taken from the global
	// fallback and never from a plan: a default token quota would silently cap
	// every key in the install, and a plan's token limit is a per-period
	// budget the budget engine enforces — a different guarantee.
	if pol.TokenQuota > 0 {
		out.TokenQuota = pol.TokenQuota
	}
	// Per-period budget. It comes from the same resolution as everything
	// else here — global default has no budget axis, so it is plan-then-key
	// only — and a key with no plan and no columns resolves to the zero
	// Limits, which the engine short-circuits without a database read.
	out.Budget = budget.Limits{
		LimitMicros: pol.LimitMicros,
		LimitTokens: pol.LimitTokens,
		Period:      pol.Period,
		AlertPct:    pol.AlertPct,
		HardCutoff:  pol.HardCutoff,
	}

	// Queue timeout. The default only applies when the CONCURRENCY cap is the
	// key's own or its plan's: a cap that arrived only from the operator's
	// global fallback must not silently acquire a 60s queue. On the release
	// before that change such a key was refused immediately, and turning that
	// into a minute-long wait is a behaviour change the dashboard cannot show
	// (the key reads "unset").
	//
	// So the ordering is deliberate: peek at the key's own columns first.
	keyConc := derefInt(apiKey.RateLimitConcurrency)
	keyQueue := derefInt(apiKey.QueueTimeoutMs)
	switch {
	case keyQueue > 0:
		// The operator set a queue timeout on the key: honour it, and it
		// applies whether the concurrency cap is per-key or from its plan.
		out.QueueTimeout = time.Duration(keyQueue) * time.Millisecond
	case keyConc > 0:
		// The key set its own concurrency cap but no timeout: the documented
		// default applies.
		out.QueueTimeout = DefaultQueueTimeout
	case pol.PlanID != "" && pol.Concurrency > 0:
		// The concurrency cap came from the key's plan. A plan is assigned to
		// this key deliberately, so it queues like the key's own cap rather
		// than behaving like the global fallback. Reaching this branch means
		// the key's own column is 0, so pol.Concurrency is the plan's value.
		out.QueueTimeout = DefaultQueueTimeout
	case out.Concurrency > 0:
		// Concurrency came only from the global fallback: no queueing. This is
		// the pre-change behaviour for such a key, and it is the one reading
		// that keeps a global default from changing an existing install.
		out.QueueTimeout = 0
	}
	return out
}

// DefaultQueueTimeout is how long a request waits for a free concurrency slot
// when the key sets its own concurrency cap but no queueTimeoutMs. It matches
// the upstream reference's own 60s fallback, so a key that only sets a
// concurrency cap behaves the same on both gateways rather than being refused
// on the first collision here. It is NOT applied when the concurrency cap came
// from the operator's global fallback: see limitsFor.
const DefaultQueueTimeout = 60 * time.Second

func derefInt(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}
