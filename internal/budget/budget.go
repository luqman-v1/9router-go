// Package budget enforces a per-period spend ceiling for one API key.
//
// It is the enforcement half of the F-2 work: the plans table and the
// apiKeys columns have carried LimitMicros, LimitTokens, Period, AlertPct and
// HardCutoff since F-3 landed, and policy.Resolve has resolved them since the
// same commit, but nothing read them. This package is the reader.
//
// The measurement is a SUM over usageHistory inside the period window, which
// is the same source the Usage dashboard reads. That is a deliberate choice
// over a reservation counter: a counter needs a reset job per period and a
// write on every request, while the ledger already holds every row with its
// cost and its client attribution. The trade-off is that the ceiling is
// enforced at request start rather than continuously, so a key can overshoot
// by the cost of the requests already in flight when the ceiling is crossed.
// The reservation hold (#2720, reservation.go) closes most of that window: a
// request holds its estimated cost against the same dimensions before
// dispatch, so a concurrent request's Check measures ledger plus holds. The
// ledger read stays the source of truth; the hold is an estimate that
// releases when the turn ends.
// For a personal gateway that is the right trade: the alternative spends a
// write per request on the hot path to close a window measured in cents.
//
// Money is integer micros everywhere. usageHistory.cost is a float in USD, so
// the conversion happens exactly once, in SpendFor, and no float reaches the
// comparison that refuses a request.
package budget

import (
	"context"
	"errors"
	"fmt"
	"time"

	"9router/proxy/internal/handlerutil"
)

// Period is one budget window. The four values are the ones the plans table
// already validates (db.IsValidPlanPeriod), so a plan and a key override
// cannot name a window the engine does not know.
//
// They are declared here rather than referenced from db so the dependency
// runs one way: db imports this package to answer a spend read, and a package
// the ledger layer depends on cannot depend back on it.
type Period = string

const (
	PeriodDaily   = "daily"
	PeriodWeekly  = "weekly"
	PeriodMonthly = "monthly"
	PeriodTotal   = "total"
)

// Window is the resolved [start, end) interval a period covers, plus the
// instant it stops moving. Anchored windows (daily, weekly, monthly) restart
// on a calendar boundary, so two requests inside the same day read the same
// floor; a sliding window (total) has no floor at all and reads the whole
// ledger.
type Window struct {
	// Since is the inclusive usageHistory timestamp floor. Empty means
	// unbounded, which is what PeriodTotal uses.
	Since string
	// Until is the exclusive ceiling, used only to detect that a window has
	// rolled over between two reads.
	Until string
	// ResetAt is when the window next rolls. Zero for PeriodTotal.
	ResetAt time.Time
}

// Spend is one key's measured consumption inside its period window.
type Spend struct {
	// Micros is the period spend in USD micros.
	Micros int64
	// Tokens is prompt+completion tokens inside the window.
	Tokens int64
}

// Limits is the budget half of a resolved policy. Zero values mean "no
// budget on this axis", which is how an unconfigured key behaves.
type Limits struct {
	LimitMicros int64
	LimitTokens int64
	Period      Period
	AlertPct    int
	HardCutoff  bool
}

// Armed reports whether any budget axis is configured. A key with no budget
// on either axis costs one short-circuit and no database read at all.
func (l Limits) Armed() bool {
	return l.LimitMicros > 0 || l.LimitTokens > 0
}

