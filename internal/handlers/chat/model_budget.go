package chat

import (
	"context"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/combos/smart"
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
)

// Model-based spend budgets (issue #2718, LiteLLM model_max_budget): an
// entry in settings.modelBudgets names a model — exactly, or as a glob — and
// arms a USD-micros ceiling over its own budgetPeriod window. A request whose
// resolved model is bound by an entry it has spent is refused 402 before any
// dispatch, while the key's other models keep working; the model's spend
// still counts toward the key's overall budget, because the ledger rows are
// the same rows the key budget sums.
//
// The gate runs after model resolution (the same place the tag budget's
// ceiling is decided in kind), beside the key/provider/tag budget family. A
// combo resolution is left alone in v1: its ledger rows carry member model
// ids, and a refusal on the first member would block a request its fallback
// members could have served — per-member enforcement belongs to the
// fallback loop, not to a request-level 402.

// modelBudgetLedgerSpellings names the ledger spellings one request's model
// is known by: the bare resolved id the usage row carries, and its
// provider-prefixed form, which rows written elsewhere use. Pooling both
// keeps a respelled request from reading as a fresh budget.
func modelBudgetLedgerSpellings(info *ModelInfo) []string {
	if info == nil || info.Model == "" {
		return nil
	}
	models := []string{info.Model}
	if info.Provider != "" {
		models = append(models, info.Provider+"/"+info.Model)
	}
	return models
}

// modelBudgetEntry picks the one entry that binds a request: an exact
// (case-insensitive) match on any of the model's spellings outranks a glob,
// which is LiteLLM's specificity rule. Empty when no entry names it.
func modelBudgetEntry(entries map[string]db.TagBudgetConfig, requested string, info *ModelInfo) (string, db.TagBudgetConfig, bool) {
	candidates := make([]string, 0, 3)
	if requested != "" {
		candidates = append(candidates, requested)
	}
	if info != nil {
		if info.Model != "" {
			candidates = append(candidates, info.Model)
		}
		if info.Provider != "" && info.Model != "" {
			candidates = append(candidates, info.Provider+"/"+info.Model)
		}
	}
	if len(candidates) == 0 {
		return "", db.TagBudgetConfig{}, false
	}
	for pattern, cfg := range entries {
		for _, c := range candidates {
			if !strings.Contains(pattern, "*") && strings.EqualFold(pattern, c) {
				return pattern, cfg, true
			}
		}
	}
	for pattern, cfg := range entries {
		for _, c := range candidates {
			if smart.MatchGlob(pattern, c) {
				return pattern, cfg, true
			}
		}
	}
	return "", db.TagBudgetConfig{}, false
}

// enforceModelBudget refuses a request whose measured model spend has reached
// its configured ceiling. It returns true when a 402 was written.
//
// Every inert shape short-circuits before the settings read or the ledger
// read: no resolved model, a combo resolution, no configured budgets, no
// authenticated key, no repo. The ledger read fails open (budget.CheckModel),
// the same rule every other budget axis runs — a storage blip must not lock a
// key out of a model it has always been able to call. Reaching a ceiling
// refuses regardless of any soft/alerting notion: a model budget is a hard
// cap, which is the whole point of naming the model.
func (h *ChatHandler) enforceModelBudget(w http.ResponseWriter, r *http.Request, ctx context.Context, info *ModelInfo, requested string) bool {
	spellings := modelBudgetLedgerSpellings(info)
	if len(spellings) == 0 || (info != nil && len(info.ComboModels) > 0) {
		return false
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil || len(settings.ModelBudgets) == 0 {
		return false
	}
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	if key == nil || key.Key == "" || h.Repo == nil {
		return false
	}
	_, cfg, ok := modelBudgetEntry(settings.ModelBudgets, requested, info)
	if !ok || cfg.LimitMicros <= 0 {
		return false
	}
	limits := budget.Limits{LimitMicros: cfg.LimitMicros, Period: cfg.Period, HardCutoff: true}
	d := budget.CheckModel(ctx, h.Repo, key.Key, spellings, limits, time.Now())
	if !d.Refuse {
		return false
	}
	log.Warn("rate limit", "model budget exhausted", "key", key.ID, "model", info.Model,
		"spendMicros", d.Spend.Micros, "limitMicros", cfg.LimitMicros)
	middleware.RejectModelBudgetExhausted(w, d, info.Model)
	return true
}
