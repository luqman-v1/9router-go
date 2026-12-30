package middleware

import (
	"context"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/models"
)

// Trust-inbox quota-pressure producer (issue #2664): the budget gate mirrors
// every decision into the durable notification inbox, so a key sitting past
// 80% of its cap shows up in the bell instead of only in a per-request
// warning header. Best-effort by contract: recording must never fail or block
// the request path, which the repo-side wrapper (RecordQuotaPressure swallows
// errors) and this bounded context together guarantee.

// quotaPressureRecorder is the trust-inbox write the budget gate feeds. A
// narrow interface rather than *db.Repo so the limiter stays repo-agnostic in
// tests; *db.Repo satisfies it.
type quotaPressureRecorder interface {
	RecordQuotaPressure(ctx context.Context, subject string, used, cap int64, budgetKind string)
}

// trustEventRecordTimeout bounds a best-effort event write on the request
// path: a wedged store delays the request by at most this, then gives up.
const trustEventRecordTimeout = 2 * time.Second

// recordQuotaTrustEvents mirrors one budget decision into the trust inbox.
// The dominant axis — the armed one closest to its ceiling — becomes the
// event, so one subject carries one unread event per level and the dedupe
// stays meaningful; the axis below 80% clears (re-arms) instead.
func recordQuotaTrustEvents(reader budget.Reader, apiKey *models.APIKey, d budget.Decision) {
	if reader == nil || apiKey == nil || apiKey.ID == "" {
		return
	}
	rec, ok := reader.(quotaPressureRecorder)
	if !ok {
		return
	}
	used, cap, kind, armed := dominantBudgetAxis(d)
	if !armed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), trustEventRecordTimeout)
	defer cancel()
	rec.RecordQuotaPressure(ctx, apiKey.ID, used, cap, kind)
}

// dominantBudgetAxis picks the armed budget axis with the higher used/cap
// ratio. No armed axis reads as not armed; a nil cap never arms.
func dominantBudgetAxis(d budget.Decision) (used, cap int64, kind string, armed bool) {
	costRatio := axisRatio(d.Spend.Micros, d.Limits.LimitMicros)
	tokenRatio := axisRatio(d.Spend.Tokens, d.Limits.LimitTokens)
	switch {
	case costRatio < 0 && tokenRatio < 0:
		return 0, 0, "", false
	case tokenRatio >= costRatio:
		return d.Spend.Tokens, d.Limits.LimitTokens, "tokens", true
	default:
		return d.Spend.Micros, d.Limits.LimitMicros, "usd", true
	}
}

// axisRatio is used/cap as a float, or -1 when the axis is not configured.
func axisRatio(used, limit int64) float64 {
	if limit <= 0 {
		return -1
	}
	return float64(used) / float64(limit)
}