// ResolveWindow maps a period onto the interval it covers, measured from now.
//
// An unknown or empty period resolves to monthly rather than to unbounded:
// a typo in a plan must not silently disable the ceiling it was written for.
func ResolveWindow(period Period, now time.Time) Window {
	switch period {
	case PeriodDaily:
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		return Window{
			Since:   start.UTC().Format(time.RFC3339),
			Until:   start.AddDate(0, 0, 1).UTC().Format(time.RFC3339),
			ResetAt: start.AddDate(0, 0, 1),
		}
	case PeriodWeekly:
		// Weeks start Monday. The offset is (weekday+6)%7 rather than a
		// subtraction from time.Monday because Sunday is 0 in Go's Weekday:
		// subtracting 1 from it would move a Sunday forward into the next
		// week instead of back into the one that started six days earlier.
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		start = start.AddDate(0, 0, -int((start.Weekday()+6)%7))
		return Window{
			Since:   start.UTC().Format(time.RFC3339),
			Until:   start.AddDate(0, 0, 7).UTC().Format(time.RFC3339),
			ResetAt: start.AddDate(0, 0, 7),
		}
	case PeriodMonthly:
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return Window{
			Since:   start.UTC().Format(time.RFC3339),
			Until:   start.AddDate(0, 1, 0).UTC().Format(time.RFC3339),
			ResetAt: start.AddDate(0, 1, 0),
		}
	case PeriodTotal:
		return Window{}
	default:
		return ResolveWindow(PeriodMonthly, now)
	}
}

// Reader is the ledger read the engine needs. *db.Repo satisfies it.
type Reader interface {
	SpendForKeySince(ctx context.Context, rawKey, since string) (Spend, error)
}

// ProviderReader is the ledger read one provider node's budget needs. It is a
// separate interface from Reader so a per-key reader stub keeps compiling: the
// attribution is different (a node's usageHistory rows carry its id in
// provider, a key's are matched across three spellings), but the Spend shape
// and the window semantics are the same.
type ProviderReader interface {
	SpendForProviderSince(ctx context.Context, provider, since string) (Spend, error)
}

// SpendFor measures one key's consumption inside its period window.
//
// The read is attributed the same way the lifetime token quota is: by the
// client key's masked form in clientKey, plus the raw and masked spellings in
// apiKey so rows the upstream dashboard wrote keep counting. A failed read is
// an error, not a zero: reporting zero spend for a key that has spent its
// budget would refuse nothing, and reporting zero for a key that has spent
// nothing would refuse everything. The caller decides which way to fail.
func SpendFor(ctx context.Context, r Reader, rawKey string, w Window) (Spend, error) {
	if r == nil || rawKey == "" {
		return Spend{}, nil
	}
	return r.SpendForKeySince(ctx, rawKey, w.Since)
}

// SpendForProvider measures one provider node's consumption inside its period
// window. A node with no history is zero spend, and an unknown node reads the
// same way: the ledger attributes rows by the node id, and a node that has
// never served anything has no rows.
func SpendForProvider(ctx context.Context, r ProviderReader, provider string, w Window) (Spend, error) {
	if r == nil || provider == "" {
		return Spend{}, nil
	}
	return r.SpendForProviderSince(ctx, provider, w.Since)
}

// Decision is what the engine concluded about one request.
type Decision struct {
	// Refuse is true when the request must not be served.
	Refuse bool
	// Alerting is true when the spend has crossed the alert threshold but
	// not the hard cutoff, so the response carries a warning header.
	Alerting bool
	// Axis names which budget refused: "cost" or "tokens".
	Axis string
	// Spend is what was measured, for the refusal body and the header.
	Spend Spend
	// Limits is the budget that refused, for the same.
	Limits Limits
	// ResetAt is when the window rolls, for Retry-After. Zero for a
	// lifetime-style total budget, where waiting does not help.
	ResetAt time.Time
}

