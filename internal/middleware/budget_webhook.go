package middleware

import (
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/models"
	"9router/proxy/internal/webhook"
)

// notifyBudgetWebhook fires the budget webhook for a decision the limiter
// just made (issue #2684): one POST per scope+event per dedupe window, so a
// key sitting past its threshold does not POST per request. Aggregates only:
// the payload names the key by its ID and carries spend/limit numbers, never
// the raw key or any credential.
func notifyBudgetWebhook(apiKey *models.APIKey, limits Limits, name string, d budget.Decision) {
	payload := map[string]any{
		"event":       "quota",
		"name":        name,
		"apiKeyId":    apiKey.ID,
		"axis":        d.Axis,
		"period":      string(limits.Budget.Period),
		"spendMicros": d.Spend.Micros,
		"spendTokens": d.Spend.Tokens,
		"limitMicros": limits.Budget.LimitMicros,
		"limitTokens": limits.Budget.LimitTokens,
		"alertPct":    limits.Budget.AlertPct,
	}
	if !d.ResetAt.IsZero() {
		payload["resetAt"] = d.ResetAt.UTC().Format(time.RFC3339)
	}
	webhook.Notify("quota", payload)
}
