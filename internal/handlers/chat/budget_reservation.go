package chat

import (
	"context"
	"math"
	"net/http"
	"sync/atomic"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/policy"
	"9router/proxy/internal/pricing"
)

// In-flight budget reservation holds (#2720, LiteLLM budget reservation).
//
// The ledger's SUM enforcement measures only settled rows, so two concurrent
// requests can both pass a budget ceiling that their combined cost exceeds —
// each check reads the spend of everything that already finished. A hold
// closes that window: after model resolution and before dispatch the request
// estimates its cost (prompt tokens, output capped at max_tokens, priced with
// the stored cost data), holds it against every budget dimension armed for
// it, and releases the hold when the turn ends. The next request's budget
// check measures ledger plus active holds, so in-flight spend is visible
// before it is billable.
//
// The estimate rides the same price pair the ledger row will (pricing.
// EstimateCost in logUsage), so the hold overshoots only where the estimate
// does. A model nothing prices takes no hold and falls back to the
// recorded-spend checks exactly as before.

// budgetReservationDisabledLogged keeps the disabled notice to one line per
// process: the toggle is read per request, and a line per request would be
// spam for a state that changes only when an operator flips it.
var budgetReservationDisabledLogged atomic.Bool

// reserveBudget measures and holds the request's estimated cost. It returns
// the hold's release hook — nil when nothing was held — and refused=true when
// an armed dimension's re-check wrote a 402 and the caller must stop.
//
// The re-check exists because the request already passed these ceilings
// upstream (the key budget in middleware, the tag and model budgets beside
// model resolution): holds taken since can have consumed the room those
// reads saw. The admission rule is LiteLLM's: admit when room >= hold; when
// some room remains but less than the hold, admit with the hold clamped to
// the remainder — budgets stay soft ceilings unless hardCutoff is set, and a
// hard ceiling with no room refuses.
//
// The release hook must be called when the turn ends (the caller defers it),
// whatever the outcome: a served turn's actual cost reaches the ledger
// through its usage row, and a failed turn settles at zero — either way the
// hold's job is done. Settle is idempotent, so an early release beside the
// defer cannot double-free.
func (h *ChatHandler) reserveBudget(ctx context.Context, w http.ResponseWriter, bodyMap map[string]any, info *ModelInfo, requested string) (func(), bool) {
	if info == nil || len(info.ComboModels) > 0 {
		// A combo's member — and its price — is chosen per attempt by the
		// fallback loop; the model budget leaves combo resolutions alone in
		// v1 and the hold keeps the same shape.
		return nil, false
	}
	if bodyMap == nil || h.Repo == nil {
		return nil, false
	}
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	if key == nil || key.Key == "" {
		return nil, false
	}
	settings := h.settingsForRequest(ctx)
	if settings != nil && settings.BudgetReservationDisabled {
		if budgetReservationDisabledLogged.CompareAndSwap(false, true) {
			log.Info("budget", "budget reservation disabled by settings")
		}
		return nil, false
	}

	// Dimensions first: nothing to hold when no budget is armed, which keeps
	// an unconfigured key at one settings read and no estimate at all.
	type armedDim struct {
		dim    string
		limits budget.Limits
		spend  budget.Spend
		dec    budget.Decision
		hard   bool
		refuse func(budget.Decision)
	}
	now := time.Now()
	var dims []armedDim

	// Key budget: the same resolution the limiter's gate ran (plan, then key
	// columns), re-read here for the room it leaves.
	if pol := policy.Resolve(h.Repo, key); pol.LimitMicros > 0 {
		limits := budget.Limits{
			LimitMicros: pol.LimitMicros,
			LimitTokens: pol.LimitTokens,
			Period:      pol.Period,
			AlertPct:    pol.AlertPct,
			HardCutoff:  pol.HardCutoff,
		}
		d := budget.Check(ctx, h.Repo, key.Key, limits, now)
		if d.Refuse {
			middleware.RejectKeyBudgetExhausted(w, d)
			return nil, true
		}
		dims = append(dims, armedDim{
			dim: budget.KeyDim(key.Key), limits: limits, spend: d.Spend, dec: d,
			hard:   pol.HardCutoff,
			refuse: func(d budget.Decision) { middleware.RejectKeyBudgetExhausted(w, d) },
		})
	}

	// Tag budgets: every tag this request is measured under, the same set
	// the gate and the ledger attribution use.
	for _, tag := range effectiveTagBudgetTags(ctx) {
		if settings == nil {
			break
		}
		cfg, ok := settings.TagBudgets[tag]
		if !ok || cfg.LimitMicros <= 0 {
			continue
		}
		limits := budget.Limits{LimitMicros: cfg.LimitMicros, Period: cfg.Period, HardCutoff: true}
		d := budget.CheckTag(ctx, h.Repo, key.Key, tag, limits, now)
		if d.Refuse {
			middleware.RejectTagBudgetExhausted(w, d, tag)
			return nil, true
		}
		dims = append(dims, armedDim{
			dim: budget.TagDim(key.Key, tag), limits: limits, spend: d.Spend, dec: d, hard: true,
			refuse: func(d budget.Decision) { middleware.RejectTagBudgetExhausted(w, d, tag) },
		})
	}

	// Model budget: the resolved model's entry, skipped for a combo.
	if settings != nil && len(settings.ModelBudgets) > 0 {
		if _, cfg, ok := modelBudgetEntry(settings.ModelBudgets, requested, info); ok && cfg.LimitMicros > 0 {
			limits := budget.Limits{LimitMicros: cfg.LimitMicros, Period: cfg.Period, HardCutoff: true}
			d := budget.CheckModel(ctx, h.Repo, key.Key, modelBudgetLedgerSpellings(info), limits, now)
			if d.Refuse {
				middleware.RejectModelBudgetExhausted(w, d, info.Model)
				return nil, true
			}
			dims = append(dims, armedDim{
				dim:    budget.ModelDim(key.Key, modelBudgetLedgerSpellings(info)),
				limits: limits, spend: d.Spend, dec: d, hard: true,
				refuse: func(d budget.Decision) { middleware.RejectModelBudgetExhausted(w, d, info.Model) },
			})
		}
	}

	// Session budget (#2721): the key's per-session ceiling holds the same
	// estimate, so concurrent requests of one agent loop see each other's
	// cost before the settled counter (charged from logUsage) moves. The
	// settled side was measured by the session gate beside the tag budget;
	// this re-check is the same second read the key budget runs.
	if key.MaxBudgetPerSession > 0 {
		if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" {
			dim := budget.SessionDim(key.Key, sessionID)
			limits := budget.Limits{LimitMicros: key.MaxBudgetPerSession, HardCutoff: true}
			u := budget.SessionUsageFor(key.Key, sessionID)
			d := budget.Decision{Spend: budget.Spend{Micros: u.Micros}, Limits: limits}
			if u.Micros+budget.HeldMicros(dim) >= key.MaxBudgetPerSession {
				middleware.RejectSessionBudgetExhausted(w, sessionID, u.Micros, key.MaxBudgetPerSession)
				return nil, true
			}
			dims = append(dims, armedDim{
				dim: dim, limits: limits, spend: d.Spend, dec: d, hard: true,
				refuse: func(d budget.Decision) {
					middleware.RejectSessionBudgetExhausted(w, sessionID, u.Micros, key.MaxBudgetPerSession)
				},
			})
		}
	}

	if len(dims) == 0 {
		return nil, false
	}

	// The estimate: prompt tokens on the same ruler the limiter charges, the
	// client's max_tokens bounded by the model's output window, priced with
	// the stored cost data. A request that states no output cap contributes
	// no output term — holding a model's whole output window per request
	// would saturate the budget against traffic that may not use it, and the
	// unheld share is bounded to requests that state no cap.
	promptTokens := middleware.EstimatePromptTokensFromMap(bodyMap)
	outTokens := 0
	if n, ok := bodyMap["max_tokens"].(float64); ok && n > 0 {
		outTokens = int(n)
		if _, maxOut := modelContextLimits(info.Provider, info.Model); maxOut > 0 && outTokens > maxOut {
			outTokens = maxOut
		}
	}
	if promptTokens <= 0 && outTokens <= 0 {
		return nil, false
	}
	_, total, priceable := pricing.EstimateCostBreakdown(info.Provider, info.Model, pricing.TokenCounts{
		PromptTokens:     promptTokens,
		CompletionTokens: outTokens,
	})
	if !priceable {
		return nil, false
	}
	hold := int64(math.Round(total * 1_000_000))
	if hold <= 0 {
		return nil, false
	}

	// Clamp to the room each hard-cutoff dimension still has. The decision
	// each check just returned measured the ledger plus the holds active
	// when it ran; HeldMicros re-reads the holds active now, so the room can
	// only come out conservative (smaller than exact), never larger. A room
	// that has since vanished refuses: that is the verdict the check would
	// give now, and admitting would spend past a hard ceiling.
	for i := range dims {
		if !dims[i].hard || dims[i].limits.LimitMicros <= 0 {
			continue
		}
		room := dims[i].limits.LimitMicros - dims[i].spend.Micros - budget.HeldMicros(dims[i].dim)
		if room <= 0 {
			dims[i].refuse(dims[i].dec)
			return nil, true
		}
		if room < hold {
			hold = room
		}
	}

	dimNames := make([]string, len(dims))
	for i := range dims {
		dimNames[i] = dims[i].dim
	}
	id := budget.Reserve(dimNames, hold)
	if id == 0 {
		return nil, false
	}
	return func() { budget.Settle(id) }, false
}