// Check measures one key's spend and decides whether the request may proceed.
//
// A key with no budget armed returns an empty decision without touching the
// database. A read failure returns an empty decision too, which lets the
// request through: a storage blip must not lock a key out of a service it has
// always been able to call, and the ceiling is a spend cap rather than an
// access grant. The same fail-open choice the lifetime token quota makes.
func Check(ctx context.Context, r Reader, rawKey string, limits Limits, now time.Time) Decision {
	if !limits.Armed() || rawKey == "" {
		return Decision{}
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendFor(ctx, r, rawKey, w)
	if err != nil {
		return Decision{}
	}
	// In-flight holds (#2720) count toward the cost axis: the other requests
	// still in flight are spend the ledger has not settled yet, and the
	// ceiling is meant to bound them too.
	spend.Micros += HeldMicros(KeyDim(rawKey))
	return decide(spend, limits, w.ResetAt)
}

// CheckProvider is Check for one provider node's spend budget. The same
// fail-open rule applies: a read failure returns an empty decision so a
// storage blip must not take a node out of rotation, and an unarmed budget
// costs one short-circuit and no database read.
func CheckProvider(ctx context.Context, r ProviderReader, provider string, limits Limits, now time.Time) Decision {
	if !limits.Armed() || provider == "" {
		return Decision{}
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendForProvider(ctx, r, provider, w)
	if err != nil {
		return Decision{}
	}
	return decide(spend, limits, w.ResetAt)
}

// decide applies the measured spend to the configured limits. It is separate
// from Check so the thresholds can be tested without a database.
func decide(spend Spend, limits Limits, resetAt time.Time) Decision {
	out := Decision{Spend: spend, Limits: limits, ResetAt: resetAt}
	if limits.LimitMicros > 0 && spend.Micros >= limits.LimitMicros {
		if limits.HardCutoff {
			out.Refuse = true
			out.Axis = "cost"
			return out
		}
		out.Alerting = true
	}
	if limits.LimitTokens > 0 && spend.Tokens >= limits.LimitTokens {
		if limits.HardCutoff {
			out.Refuse = true
			out.Axis = "tokens"
			return out
		}
		out.Alerting = true
	}
	// The alert threshold is a percentage of whichever ceiling is configured.
	// It is evaluated after the cutoff so an exhausted key is refused rather
	// than merely warned about.
	if !out.Alerting && limits.AlertPct > 0 {
		if pctReached(spend.Micros, limits.LimitMicros, limits.AlertPct) ||
			pctReached(spend.Tokens, limits.LimitTokens, limits.AlertPct) {
			out.Alerting = true
		}
	}
	return out
}

// pctReached reports whether spent has reached pct percent of limit. A limit
// of zero means the axis is not configured, so it never alerts.
func pctReached(spent, limit int64, pct int) bool {
	if limit <= 0 || pct <= 0 {
		return false
	}
	return spent*100 >= limit*int64(pct)
}

// ApplyTempRaise folds a temporary budget top-up (#2723, LiteLLM's
// temp_budget_increase) onto a base period cap: while the RFC3339 expiry is
// in the future the effective cap is base + raise; once it has passed (or the
// raise is unset, or the expiry is not a point in time) the base is returned
// untouched.
//
// The comparison is instant-based (now before expiry), computed in UTC so a
// zone-offset expiry behaves identically. Reversion happens at read time —
// there is no reset job, matching the ledger-window design — and spend made
// during the raise still counts afterwards, because the raise changes only
// the ceiling, never the ledger it is measured from. An unparseable expiry
// raises nothing: the value is validated at the dashboard boundary, so one
// here means a hand-edited database, and refusing to raise is the safe read.
func ApplyTempRaise(baseMicros, raiseMicros int64, expiryRFC3339 string, now time.Time) int64 {
	if raiseMicros <= 0 || expiryRFC3339 == "" {
		return baseMicros
	}
	expiry, err := time.Parse(time.RFC3339, expiryRFC3339)
	if err != nil || !now.UTC().Before(expiry.UTC()) {
		return baseMicros
	}
	return baseMicros + raiseMicros
}

// ErrNoReader is returned by helpers that need a ledger reader and were given
// none. It exists so a wiring mistake fails at the call site rather than as a
// nil dereference inside a request.
var ErrNoReader = errors.New("budget: no ledger reader configured")

// TagReader is the tag-dimension ledger read (#2716). *db.Repo satisfies it.
// It is its own interface rather than a Reader method so a Reader implementer
// that predates the tag dimension keeps compiling unchanged.
type TagReader interface {
	SpendForKeyTagSince(ctx context.Context, rawKey, tag, since string) (Spend, error)
}

// SpendForTag measures one key's consumption of one tag inside its period
// window. The same shape SpendFor reads for the whole key: one attribution
// term narrower, one SQL predicate more. An empty tag measures nothing rather
// than matching every row, and a nil reader or key is zero spend, so a wiring
// gap reads as "no budget" instead of inventing spend.
func SpendForTag(ctx context.Context, r TagReader, rawKey, tag string, w Window) (Spend, error) {
	if r == nil || rawKey == "" || tag == "" {
		return Spend{}, nil
	}
	return r.SpendForKeyTagSince(ctx, rawKey, tag, w.Since)
}

// CheckTag measures one tag's spend and decides whether the request may
// proceed. It is Check with a tag dimension: the same window resolution, the
// same thresholds, the same fail-open on a read error — a tag budget is the
// same ceiling one level down, and it must not behave differently from the
// key budget it sits beside.
func CheckTag(ctx context.Context, r TagReader, rawKey, tag string, limits Limits, now time.Time) Decision {
	if !limits.Armed() || rawKey == "" || tag == "" {
		return Decision{}
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendForTag(ctx, r, rawKey, tag, w)
	if err != nil {
		return Decision{}
	}
	// The same in-flight accounting Check runs: this tag's holds are spend
	// the ledger has not settled yet.
	spend.Micros += HeldMicros(TagDim(rawKey, tag))
	return decide(spend, limits, w.ResetAt)
}

// ModelReader is the model-dimension ledger read (#2718). *db.Repo satisfies
// it. It is its own interface rather than a Reader method so a Reader
// implementer that predates the model dimension keeps compiling unchanged.
// models carries the ledger spellings one request's model is known by (the
// bare id and its provider-prefixed form), pooled into one sum.
type ModelReader interface {
	SpendForModelSince(ctx context.Context, rawKey string, models []string, since string) (Spend, error)
}

// SpendForModel measures one key's consumption of one model inside its period
// window. The same shape SpendForTag reads for a tag: one attribution term
// narrower, one SQL predicate more. Empty spellings measure nothing rather
// than matching every row, and a nil reader or key is zero spend, so a wiring
// gap reads as "no budget" instead of inventing spend.
func SpendForModel(ctx context.Context, r ModelReader, rawKey string, models []string, w Window) (Spend, error) {
	if r == nil || rawKey == "" || len(models) == 0 {
		return Spend{}, nil
	}
	return r.SpendForModelSince(ctx, rawKey, models, w.Since)
}

// CheckModel measures one model's spend and decides whether the request may
// proceed. It is Check with a model dimension: the same window resolution,
// the same thresholds, the same fail-open on a read error — a model budget is
// the same ceiling one level down, and it must not behave differently from
// the key budget it sits beside.
func CheckModel(ctx context.Context, r ModelReader, rawKey string, models []string, limits Limits, now time.Time) Decision {
	if !limits.Armed() || rawKey == "" || len(models) == 0 {
		return Decision{}
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendForModel(ctx, r, rawKey, models, w)
	if err != nil {
		return Decision{}
	}
	// The same in-flight accounting Check runs: this model's holds are spend
	// the ledger has not settled yet. The dimension is canonical over the
	// spelling list, so the hold the dispatch point recorded under one order
	// is found from any other.
	spend.Micros += HeldMicros(ModelDim(rawKey, models))
	return decide(spend, limits, w.ResetAt)
}

// FormatMicros renders USD micros as a decimal string for a refusal body.
func FormatMicros(micros int64) string {
	return fmt.Sprintf("%.2f", float64(micros)/1_000_000)
}

// Masked is the attribution shape the ledger read matches on. It is re-exported
// so a caller holding a raw key does not have to import the handler utility to
// ask the same question the engine asks.
func Masked(rawKey string) string { return handlerutil.MaskAPIKey(rawKey) }

// Status is the operator-facing state of a budget, reported by the dashboard
// read endpoint. The values are the three states the engine can be in for a
// configured budget: under the alert threshold, past it but still served, and
// refused.
type Status string

const (
	// StatusOK is spend below the alert threshold (or no threshold set).
	StatusOK Status = "ok"
	// StatusApproaching is spend past the alert threshold but not yet at the
	// ceiling: the engine still serves, with a warning header.
	StatusApproaching Status = "approaching"
	// StatusExhausted is spend at or past a ceiling with a hard cutoff, where
	// the engine refuses with 402.
	StatusExhausted Status = "exhausted"
)

// Assessment is the operator's view of one key's budget: the resolved limits,
// the measured spend in the current window, the remaining headroom, the state
// the engine is in right now, and when the window rolls.
type Assessment struct {
	// Limits is the resolved budget that the engine enforces for this key.
	Limits Limits
	// Spend is what the key has consumed in the current window.
	Spend Spend
	// RemainingMicros is what the cost axis still allows. Zero when the axis
	// is unset or already spent.
	RemainingMicros int64
	// RemainingTokens is the token-axis counterpart.
	RemainingTokens int64
	// Status is StatusOK, StatusApproaching or StatusExhausted.
	Status Status
	// ResetAt is when the window rolls, empty for total.
	ResetAt string
}

// Assess measures one key's spend in its window and reports the operator's
// view of the budget. It reuses the same window resolution and decision as
// the request path, so what the dashboard reports and what the engine
// enforces are the same numbers: a key the dashboard shows as "ok" is served,
// and one it shows as "exhausted" is refused with 402. A read failure is
// reported, not swallowed: the operator would rather see "the spend could
// not be read" than a zero that reads as a fresh key.
func Assess(ctx context.Context, r Reader, rawKey string, limits Limits, now time.Time) (Assessment, error) {
	out := Assessment{Limits: limits}
	if !limits.Armed() {
		return out, nil
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendFor(ctx, r, rawKey, w)
	if err != nil {
		return out, err
	}
	out.Spend = spend
	if w.ResetAt != (time.Time{}) {
		out.ResetAt = w.ResetAt.UTC().Format(time.RFC3339)
	}
	if limits.LimitMicros > 0 {
		out.RemainingMicros = limits.LimitMicros - spend.Micros
		if out.RemainingMicros < 0 {
			out.RemainingMicros = 0
		}
	}
	if limits.LimitTokens > 0 {
		out.RemainingTokens = limits.LimitTokens - spend.Tokens
		if out.RemainingTokens < 0 {
			out.RemainingTokens = 0
		}
	}
	d := decide(spend, limits, w.ResetAt)
	switch {
	case d.Refuse:
		out.Status = StatusExhausted
	case d.Alerting:
		out.Status = StatusApproaching
	default:
		out.Status = StatusOK
	}
	return out, nil
}

// AssessProvider is Assess for one provider node's spend budget: the same
// window resolution and decision the dispatch gate enforces, reported as the
// operator's view so a dashboard that shows "approaching" and a gateway that
// warns cannot disagree about the same node. A read failure is reported, not
// swallowed, for the same reason the key assessment reports it.
func AssessProvider(ctx context.Context, r ProviderReader, provider string, limits Limits, now time.Time) (Assessment, error) {
	out := Assessment{Limits: limits}
	if !limits.Armed() {
		return out, nil
	}
	w := ResolveWindow(limits.Period, now)
	spend, err := SpendForProvider(ctx, r, provider, w)
	if err != nil {
		return out, err
	}
	out.Spend = spend
	if w.ResetAt != (time.Time{}) {
		out.ResetAt = w.ResetAt.UTC().Format(time.RFC3339)
	}
	if limits.LimitMicros > 0 {
		out.RemainingMicros = limits.LimitMicros - spend.Micros
		if out.RemainingMicros < 0 {
			out.RemainingMicros = 0
		}
	}
	if limits.LimitTokens > 0 {
		out.RemainingTokens = limits.LimitTokens - spend.Tokens
		if out.RemainingTokens < 0 {
			out.RemainingTokens = 0
		}
	}
	d := decide(spend, limits, w.ResetAt)
	switch {
	case d.Refuse:
		out.Status = StatusExhausted
	case d.Alerting:
		out.Status = StatusApproaching
	default:
		out.Status = StatusOK
	}
	return out, nil
}
