package chat

import (
	"context"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
)

// Tag-based spend budgets (issue #2716, LiteLLM tag budgets): a request's
// metadata.tags — plus the key's defaultTag when the request names none — can
// each carry their own ceiling, so spend is capped per cost center / project
// without minting a new key. The gate runs where the tags are already parsed
// (withRoutingTags), before any dispatch: a refused request never reaches an
// upstream, and one with no tags, no configured budget, or no key is admitted
// exactly as before.

func effectiveTagBudgetTags(ctx context.Context) []string {
	rt := routingTagsFromContext(ctx)
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	raw := make([]any, 0, int64(len(rt.tags))+1)
	for _, tag := range rt.tags {
		raw = append(raw, tag)
	}
	if key != nil && key.DefaultTag != "" {
		// The string spelling of a tag set is comma-separated, exactly what
		// the parser's string branch splits on.
		raw = append(raw, key.DefaultTag)
	}
	return normalizeRoutingTags(raw)
}

func (h *ChatHandler) enforceTagBudget(w http.ResponseWriter, r *http.Request, ctx context.Context) bool {
	tags := effectiveTagBudgetTags(ctx)
	if len(tags) == 0 {
		return false
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil || len(settings.TagBudgets) == 0 {
		return false
	}
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	if key == nil || key.Key == "" || h.Repo == nil {
		return false
	}
	for _, tag := range tags {
		cfg, ok := settings.TagBudgets[tag]
		if !ok || cfg.LimitMicros <= 0 {
			continue
		}
		limits := budget.Limits{LimitMicros: cfg.LimitMicros, Period: cfg.Period, HardCutoff: true}
		d := budget.CheckTag(ctx, h.Repo, key.Key, tag, limits, time.Now())
		if !d.Refuse {
			continue
		}
		log.Warn("rate limit", "tag budget exhausted", "key", key.ID, "tag", tag,
			"spendMicros", d.Spend.Micros, "limitMicros", cfg.LimitMicros)
		middleware.RejectTagBudgetExhausted(w, d, tag)
		return true
	}
	return false
}

func tagLedgerAttribution(ctx context.Context) string {
	return strings.Join(effectiveTagBudgetTags(ctx), ",")
}
